package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cmrigney/sbx-projects/internal/acp"
	"github.com/cmrigney/sbx-projects/internal/sbx"
	"github.com/cmrigney/sbx-projects/internal/store"
)

func init() {
	tickEvery = 5 * time.Millisecond
	flushEvery = 2 * time.Millisecond
	cancelWait = 200 * time.Millisecond
	demoPause = time.Millisecond
	progressEvery = 20 * time.Millisecond
}

// fakeTools stand in for the API's.
type fakeTools struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeTools) Tools() []Tool {
	var out []Tool
	for _, n := range []string{"list_projects", "list_sandboxes", "start_sandbox", "open_draft_pr"} {
		out = append(out, Tool{Name: n, Label: "Label of " + n, Schema: map[string]any{"type": "object"}})
	}
	return out
}

func (f *fakeTools) Call(ctx context.Context, name string, args json.RawMessage, h Host) (string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, name)
	f.mu.Unlock()
	switch name {
	case "list_projects":
		return `[{"id":1,"name":"repo"}]`, nil
	case "list_sandboxes":
		return `[{"name":"claude-a","canPR":true}]`, nil
	case "start_sandbox":
		h.AddStarted("claude-new", 1)
		h.Card("claude-new")
		return `{}`, nil
	case "open_draft_pr":
		if !h.Confirm(ctx, "Open a draft PR?", "Open draft PR") {
			return "", errors.New("The user said no")
		}
		return `{}`, nil
	}
	return "", errors.New("unknown")
}

type rig struct {
	*Service
	mock  *sbx.Mock
	tools *fakeTools
	stop  func()
}

func newRig(t *testing.T, st *store.Store, lock string, patience time.Duration, mock *sbx.Mock) *rig {
	t.Helper()
	if st == nil {
		var err error
		if st, err = store.Open(":memory:"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
	}
	if mock == nil {
		mock = sbx.NewMock(nil)
		mock.Agent = DemoAgent
	}
	tools := &fakeTools{}
	s, err := New(Options{Store: st, Backend: mock, Tools: tools, LockPath: lock, Patience: patience})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	stop := sync.OnceFunc(func() { cancel(); <-done })
	t.Cleanup(stop)
	return &rig{s, mock, tools, stop}
}

// until waits for the chat to satisfy ok.
func (r *rig) until(t *testing.T, what string, ok func(Event) bool) Event {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for {
		ev := r.Snapshot()
		if ok(ev) {
			return ev
		}
		if time.Now().After(deadline) {
			b, _ := json.MarshalIndent(ev, "", " ")
			t.Fatalf("timed out waiting for %s: %s", what, b)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func kinds(ev Event) string {
	var out []string
	for _, it := range ev.Items {
		out = append(out, it.Kind)
	}
	return strings.Join(out, " ")
}

func idleWith(n int) func(Event) bool {
	return func(ev Event) bool { return ev.State.Status == StatusIdle && len(ev.Items) >= n }
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestFirstMessageMakesTheSandboxAndAnswers(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil, "", 0, nil)
	must(t, r.Send("  hello ", Viewing{}, Upload{}))
	ev := r.until(t, "a reply", idleWith(2))
	if kinds(ev) != "user text" || ev.Items[0].Text != "hello" || !strings.HasPrefix(ev.Items[1].Text, "I'm the assistant.") {
		t.Fatalf("items = %+v", ev.Items)
	}
	if ev.State.Title != "hello" || len(ev.State.Models) != 3 {
		t.Fatalf("state = %+v", ev.State)
	}
	list, _ := r.mock.List(context.Background())
	if len(list) != 1 || list[0].Name != SandboxName || list[0].Agent != "claude" || len(list[0].Workspaces) != 0 {
		t.Fatalf("sandboxes = %+v, want one with no host folder", list)
	}
	if k := r.mock.Kits(SandboxName); !slices.Equal(k, DefaultKits) {
		t.Fatalf("kits = %v", k)
	}
	if err := r.Send(" \n", Viewing{}, Upload{}); err != ErrEmpty {
		t.Fatalf("empty message: %v", err)
	}
}

func TestToolsShowTheirLabelAndCard(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil, "", 0, nil)
	must(t, r.Send("start something", Viewing{}, Upload{}))
	ev := r.until(t, "a reply", idleWith(4))
	if kinds(ev) != "user tool tool text" {
		t.Fatalf("kinds = %s", kinds(ev))
	}
	if it := ev.Items[2]; it.Title != "Label of start_sandbox" || it.Status != ToolDone || it.Sandbox != "claude-new" {
		t.Fatalf("tool = %+v", it)
	}
}

func TestAsk(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ option, answer, status string }{{"yes", "Open draft PR", ToolDone}, {"no", "Don't", ToolFailed}} {
		r := newRig(t, nil, "", 0, nil)
		must(t, r.Send("open a pull request", Viewing{}, Upload{}))
		ev := r.until(t, "a question", func(ev Event) bool { return ev.State.Status == StatusWaiting })
		ask := ev.Items[slices.IndexFunc(ev.Items, func(it Item) bool { return it.Kind == KindAsk })]
		must(t, r.Answer(ask.ID, "nonsense"))
		must(t, r.Answer(ask.ID, tc.option))
		ev = r.until(t, "the answer", idleWith(5))
		if got := *find(ev, ask.ID); got.Answer != tc.answer {
			t.Fatalf("ask = %+v", got)
		}
		if tool := ev.Items[2]; tool.Status != tc.status {
			t.Fatalf("%s: tool = %+v", tc.option, tool)
		}
	}
}

func find(ev Event, id int64) *Item {
	for i := range ev.Items {
		if ev.Items[i].ID == id {
			return &ev.Items[i]
		}
	}
	return nil
}

func TestCancelStopsAndDropsWhatWaits(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil, "", 0, nil)
	must(t, r.Send("open a pull request", Viewing{}, Upload{}))
	r.until(t, "a question", func(ev Event) bool { return ev.State.Status == StatusWaiting })
	must(t, r.Send("and another thing", Viewing{}, Upload{}))
	must(t, r.Cancel())
	ev := r.until(t, "stopping", func(ev Event) bool {
		return ev.State.Status == StatusIdle && strings.HasSuffix(kinds(ev), "notice")
	})
	for _, it := range ev.Items {
		if it.Status == ToolRunning || it.Kind == KindAsk && it.Answer != "Not answered" {
			t.Fatalf("left open: %+v", it)
		}
	}
	// It still answers afterwards.
	n := len(ev.Items)
	must(t, r.Send("hello", Viewing{}, Upload{}))
	r.until(t, "a reply after stopping", idleWith(n+2))
}

func TestMessagesWaitTheirTurn(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil, "", 0, nil)
	must(t, r.Send("one", Viewing{}, Upload{}))
	must(t, r.Send("two", Viewing{}, Upload{}))
	ev := r.until(t, "both replies", idleWith(4))
	if kinds(ev) != "user user text text" {
		t.Fatalf("kinds = %s", kinds(ev))
	}
}

func TestNewChatStartsOver(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil, "", 0, nil)
	must(t, r.Send("hello", Viewing{}, Upload{}))
	before := r.until(t, "a reply", idleWith(2))
	must(t, r.NewChat())
	ev := r.until(t, "an empty chat", func(ev Event) bool { return ev.State.Chat != before.State.Chat })
	if len(ev.Items) != 0 || ev.State.Title != "" {
		t.Fatalf("event = %+v", ev)
	}
	must(t, r.Send("again", Viewing{}, Upload{}))
	ev = r.until(t, "a reply", idleWith(2))
	if ev.Items[0].ID <= before.Items[1].ID {
		t.Fatal("an ID was used again in a new chat")
	}
	// In the middle of a turn too.
	must(t, r.Send("open a pull request", Viewing{}, Upload{}))
	r.until(t, "a question", func(ev Event) bool { return ev.State.Status == StatusWaiting })
	must(t, r.NewChat())
	r.until(t, "an empty chat", func(ev Event) bool { return ev.State.Status == StatusIdle && len(ev.Items) == 0 })
}

func TestSettings(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil, "", 0, nil)
	bad, limit, model := 0, 3, "sonnet"
	if r.Configure(nil, &bad) != ErrLimit {
		t.Fatal("accepted a limit of 0")
	}
	must(t, r.Configure(&model, &limit))
	r.until(t, "the settings", func(ev Event) bool { return ev.State.Model == "sonnet" && ev.State.Limit == 3 })
}

// agentFunc answers requests with fn and records them.
type agentFunc struct {
	fn func(method string, params json.RawMessage) (any, error)
}

func (a agentFunc) Notify(string, json.RawMessage) {}
func (a agentFunc) Request(_ context.Context, m string, p json.RawMessage) (any, error) {
	return a.fn(m, p)
}

func scripted(fn func(method string, params json.RawMessage) (any, error)) *sbx.Mock {
	m := sbx.NewMock(nil)
	m.Agent = func(rwc io.ReadWriteCloser) { <-acp.NewConn(rwc, agentFunc{fn}).Done() }
	return m
}

func TestSignedOutAgentSaysHowToSignIn(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil, "", 0, scripted(func(m string, _ json.RawMessage) (any, error) {
		if m == "session/new" {
			return nil, &acp.Error{Code: acp.CodeAuthRequired, Message: "Authentication required"}
		}
		return map[string]any{}, nil
	}))
	must(t, r.Send("hello", Viewing{}, Upload{}))
	ev := r.until(t, "an error", func(ev Event) bool { return strings.HasSuffix(kinds(ev), "error") && ev.State.Status == StatusIdle })
	if it := ev.Items[len(ev.Items)-1]; !it.SignIn {
		t.Fatalf("item = %+v", it)
	}
}

func TestSaysWhatTheUserIsLookingAt(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	prompt := ""
	r := newRig(t, nil, "", 0, scripted(func(m string, p json.RawMessage) (any, error) {
		switch m {
		case "session/new":
			return map[string]any{"sessionId": "s"}, nil
		case "session/prompt":
			mu.Lock()
			prompt = string(p)
			mu.Unlock()
			return map[string]string{"stopReason": "refusal"}, nil
		}
		return map[string]any{}, nil
	}))
	must(t, r.Send("what is this doing?", Viewing{Project: "repo", Sandbox: "claude-a"}, Upload{}))
	ev := r.until(t, "the turn to end", func(ev Event) bool { return ev.State.Status == StatusIdle && strings.HasSuffix(kinds(ev), "notice") })
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(prompt, "sandbox claude-a in project repo") {
		t.Fatalf("prompt = %s", prompt)
	}
	if ev.Items[0].Text != "what is this doing?" {
		t.Fatalf("the chat should show only what was typed: %+v", ev.Items[0])
	}
}

func TestModelCanBePickedBeforeTheFirstMessage(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var calls []string
	r := newRig(t, nil, "", 0, scripted(func(m string, p json.RawMessage) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		switch m {
		case "session/new":
			return map[string]any{"sessionId": "s"}, nil
		case "session/set_config_option":
			calls = append(calls, string(p))
		case "session/prompt":
			calls = append(calls, "prompt")
			return map[string]string{"stopReason": "end_turn"}, nil
		}
		return map[string]any{}, nil
	}))
	r.until(t, "the models", func(ev Event) bool {
		return slices.ContainsFunc(ev.State.Models, func(o Option) bool { return o == Option{ID: "opus", Label: "Opus"} })
	})
	model := "opus"
	must(t, r.Configure(&model, nil))
	r.until(t, "the pick", func(ev Event) bool { return ev.State.Model == "opus" })
	must(t, r.Send("hello", Viewing{}, Upload{}))
	r.until(t, "the prompt", func(Event) bool { mu.Lock(); defer mu.Unlock(); return len(calls) > 1 })
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 2 || !strings.Contains(calls[0], `"value":"opus"`) || calls[1] != "prompt" {
		t.Fatalf("calls = %q", calls)
	}
}

// Two processes on one database: the one that isn't running the agent sees
// everything, and what it asks reaches the other.
func TestTwoProcessesShareTheChat(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	open := func() *store.Store {
		st, err := store.Open(filepath.Join(dir, "db"))
		must(t, err)
		t.Cleanup(func() { st.Close() })
		return st
	}
	mock := sbx.NewMock(nil)
	mock.Agent = DemoAgent
	lock := filepath.Join(dir, "lock")
	server := newRig(t, open(), lock, 0, mock)
	tui := newRig(t, open(), lock, time.Hour, mock)

	must(t, tui.Send("open a pull request", Viewing{}, Upload{}))
	ev := tui.until(t, "the question in the other process", func(ev Event) bool { return ev.State.Status == StatusWaiting })
	if tui.owner || len(tui.tools.calls) != 0 || len(server.tools.calls) == 0 {
		t.Fatal("the patient process ran the agent")
	}
	must(t, tui.Answer(ev.Items[len(ev.Items)-1].ID, "yes"))
	want := server.until(t, "the reply", idleWith(5))
	got := tui.until(t, "the reply in the other process", idleWith(5))
	if a, b := got.Items[4].Text, want.Items[4].Text; a != b {
		t.Fatalf("%q != %q", a, b)
	}
	must(t, tui.NewChat())
	tui.until(t, "the new chat", func(ev Event) bool { return len(ev.Items) == 0 })
	server.until(t, "the new chat", func(ev Event) bool { return len(ev.Items) == 0 })

	// The server closes in the middle of a turn.
	must(t, tui.Send("open a pull request", Viewing{}, Upload{}))
	tui.until(t, "a question", func(ev Event) bool { return ev.State.Status == StatusWaiting })
	server.stop()
	ev = tui.until(t, "the turn to be cut short", func(ev Event) bool { return ev.State.Status == StatusIdle })
	if it := ev.Items[len(ev.Items)-1]; it.Kind != KindNotice || !strings.Contains(it.Text, "cut short") {
		t.Fatalf("last item = %+v", it)
	}
}

// A process that dies says nothing; the next one to look clears up.
func TestCleansUpAfterAProcessThatDied(t *testing.T) {
	t.Parallel()
	st, err := store.Open(":memory:")
	must(t, err)
	t.Cleanup(func() { st.Close() })
	b, _ := json.Marshal(saved{State: State{Chat: 4, Status: StatusWorking}, Session: "demo-session", Next: 3})
	tool, _ := json.Marshal(Item{ID: 2, Kind: KindTool, Status: ToolRunning})
	must(t, st.SaveAssistant(9, string(b), []store.AssistantItem{{Seq: 2, Data: string(tool)}}, false))
	r := newRig(t, st, "", time.Hour, nil)
	ev := r.until(t, "idle", func(ev Event) bool { return ev.State.Status == StatusIdle })
	if kinds(ev) != "tool notice" || ev.Items[0].Status != ToolFailed || ev.State.Chat != 4 {
		t.Fatalf("event = %+v", ev)
	}
}

func TestResumesTheSessionAfterARestart(t *testing.T) {
	t.Parallel()
	st, err := store.Open(":memory:")
	must(t, err)
	t.Cleanup(func() { st.Close() })
	mock := sbx.NewMock(nil)
	mock.Agent = DemoAgent
	a := newRig(t, st, "", 0, mock)
	must(t, a.Send("hello", Viewing{}, Upload{}))
	a.until(t, "a reply", idleWith(2))
	a.stop()
	must(t, mock.Stop(context.Background(), SandboxName))

	b := newRig(t, st, "", 0, mock)
	must(t, b.Send("hello again", Viewing{}, Upload{}))
	if ev := b.until(t, "a reply", idleWith(4)); kinds(ev) != "user text user text" {
		t.Fatalf("kinds = %s, want the session picked up without a notice", kinds(ev))
	}
	b.stop()
	must(t, mock.Remove(context.Background(), SandboxName))
	c := newRig(t, st, "", 0, mock)
	must(t, c.Send("still there?", Viewing{}, Upload{}))
	if ev := c.until(t, "a reply", idleWith(7)); kinds(ev) != "user text user text user notice text" {
		t.Fatalf("kinds = %s, want a notice that it forgot", kinds(ev))
	}
}

// Claude Code drops a tool call that is silent for a minute, so a slow one
// reports progress.
func TestSlowToolsReportProgress(t *testing.T) {
	t.Parallel()
	seen := make(chan string, 8)
	mock := sbx.NewMock(nil)
	mock.Agent = func(rwc io.ReadWriteCloser) {
		var conn *acp.Conn
		ready := make(chan struct{})
		conn = acp.NewConn(rwc, notes{seen, func(m string) (any, error) {
			<-ready
			switch m {
			case "initialize":
				return map[string]any{"agentCapabilities": map[string]any{"mcpCapabilities": map[string]bool{"acp": true}}}, nil
			case "session/new":
				return map[string]any{"sessionId": "s"}, nil
			case "session/prompt":
				_ = conn.Call(context.Background(), "mcp/message", map[string]any{"serverId": serverID, "requestId": "r1", "method": "tools/call",
					"params": map[string]any{"name": "open_draft_pr", "_meta": map[string]any{"progressToken": 7}}}, nil)
				return map[string]string{"stopReason": "end_turn"}, nil
			}
			return map[string]any{}, nil
		}})
		close(ready)
		<-conn.Done()
	}
	r := newRig(t, nil, "", 0, mock)
	must(t, r.Send("hello", Viewing{}, Upload{}))
	select {
	case got := <-seen:
		for _, want := range []string{`"requestId":"r1"`, `"progressToken":7`, `"notifications/progress"`} {
			if !strings.Contains(got, want) {
				t.Fatalf("progress = %s, want %s in it", got, want)
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no progress while the tool waits for the user")
	}
}

type notes struct {
	seen chan string
	fn   func(method string) (any, error)
}

func (n notes) Notify(m string, p json.RawMessage) {
	if m == "mcp/message" {
		select {
		case n.seen <- string(p):
		default:
		}
	}
}
func (n notes) Request(_ context.Context, m string, _ json.RawMessage) (any, error) { return n.fn(m) }

func TestFilesOfDroppedMessagesAreDeleted(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil, "", 0, nil)
	attach := func() Upload {
		dir := filepath.Join(t.TempDir(), "up")
		must(t, os.Mkdir(dir, 0o700))
		must(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x"), 0o644))
		return Upload{Dir: dir, Names: []string{"a.txt"}}
	}
	for _, drop := range []func() error{r.Cancel, r.NewChat} {
		must(t, r.Send("open a pull request", Viewing{}, Upload{}))
		r.until(t, "a question", func(ev Event) bool { return ev.State.Status == StatusWaiting })
		up := attach()
		must(t, r.Send("and this", Viewing{}, up))
		r.until(t, "the file", func(ev Event) bool {
			l := ev.Items[len(ev.Items)-1]
			return len(l.Files) == 1 && l.Files[0].Name == "a.txt"
		})
		must(t, drop())
		r.until(t, "idle", func(ev Event) bool { return ev.State.Status == StatusIdle })
		if _, err := os.Stat(up.Dir); !os.IsNotExist(err) {
			t.Fatalf("the file is still on the host: %v", err)
		}
	}
	if got := r.mock.Copied(SandboxName); len(got) != 0 {
		t.Fatalf("copied %v", got)
	}

	// One that has gone says so, rather than sending the words alone.
	up := attach()
	must(t, os.Remove(filepath.Join(up.Dir, "a.txt")))
	must(t, r.Send("look", Viewing{}, up))
	ev := r.until(t, "an error", idleWith(2))
	if l := ev.Items[len(ev.Items)-1]; l.Kind != KindError || !strings.Contains(l.Text, "Send them again") {
		t.Fatalf("last = %+v", l)
	}
}

func TestSaysWhenSbxIsTooOld(t *testing.T) {
	t.Parallel()
	old := createError(errors.New(`sbx create: error: agent "claude" is already registered (built-in agents cannot be overridden by a kit)`))
	if !strings.Contains(old.Error(), "0.51 or later") {
		t.Fatal(old)
	}
	if err := createError(errors.New("disk full")); !strings.Contains(err.Error(), "disk full") {
		t.Fatal(err)
	}
}
