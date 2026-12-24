package ui

import (
	"cmp"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"

	"github.com/cmrigney/sbx-projects/internal/assistant"
)

// chatView is the assistant's chat. The TUI shows it over its lists, and
// ChatProgram on a terminal of its own.
type chatView struct {
	src   assistant.Chat
	state assistant.State
	items []assistant.Item

	field *textField
	sc    int
	// follow keeps the newest words in view until the user scrolls up.
	follow bool
	// room is how many lines of the chat showed at the last drawing.
	room int
	// pick is the highlighted answer to an open question, or -1.
	pick   int
	asked  int64
	err    string
	events <-chan assistant.Event
	cancel func()

	// viewing says what the user has open, and open shows a sandbox. Both
	// are nil on a terminal of its own.
	viewing func() assistant.Viewing
	open    func(sandbox string) tea.Cmd
	// show opens a picture full size, where there is somewhere to.
	show func(image int64) tea.Cmd
	// thumbs are previews of the pictures by ID, and loading says one is
	// being made.
	thumbs  map[int64]*thumb
	loading bool
}

type chatMsg struct {
	from <-chan assistant.Event
	ev   assistant.Event
	ok   bool
}

func newChatView(src assistant.Chat) *chatView {
	c := &chatView{src: src, field: newField(""), follow: true, pick: -1, thumbs: map[int64]*thumb{}}
	c.take(src.Snapshot())
	return c
}

// listen subscribes to the chat's changes.
func (c *chatView) listen() tea.Cmd {
	c.close()
	c.events, c.cancel = c.src.Subscribe()
	return c.next()
}

func (c *chatView) next() tea.Cmd {
	ch := c.events
	return func() tea.Msg {
		ev, ok := <-ch
		return chatMsg{ch, ev, ok}
	}
}

func (c *chatView) close() {
	if c.cancel != nil {
		c.cancel()
		c.cancel, c.events = nil, nil
	}
}

func (c *chatView) update(msg chatMsg) tea.Cmd {
	switch {
	case msg.from != c.events:
		return nil
	case !msg.ok:
		// Fell behind; a new subscription starts from a snapshot.
		return c.listen()
	}
	c.take(msg.ev)
	return tea.Batch(c.next(), c.loadPicture())
}

func (c *chatView) take(ev assistant.Event) {
	if ev.State.Chat != c.state.Chat {
		clear(c.thumbs)
	}
	c.state = ev.State
	if ev.Type == "snapshot" {
		c.items = nil
	}
	for _, it := range ev.Items {
		i, ok := slices.BinarySearchFunc(c.items, it.ID, func(a assistant.Item, id int64) int { return cmp.Compare(a.ID, id) })
		if ok {
			c.items[i] = it
		} else {
			c.items = slices.Insert(c.items, i, it)
		}
	}
	if q := c.question(); q == nil {
		c.pick, c.asked = -1, 0
	} else if q.ID != c.asked {
		c.pick, c.asked = -1, q.ID
	}
}

// question is the oldest one still open.
func (c *chatView) question() *assistant.Item {
	if c.state.Status != assistant.StatusWaiting {
		return nil
	}
	for i := range c.items {
		if c.items[i].Kind == assistant.KindAsk && c.items[i].Answer == "" {
			return &c.items[i]
		}
	}
	return nil
}

func (c *chatView) busy() bool { return c.state.Status != assistant.StatusIdle }

func (c *chatView) note(err error) {
	c.err = ""
	if err != nil {
		c.err = err.Error()
	}
}

func (c *chatView) scroll(d int) {
	if d < 0 {
		c.follow = false
	}
	c.sc = max(0, c.sc+d)
}

// key handles a key the chat uses. Closing it is up to the caller.
func (c *chatView) key(k tea.KeyPressMsg) {
	empty := len(c.field.r) == 0
	q := c.question()
	switch key := k.String(); key {
	case "enter":
		c.submit()
	case "up":
		c.scroll(-1)
	case "down":
		c.scroll(1)
	case "pgup":
		c.scroll(-max(1, c.room-1))
	case "pgdown":
		c.scroll(max(1, c.room-1))
	case "ctrl+x":
		c.stop()
	case "ctrl+n":
		c.note(c.src.NewChat())
	case "ctrl+o":
		c.nextModel()
	case "tab", "shift+tab":
		if q != nil && len(q.Options) > 0 {
			n := len(q.Options)
			if key == "tab" {
				c.pick = (c.pick + 1) % n
			} else {
				c.pick = (max(c.pick, 0) + n - 1) % n
			}
		}
	default:
		if n := int(k.Code - '1'); q != nil && empty && n >= 0 && n < len(q.Options) {
			c.note(c.src.Answer(q.ID, q.Options[n].ID))
			return
		}
		c.field.key(k)
	}
}

func (c *chatView) stop() {
	if c.busy() {
		c.note(c.src.Cancel())
	}
}

func (c *chatView) paste(text string) {
	c.field.insert(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"))
}

// submit sends what is typed. With a question open, naming an answer picks
// it, so one can be spoken too.
func (c *chatView) submit() {
	text := strings.TrimSpace(c.field.String())
	if q := c.question(); q != nil {
		pick := c.pick
		if text != "" {
			said := strings.ToLower(strings.Trim(text, " .!"))
			pick = slices.IndexFunc(q.Options, func(o assistant.Option) bool {
				return said == strings.ToLower(o.Label) || said == strings.ToLower(o.ID)
			})
		}
		if pick >= 0 {
			c.note(c.src.Answer(q.ID, q.Options[pick].ID))
			c.field = newField("")
			return
		}
	}
	if text == "" {
		return
	}
	var v assistant.Viewing
	if c.viewing != nil {
		v = c.viewing()
	}
	c.note(c.src.Send(text, v, assistant.Upload{}))
	if c.err == "" {
		c.field, c.follow = newField(""), true
	}
}

// nextModel picks the model after the current one, with the agent's own
// default first.
func (c *chatView) nextModel() {
	ids := []string{""}
	for _, m := range c.state.Models {
		ids = append(ids, m.ID)
	}
	if len(ids) == 1 {
		c.err = "Send a message first, then the models are known"
		return
	}
	next := ids[(slices.Index(ids, c.state.Model)+1)%len(ids)]
	c.note(c.src.Configure(&next, nil))
}

func (c *chatView) modelLabel() string {
	for _, m := range c.state.Models {
		if m.ID == c.state.Model {
			return m.Label
		}
	}
	if c.state.Model != "" {
		return c.state.Model
	}
	return "Default model"
}

// printable drops control characters, which would reach the terminal.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			return -1
		}
		return r
	}, s)
}

func (c *chatView) lines(w, spin int) []Line {
	var out []Line
	say := func(text, color string) {
		for _, p := range strings.Split(printable(text), "\n") {
			for _, s := range wrap(p, w) {
				out = append(out, L(S(s, color)))
			}
		}
	}
	last := ""
	for _, it := range c.items {
		// Steps in a row read as one list.
		if len(out) > 0 && !(it.Kind == assistant.KindTool && last == assistant.KindTool) {
			out = append(out, L())
		}
		last = it.Kind
		switch it.Kind {
		case assistant.KindUser:
			text := it.Text
			if len(it.Files) > 0 {
				var names []string
				for _, f := range it.Files {
					names = append(names, f.Name)
				}
				text = strings.TrimPrefix(text+"\nAttached: "+strings.Join(names, ", "), "\n")
			}
			for i, p := range strings.Split(printable(text), "\n") {
				for j, s := range wrap(p, w-2) {
					mark := "  "
					if i == 0 && j == 0 {
						mark = "› "
					}
					out = append(out, L(B(mark, cAcc), B(s, cAcc)))
				}
			}
		case assistant.KindText:
			out = append(out, renderMarkdown(printable(it.Text), w)...)
		case assistant.KindTool:
			mark, color := "✓ ", cOk
			switch it.Status {
			case assistant.ToolRunning:
				mark, color = string(spinner[spin%len(spinner)])+" ", cAcc
			case assistant.ToolFailed:
				mark, color = "✗ ", cBad
			}
			l := L(S(mark, color), S(printable(it.Title), cDim))
			if it.Sandbox != "" {
				name := S("  "+it.Sandbox, cCyan)
				if c.open != nil {
					sandbox := it.Sandbox
					name = name.click(func() tea.Cmd { return c.open(sandbox) })
				}
				l.segs = append(l.segs, name)
			}
			out = append(out, l)
			if it.Text != "" {
				for _, s := range wrap(strings.ReplaceAll(printable(it.Text), "\n", " "), w-2) {
					out = append(out, L(S("  "+s, cDim)))
				}
			}
		case assistant.KindImage:
			if it.Image != nil {
				out = append(out, c.pictureLines(it, w)...)
			}
		case assistant.KindAsk:
			say(it.Text, cWarn)
			if it.Answer != "" {
				out = append(out, L(S("→ "+it.Answer, cDim)))
				break
			}
			for i, o := range it.Options {
				id, opt := it.ID, o.ID
				l := L(B(fmt.Sprintf(" %d ", i+1), cAcc), S(o.Label, cFg)).click(func() tea.Cmd {
					c.note(c.src.Answer(id, opt))
					return nil
				})
				if id == c.asked && i == c.pick {
					l = l.G(gSel)
				}
				out = append(out, l)
			}
		case assistant.KindError:
			say(it.Text, cBad)
			if it.SignIn && c.open != nil {
				say("Ctrl+T opens a shell in its sandbox.", cDim)
			}
		default:
			say(it.Text, cDim)
		}
	}
	if len(c.items) == 0 {
		say("Ask about any of your projects, start sandboxes on them, or work something out that belongs to none.", cDim)
	}
	return out
}

func (c *chatView) statusLine(spin int) Line {
	switch {
	case c.err != "":
		return L(S(c.err, cBad))
	case c.state.Status == assistant.StatusWaiting:
		return L(S("Waiting for your answer", cWarn))
	case c.busy():
		text := cmp.Or(c.state.Detail, "Working")
		return L(S(string(spinner[spin%len(spinner)])+" ", cAcc), S(text+"…", cDim))
	}
	return L(S(c.modelLabel(), cFaint))
}

// inputLines wraps what is typed, with the cursor.
func (c *chatView) inputLines(w int) []Line {
	fw := max(4, w-2)
	if len(c.field.r) == 0 {
		return []Line{L(B("› ", cAcc), S(" ", cInv).onBg(gAcc), S("Message the assistant", cDim)).G(gSel)}
	}
	var out []Line
	line := L(B("› ", cAcc)).G(gSel)
	used := 0
	brk := func() {
		out = append(out, line)
		line, used = L(S("  ", cAcc)).G(gSel), 0
	}
	at := 0
	for i := 0; i <= len(c.field.r); i++ {
		r := ' '
		if i < len(c.field.r) {
			r = c.field.r[i]
		}
		if used+max(1, strw(string(r))) > fw {
			brk()
		}
		shown := r
		if r == '\n' || r == '\t' {
			shown = ' '
		}
		if i == c.field.pos {
			at = len(out)
			line.segs = append(line.segs, S(string(shown), cInv).onBg(gAcc))
		} else if i < len(c.field.r) {
			line.segs = append(line.segs, S(string(shown), cFg))
		}
		used += max(1, strw(string(shown)))
		if r == '\n' {
			brk()
		}
	}
	out = append(out, line)
	// The lines around the cursor stay in view.
	const most = 5
	if len(out) > most {
		from := min(max(0, at-most+1), len(out)-most)
		out = out[from : from+most]
	}
	return out
}

// draw fills the w×h area at (x, y).
func (c *chatView) draw(b *Buf, x, y, w, h, spin int) {
	in := c.inputLines(w)
	c.room = max(1, h-len(in)-1)
	lines := c.lines(w, spin)
	bottom := max(0, len(lines)-c.room)
	if c.follow || c.sc >= bottom {
		c.sc, c.follow = bottom, true
	}
	b.paint(x, y, w, c.room, lines, c.sc)
	status := c.statusLine(spin)
	if !c.follow {
		status = status.R(S("▾ more", cAcc))
	}
	b.paint(x, y+c.room, w, 1, []Line{status}, 0)
	b.paint(x, y+c.room+1, w, len(in), in, 0)
}

// ChatProgram is the chat on a terminal of its own.
type ChatProgram struct{ p *tea.Program }

// NewChatProgram draws the chat on tty. A terminal inside this process gets
// no signal when its size changes, so Resize says so.
func NewChatProgram(src assistant.Chat, tty *os.File, cols, rows int) *ChatProgram {
	return &ChatProgram{tea.NewProgram(&chatModel{chat: newChatView(src), theme: newTheme(true)},
		tea.WithInput(tty), tea.WithOutput(tty), tea.WithWindowSize(cols, rows), tea.WithoutSignalHandler(),
		tea.WithEnvironment([]string{"TERM=xterm-256color", "COLORTERM=truecolor"}))}
}

func (p *ChatProgram) Run() error {
	_, err := p.p.Run()
	return err
}

func (p *ChatProgram) Resize(cols, rows int) {
	go p.p.Send(tea.WindowSizeMsg{Width: cols, Height: rows})
}

func (p *ChatProgram) Quit() { go p.p.Kill() }

type chatModel struct {
	chat  *chatView
	theme *theme
	w, h  int
	spin  int
	buf   *Buf
	// spinning is set while a tick is due, so an idle chat sends nothing.
	spinning bool
}

// chatSpin is slower than the TUI's, as each step crosses the network.
const chatSpin = 400 * time.Millisecond

func (m *chatModel) Init() tea.Cmd { return tea.Batch(m.chat.listen(), m.spinCmd()) }

func (m *chatModel) spinCmd() tea.Cmd {
	if m.spinning || !m.chat.busy() {
		return nil
	}
	m.spinning = true
	return tick(chatSpin, spinTick{})
}

func (m *chatModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
	case spinTick:
		m.spin++
		m.spinning = false
		return m, m.spinCmd()
	case chatMsg:
		cmd := m.chat.update(msg)
		return m, tea.Batch(cmd, m.spinCmd())
	case pictureMsg:
		return m, m.chat.gotPicture(msg)
	case tea.PasteMsg:
		m.chat.paste(msg.Content)
	case tea.MouseWheelMsg:
		if msg.Mouse().Button == tea.MouseWheelUp {
			m.chat.scroll(-3)
		} else {
			m.chat.scroll(3)
		}
	case tea.MouseClickMsg:
		if mo := msg.Mouse(); m.buf != nil && mo.Button == tea.MouseLeft {
			if fn := m.buf.hitAt(mo.X, mo.Y); fn != nil {
				return m, fn()
			}
		}
	case tea.KeyPressMsg:
		switch msg.String() {
		case "ctrl+c":
			// Ctrl+C stops the nearest thing: the work, then what's typed,
			// then the chat.
			switch {
			case len(m.chat.field.r) > 0:
				m.chat.field = newField("")
			case m.chat.busy():
				m.chat.stop()
			default:
				m.chat.close()
				return m, tea.Quit
			}
		case "esc":
			m.chat.stop()
		default:
			m.chat.key(msg)
		}
	}
	return m, nil
}

func (m *chatModel) View() tea.View {
	var v tea.View
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	if m.w == 0 || m.h == 0 {
		return v
	}
	b := newBuf(m.w, m.h)
	m.chat.draw(b, 1, 0, max(8, m.w-2), m.h, m.spin)
	m.buf = b
	v.SetContent(b.render(m.theme))
	return v
}
