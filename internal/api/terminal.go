package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/creack/pty"

	"github.com/cmrigney/sbx-projects/internal/agent"
	"github.com/cmrigney/sbx-projects/internal/assistant"
	"github.com/cmrigney/sbx-projects/internal/core"
	"github.com/cmrigney/sbx-projects/internal/sbx"
)

// TerminalProtocol is the WebSocket subprotocol of the terminal. Browsers
// can't set headers on a WebSocket, so they send the token as a second
// subprotocol, "bearer.TOKEN", which is never echoed back.
const TerminalProtocol = "sbxp-terminal"

const bearerProtocol = "bearer."

// Close codes the terminal ends with besides the standard ones. Their
// reasons are written for people.
const (
	closeUnavailable websocket.StatusCode = 4000 + iota
	closeSignedOut
)

// terminalMsg is a text frame from the client. Keystrokes arrive as binary
// frames, and the terminal's output leaves as binary frames.
type terminalMsg struct {
	Type string `json:"type"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
	// Data is a dictate-audio message's audio, in base64.
	Data string `json:"data"`
}

// pingEvery keeps idle terminals from being dropped by NATs and proxies.
var pingEvery = 30 * time.Second

func terminalToken(r *http.Request) string {
	if t, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		return t
	}
	for _, field := range r.Header.Values("Sec-WebSocket-Protocol") {
		for _, p := range strings.Split(field, ",") {
			if t, ok := strings.CutPrefix(strings.TrimSpace(p), bearerProtocol); ok {
				return t
			}
		}
	}
	return ""
}

// terminal attaches to the agent's session over a WebSocket, as Enter does
// in the TUI: a stopped sandbox is resumed and a missing agent started
// first. Closing the socket detaches; the agent keeps running. With
// ?shell=1 it opens a shell in the sandbox instead, as $ does.
func (s *Server) terminal(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	shell := r.URL.Query().Get("shell") == "1"
	verb, argv, ended := "attach", agent.AttachArgv(), "Detached"
	if shell {
		verb, argv, ended = "open a shell", agent.ShellArgv(), "The shell exited"
	}
	s.serveTerminal(w, r, verb, ended, func(ctx context.Context, cols, rows int, say func(string)) (*session, error) {
		if err := s.prepareAttach(name, !shell, say); err != nil {
			return nil, err
		}
		return s.command(name, argv, shell, cols, rows)
	})
}

// chatTerminal is the assistant's chat drawn as a terminal, for clients
// with no chat of their own such as the Wio. With ?shell=1 it opens a shell
// in the assistant's sandbox instead, to sign in to its agent.
func (s *Server) chatTerminal(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("shell") == "1" {
		s.serveTerminal(w, r, "open a shell", "The shell exited", func(ctx context.Context, cols, rows int, say func(string)) (*session, error) {
			be := s.Monitor.svc.Backend
			list, err := be.List(ctx)
			if err != nil {
				return nil, err
			}
			i := slices.IndexFunc(list, func(b sbx.Sandbox) bool { return b.Name == assistant.SandboxName })
			if i < 0 {
				return nil, fail(http.StatusNotFound, "The assistant has no sandbox yet. Send it a message first.")
			}
			if !list[i].Running() {
				say("Starting the sandbox…")
				if err := be.Start(ctx, assistant.SandboxName); err != nil {
					return nil, err
				}
			}
			return s.command(assistant.SandboxName, agent.ShellArgv(), true, cols, rows)
		})
		return
	}
	s.serveTerminal(w, r, "open the assistant", "Closed the assistant", func(ctx context.Context, cols, rows int, say func(string)) (*session, error) {
		if s.Chat == nil || s.ChatProgram == nil {
			return nil, fail(http.StatusNotFound, "This server has no assistant")
		}
		return s.chatSession(cols, rows)
	})
}

// session is what a terminal shows.
type session struct {
	pty    *os.File
	resize func(cols, rows int)
	// exited gets how the session ended.
	exited chan error
	// stop ends the session and waits it out.
	stop func()
}

// command runs argv in a sandbox. A shell's status is that of its last
// command, so it isn't reported.
func (s *Server) command(name string, argv []string, shell bool, cols, rows int) (*session, error) {
	cmd := s.Monitor.svc.Backend.Interactive(name, argv...)
	// xterm.js draws 24-bit colour, which AttachArgv asks tmux for when it
	// sees this.
	cmd.Env = append(os.Environ(), "TERM=xterm-256color", "COLORTERM=truecolor")
	ptmx, err := pty.StartWithSize(cmd, winsize(cols, rows))
	if err != nil {
		return nil, err
	}
	waited, exited := make(chan error, 1), make(chan error, 1)
	go func() {
		err := cmd.Wait()
		waited <- err
		var ee *exec.ExitError
		if shell && errors.As(err, &ee) {
			err = nil
		}
		exited <- err
	}()
	return &session{pty: ptmx, exited: exited,
		resize: func(cols, rows int) { _ = pty.Setsize(ptmx, winsize(cols, rows)) },
		stop:   func() { stopAttach(cmd, ptmx, waited) }}, nil
}

// chatSession runs the chat program in this process, on a terminal of its
// own.
func (s *Server) chatSession(cols, rows int) (*session, error) {
	ptmx, tty, err := pty.Open()
	if err != nil {
		return nil, err
	}
	size := winsize(cols, rows)
	_ = pty.Setsize(ptmx, size)
	p := s.ChatProgram(tty, int(size.Cols), int(size.Rows))
	exited, done := make(chan error, 1), make(chan struct{})
	go func() {
		err := p.Run()
		// The reader sees the end once the program's side is closed.
		tty.Close()
		exited <- err
		close(done)
	}()
	return &session{pty: ptmx, exited: exited,
		resize: func(cols, rows int) {
			size := winsize(cols, rows)
			_ = pty.Setsize(ptmx, size)
			p.Resize(int(size.Cols), int(size.Rows))
		},
		stop: func() {
			p.Quit()
			// Closing first lets go of a program blocked on writing.
			ptmx.Close()
			<-done
		}}, nil
}

// Program is a terminal program that runs in this process.
type Program interface {
	Run() error
	Resize(cols, rows int)
	Quit()
}

// serveTerminal connects a WebSocket to the session open returns.
func (s *Server) serveTerminal(w http.ResponseWriter, r *http.Request, verb, ended string,
	open func(ctx context.Context, cols, rows int, say func(string)) (*session, error)) {
	dev, ok := s.Devices.Authenticate(terminalToken(r))
	if !ok {
		writeErr(w, fail(http.StatusUnauthorized, "This device isn't paired with %s. Pair it again with sbx-projects api --pair.", s.Name))
		return
	}
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		Subprotocols: []string{TerminalProtocol},
		// The token is sent by the page, never by the browser on its own as
		// a cookie would be, so another site can't open a terminal; the
		// Origin check would only break the dev server's proxy.
		InsecureSkipVerify: true,
	})
	if err != nil {
		return
	}
	defer c.CloseNow()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	say := func(text string) { _ = c.Write(ctx, websocket.MessageBinary, []byte("\x1b[2m"+text+"\x1b[0m\r\n")) }
	cols, _ := strconv.Atoi(r.URL.Query().Get("cols"))
	rows, _ := strconv.Atoi(r.URL.Query().Get("rows"))
	sess, err := open(ctx, cols, rows, say)
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) {
			c.Close(closeUnavailable, closeReason(ae.msg))
		} else {
			c.Close(closeUnavailable, closeReason("Could not "+verb+": "+err.Error()))
		}
		return
	}
	ptmx := sess.pty
	defer sess.stop()

	// The terminal's output.
	outDone := make(chan struct{})
	go func() {
		defer close(outDone)
		buf := make([]byte, 32<<10)
		for {
			n, err := ptmx.Read(buf)
			if n > 0 {
				if c.Write(ctx, websocket.MessageBinary, buf[:n]) != nil {
					cancel()
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()

	// Keystrokes, resizes, dictation and the Wio's menu.
	dictate := &dictation{speech: s.Speech, conn: c, ctx: ctx}
	go func() {
		defer cancel()
		defer dictate.stop()
		for {
			typ, b, err := c.Read(ctx)
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary {
				if _, err := ptmx.Write(b); err != nil {
					return
				}
				continue
			}
			var msg terminalMsg
			if json.Unmarshal(b, &msg) != nil {
				continue
			}
			switch msg.Type {
			case "resize":
				sess.resize(msg.Cols, msg.Rows)
			case "reply-copy", "reply-review":
				s.replyAction(ctx, c, r, msg.Type)
			default:
				dictate.handle(msg)
			}
		}
	}()

	ping := time.NewTicker(pingEvery)
	defer ping.Stop()
	recheck := time.NewTicker(recheckEvery)
	defer recheck.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-recheck.C:
			if !s.Devices.Has(dev.ID) {
				c.Close(closeSignedOut, "This device was signed out")
				return
			}
		case <-ping.C:
			pctx, pcancel := context.WithTimeout(ctx, 10*time.Second)
			err := c.Ping(pctx)
			pcancel()
			if err != nil {
				return
			}
		case <-outDone:
			// tmux exits when the client detaches with Ctrl+B d or the
			// session ends, and a shell when it's exited; let the last
			// output reach the socket first.
			err := <-sess.exited
			reason := ended
			if err != nil {
				reason = "The session ended: " + err.Error()
			}
			c.Close(websocket.StatusNormalClosure, closeReason(reason))
			return
		}
	}
}

// prepareAttach gets the sandbox ready to attach to, starting it or, when
// toAgent, its agent and waiting for that when needed. say shows progress
// in the terminal. A shell needs only the sandbox running.
func (s *Server) prepareAttach(name string, toAgent bool, say func(string)) error {
	m := s.Monitor
	m.mu.Lock()
	it, ok := m.lookup(name)
	if !ok {
		m.mu.Unlock()
		return fail(http.StatusNotFound, "There's no sandbox called %s", name)
	}
	if it.busy != "" {
		m.mu.Unlock()
		return fail(http.StatusConflict, "%s is busy: %s", name, it.busy)
	}
	var steps []core.Step
	var done string
	switch {
	case !it.running():
		steps, done = m.svc.Resume(it.rec), "Resumed "+name
	case toAgent && !it.agentUp:
		steps, done = []core.Step{m.svc.StartAgent(it.rec, "", true)}, "Started the agent in "+name
	}
	if toAgent {
		// Attaching reads the reply, as in the TUI.
		m.svc.MarkSeen(it.rec, it.probe)
		m.publish()
	}
	if len(steps) == 0 {
		m.mu.Unlock()
		return nil
	}
	for i, st := range steps {
		run, busy := st.Run, st.Busy
		steps[i].Run = func(ctx context.Context) (string, error) {
			say(busy + "…")
			return run(ctx)
		}
	}
	finished := m.run(name, steps, done)
	m.mu.Unlock()
	return <-finished
}

// stopAttach ends the attach client, which detaches it from tmux. Closing
// the pty hangs it up; one that ignores that is killed.
func stopAttach(cmd *exec.Cmd, ptmx io.Closer, exited chan error) {
	_ = ptmx.Close()
	select {
	case <-exited:
	case <-time.After(3 * time.Second):
		_ = cmd.Process.Kill()
		<-exited
	}
}

func winsize(cols, rows int) *pty.Winsize {
	if cols <= 0 || rows <= 0 {
		cols, rows = 80, 24
	}
	return &pty.Winsize{Cols: uint16(min(cols, 1000)), Rows: uint16(min(rows, 1000))}
}

// closeReason fits text into a close frame, whose reason is at most 123
// bytes.
func closeReason(text string) string {
	if len(text) <= 123 {
		return text
	}
	cut := 120
	for cut > 0 && !utf8Start(text[cut]) {
		cut--
	}
	return fmt.Sprintf("%s…", text[:cut])
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }
