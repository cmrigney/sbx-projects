package api

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"charm.land/cvt"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"github.com/cmrigney/sbx-projects/internal/agent"
	"github.com/cmrigney/sbx-projects/internal/whisper"
)

// A screen is an agent's terminal for the Apple Watch, which can't open a
// WebSocket: watchOS allows apps only HTTP requests. The terminal is drawn
// here instead, and the watch asks for what it shows, each request waiting
// for the next change. A request can so go through the iPhone too, and one
// that's lost loses nothing, as the next has the whole screen.

const (
	// maxScreens is how many a device may have open. Opening another closes
	// its oldest, which is likely one it lost track of.
	maxScreens = 3
	// maxScreenWait bounds how long a request waits for a change.
	maxScreenWait = 25 * time.Second
	// maxScroll bounds one scroll, in turns of the mouse wheel.
	maxScroll = 20
)

var (
	// screenIdle is how long a screen stays attached without being asked
	// for, as the watch can't say when it stops running. It is a variable so
	// tests need not wait.
	screenIdle = time.Minute
	// screenSettle lets a redraw finish before it's sent.
	screenSettle = 40 * time.Millisecond
	// screenEnds is how long a program that let go of the terminal has to
	// end, and say how, before the screen closes without it.
	screenEnds = time.Second
)

// The statuses of a ScreenView.
const (
	screenStarting = "starting"
	screenOpen     = "open"
	screenClosed   = "closed"
)

// ScreenView is what a terminal shows.
type ScreenView struct {
	// Rev changes with the screen. Passed back as after, it makes the next
	// request wait for something newer.
	Rev    int64  `json:"rev"`
	Status string `json:"status"`
	// Message says why it closed.
	Message string `json:"message,omitempty"`
	Cols    int    `json:"cols"`
	Rows    int    `json:"rows"`
	// Lines has one entry per row. It is left out when nothing has changed
	// since the after asked about.
	Lines [][]ScreenRun `json:"lines,omitempty"`
	// Cursor is left out while it's hidden.
	Cursor *ScreenCursor `json:"cursor,omitempty"`
}

type ScreenCursor struct {
	X int `json:"x"`
	Y int `json:"y"`
}

// ScreenRun is text in one style, starting at column X.
type ScreenRun struct {
	X    int    `json:"x"`
	Text string `json:"t"`
	// FG and BG are "rrggbb", or "0" to "15" for the terminal's own
	// colours. Empty is the default.
	FG      string `json:"f,omitempty"`
	BG      string `json:"b,omitempty"`
	Bold    bool   `json:"bold,omitempty"`
	Faint   bool   `json:"faint,omitempty"`
	Reverse bool   `json:"reverse,omitempty"`
}

// screens are the ones open. The zero value is ready to use.
type screens struct {
	mu   sync.Mutex
	open map[string]*screen
}

type screen struct {
	id     string
	device string
	since  time.Time
	cancel context.CancelFunc
	idle   *time.Timer

	mu      sync.Mutex
	em      *cvt.Emulator
	rev     int64
	changed chan struct{} // closed at the next change
	status  string
	message string
	// late draws again once the emulator gives up holding back a frame that
	// the program began and never finished.
	late *time.Timer
}

func (s *Server) screenRoutes(auth func(string, http.HandlerFunc)) {
	auth("POST /v1/sandboxes/{name}/screen", s.openScreen)
	with := func(h func(sc *screen, w http.ResponseWriter, r *http.Request) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			device, _ := r.Context().Value(deviceKey{}).(string)
			s.screens.mu.Lock()
			sc := s.screens.open[r.PathValue("id")]
			s.screens.mu.Unlock()
			if sc == nil || sc.device != device {
				writeErr(w, fail(http.StatusNotFound, "This terminal was closed"))
				return
			}
			sc.idle.Reset(screenIdle)
			defer sc.idle.Reset(screenIdle)
			if err := h(sc, w, r); err != nil {
				writeErr(w, err)
			}
		}
	}
	auth("GET /v1/screens/{id}", with(s.showScreen))
	auth("POST /v1/screens/{id}/input", with(screenInput))
	auth("DELETE /v1/screens/{id}", with(func(sc *screen, w http.ResponseWriter, r *http.Request) error {
		s.screens.close(sc)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
}

// openScreen attaches to the agent's session as terminal does, and answers
// before that's done: the screen shows how it goes.
func (s *Server) openScreen(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Cols int `json:"cols"`
		Rows int `json:"rows"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if req.Cols < 1 || req.Rows < 1 || req.Cols > 500 || req.Rows > 200 {
		writeErr(w, fail(http.StatusBadRequest, "The terminal's size isn't valid"))
		return
	}
	device, _ := r.Context().Value(deviceKey{}).(string)
	// It outlives this request.
	ctx, cancel := context.WithCancel(context.Background())
	sc := &screen{id: randomHex(16), device: device, since: time.Now(), cancel: cancel,
		em: cvt.NewEmulator(req.Cols, req.Rows), rev: 1, changed: make(chan struct{}), status: screenStarting}
	sc.idle = time.AfterFunc(screenIdle, func() { s.screens.close(sc) })
	s.screens.add(sc)
	go func() {
		s.runScreen(ctx, sc, r.PathValue("name"), req.Cols, req.Rows)
		// Keep saying why it closed until the watch stops asking or leaves.
		<-ctx.Done()
		sc.idle.Stop()
		_ = sc.em.Close()
	}()
	writeJSON(w, http.StatusCreated, map[string]string{"id": sc.id})
}

// close lets go of a screen at once. Its program is ended after, which can
// take a few seconds.
func (ss *screens) close(sc *screen) {
	ss.mu.Lock()
	delete(ss.open, sc.id)
	ss.mu.Unlock()
	sc.cancel()
}

func (ss *screens) add(sc *screen) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if ss.open == nil {
		ss.open = map[string]*screen{}
	}
	var oldest *screen
	n := 0
	for _, o := range ss.open {
		if o.device != sc.device {
			continue
		}
		n++
		if oldest == nil || o.since.Before(oldest.since) {
			oldest = o
		}
	}
	if n >= maxScreens {
		delete(ss.open, oldest.id)
		oldest.cancel()
	}
	ss.open[sc.id] = sc
}

// runScreen keeps the screen attached until the session or ctx ends.
func (s *Server) runScreen(ctx context.Context, sc *screen, name string, cols, rows int) {
	// What the emulator sends the program: keys, and answers to its
	// questions. It must be read even with no program left to get it, as
	// the emulator waits for that.
	var pty struct {
		sync.Mutex
		w interface{ Write([]byte) (int, error) }
	}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := sc.em.Read(buf)
			pty.Lock()
			w := pty.w
			pty.Unlock()
			if n > 0 && w != nil {
				_, _ = w.Write(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()

	say := func(text string) { sc.output([]byte("\x1b[2m" + text + "\x1b[0m\r\n")) }
	err := s.prepareAttach(name, true, say)
	if ctx.Err() != nil {
		return
	}
	var sess *session
	if err == nil {
		sess, err = s.command(name, agent.AttachArgv(), false, cols, rows)
	}
	if err != nil {
		sc.set(screenClosed, err.Error())
		return
	}
	defer sess.stop()
	pty.Lock()
	pty.w = sess.pty
	pty.Unlock()
	sc.set(screenOpen, "")

	outDone := make(chan struct{})
	go func() {
		defer close(outDone)
		buf := make([]byte, 32<<10)
		for {
			n, err := sess.pty.Read(buf)
			if n > 0 {
				sc.output(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	recheck := time.NewTicker(recheckEvery)
	defer recheck.Stop()
	// Set once there's no more output.
	var exited <-chan error
	var gaveUp <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-recheck.C:
			if !s.Devices.Has(sc.device) {
				s.screens.close(sc)
				return
			}
		case <-outDone:
			outDone, exited, gaveUp = nil, sess.exited, time.After(screenEnds)
		case err := <-exited:
			message := "Detached"
			if err != nil {
				message = "The session ended: " + err.Error()
			}
			sc.set(screenClosed, message)
			return
		case <-gaveUp:
			sc.set(screenClosed, "Detached")
			return
		}
	}
}

// output draws what the program wrote.
func (sc *screen) output(b []byte) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	_, _ = sc.em.Write(b)
	sc.bump()
	if sc.late != nil {
		sc.late.Stop()
	}
	sc.late = time.AfterFunc(cvt.SyncTimeout, func() {
		sc.mu.Lock()
		defer sc.mu.Unlock()
		sc.bump()
	})
}

func (sc *screen) set(status, message string) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.status, sc.message = status, message
	sc.bump()
}

// bump wakes the requests waiting for a change. Callers hold sc.mu.
func (sc *screen) bump() {
	sc.rev++
	close(sc.changed)
	sc.changed = make(chan struct{})
}

// showScreen answers with the screen once it's newer than after, or as it is
// when wait seconds pass first.
func (s *Server) showScreen(sc *screen, w http.ResponseWriter, r *http.Request) error {
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	secs, _ := strconv.Atoi(r.URL.Query().Get("wait"))
	timeout := time.NewTimer(min(time.Duration(max(secs, 0))*time.Second, maxScreenWait))
	defer timeout.Stop()

	sc.mu.Lock()
	rev, changed := sc.rev, sc.changed
	sc.mu.Unlock()
	if rev == after {
		select {
		case <-changed:
			time.Sleep(screenSettle)
		case <-timeout.C:
		case <-r.Context().Done():
			return nil
		}
	}
	v := sc.view(after)
	// The device may have been signed out while this waited.
	if !s.Devices.Has(sc.device) {
		s.screens.close(sc)
		return s.errSignedOut()
	}
	writeJSON(w, http.StatusOK, v)
	return nil
}

// screenInput types text, presses a key or scrolls. Text never presses
// Enter, so it can be read on the screen before it's sent.
func screenInput(sc *screen, w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Text string `json:"text"`
		Key  string `json:"key"`
		// Scroll is turns of the mouse wheel, up when positive.
		Scroll int `json:"scroll"`
	}
	if err := readJSON(r, &req); err != nil {
		return err
	}
	var send func(em *cvt.Emulator)
	switch {
	case req.Text != "":
		// As dictation from the Wio is: on one line, with "forward slash"
		// as /, and a space so the next one continues the sentence.
		text := whisper.CleanText(req.Text)
		if text == "" {
			return fail(http.StatusBadRequest, "There's nothing to type")
		}
		send = func(em *cvt.Emulator) { em.SendText(text + " ") }
	case req.Key != "":
		key, ok := screenKeys[req.Key]
		if !ok {
			return fail(http.StatusBadRequest, "There's no key called %s", req.Key)
		}
		send = func(em *cvt.Emulator) { em.SendKey(key) }
	case req.Scroll != 0:
		// tmux scrolls its history with the wheel, and goes back to the live
		// screen at the end.
		button, n := cvt.MouseWheelUp, req.Scroll
		if n < 0 {
			button, n = cvt.MouseWheelDown, -n
		}
		send = func(em *cvt.Emulator) {
			for range min(n, maxScroll) {
				em.SendMouse(cvt.MouseWheel{X: em.Width() / 2, Y: em.Height() / 2, Button: button})
			}
		}
	default:
		return fail(http.StatusBadRequest, "There's nothing to type")
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	switch sc.status {
	case screenStarting:
		return fail(http.StatusConflict, "The terminal is still opening")
	case screenClosed:
		return fail(http.StatusConflict, "This terminal was closed")
	}
	send(sc.em)
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
	return nil
}

var screenKeys = map[string]uv.KeyPressEvent{
	"enter":     {Code: uv.KeyEnter},
	"esc":       {Code: uv.KeyEscape},
	"tab":       {Code: uv.KeyTab},
	"shift-tab": {Code: uv.KeyTab, Mod: uv.ModShift},
	"backspace": {Code: uv.KeyBackspace},
	"up":        {Code: uv.KeyUp},
	"down":      {Code: uv.KeyDown},
	"left":      {Code: uv.KeyLeft},
	"right":     {Code: uv.KeyRight},
	"ctrl-c":    {Code: 'c', Mod: uv.ModCtrl},
}

func (sc *screen) view(after int64) ScreenView {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	em := sc.em
	v := ScreenView{Rev: sc.rev, Status: sc.status, Message: sc.message, Cols: em.Width(), Rows: em.Height()}
	if !em.CursorHidden() {
		p := em.CursorPosition()
		v.Cursor = &ScreenCursor{X: p.X, Y: p.Y}
	}
	if sc.rev == after {
		return v
	}
	for y := range v.Rows {
		v.Lines = append(v.Lines, screenLine(em, y))
	}
	return v
}

// screenLine is one row, without the blanks at its end.
func screenLine(em *cvt.Emulator, y int) []ScreenRun {
	runs := []ScreenRun{}
	next := 0 // the column after the last run
	for x := 0; x < em.Width(); {
		c := em.CellAt(x, y)
		run, width := ScreenRun{X: x, Text: " "}, 1
		if c != nil {
			if c.Content != "" {
				run.Text = c.Content
			}
			width = max(c.Width, 1)
			run.FG, run.BG = screenColor(c.Style.Fg), screenColor(c.Style.Bg)
			run.Bold = c.Style.Attrs&uv.AttrBold != 0
			run.Faint = c.Style.Attrs&uv.AttrFaint != 0
			run.Reverse = c.Style.Attrs&uv.AttrReverse != 0
			if c.Style.Attrs&uv.AttrConceal != 0 {
				run.Text = strings.Repeat(" ", width)
			}
		}
		x += width
		if run.Text == " " && run.BG == "" && !run.Reverse {
			continue // the client's background shows through
		}
		gap := run.X > next
		if n := len(runs); n > 0 && sameStyle(runs[n-1], run) && !(gap && (run.BG != "" || run.Reverse)) {
			// A gap has no background, so only runs without one reach
			// across it.
			runs[n-1].Text += strings.Repeat(" ", run.X-next) + run.Text
		} else {
			runs = append(runs, run)
		}
		next = x
	}
	return runs
}

func sameStyle(a, b ScreenRun) bool {
	return a.FG == b.FG && a.BG == b.BG && a.Bold == b.Bold && a.Faint == b.Faint && a.Reverse == b.Reverse
}

func screenColor(c interface{ RGBA() (r, g, b, a uint32) }) string {
	switch c := c.(type) {
	case nil:
		return ""
	case ansi.BasicColor:
		return strconv.Itoa(int(c))
	case ansi.IndexedColor:
		if c < 16 {
			return strconv.Itoa(int(c))
		}
	}
	r, g, b, _ := c.RGBA()
	return fmt.Sprintf("%02x%02x%02x", r>>8, g>>8, b>>8)
}
