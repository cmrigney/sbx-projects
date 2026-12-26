package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/cmrigney/sbx-projects/internal/assistant"
	"github.com/cmrigney/sbx-projects/internal/core"
	"github.com/cmrigney/sbx-projects/internal/sbx"
	"github.com/cmrigney/sbx-projects/internal/store"
)

// withChat gives the fixture an assistant, and returns its mock.
func withChat(t *testing.T, seeds []sbx.MockSeed) (*fixture, *sbx.Mock) {
	t.Helper()
	var mock *sbx.Mock
	f := newFixtureWith(t, seeds, func(m *sbx.Mock) sbx.Backend { mock = m; return m })
	mock.Agent = assistant.DemoAgent
	chat, err := assistant.New(assistant.Options{Store: f.st, Backend: mock, Tools: NewToolbox(f.srvHandler)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { chat.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	f.srvHandler.Chat = chat
	return f, mock
}

// reload has the monitor read the projects again.
func (f *fixture) reload(t *testing.T) {
	t.Helper()
	m := f.srvHandler.Monitor
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.reload(); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) chatUntil(t *testing.T, ok func(assistant.Event) bool) assistant.Event {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var ev assistant.Event
		f.do(t, "GET", "/v1/assistant", "", &ev)
		if ok(ev) {
			return ev
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out; last: %+v", ev)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestAssistantOverTheAPI(t *testing.T) {
	t.Parallel()
	f, _ := withChat(t, nil)
	if st := f.do(t, "POST", "/v1/assistant/messages", `{"text":" "}`, nil); st != http.StatusBadRequest {
		t.Fatalf("empty message: %d", st)
	}
	if st := f.do(t, "POST", "/v1/assistant/settings", `{"limit":99}`, nil); st != http.StatusBadRequest {
		t.Fatalf("limit out of range: %d", st)
	}

	req, _ := http.NewRequest("GET", f.srv.URL+"/v1/assistant/events", nil)
	req.Header.Set("Authorization", "Bearer "+f.token)
	resp, err := f.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if st := f.do(t, "POST", "/v1/assistant/messages", `{"text":"start a sandbox"}`, nil); st != http.StatusAccepted {
		t.Fatalf("send: %d", st)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(nil, 1<<20)
	var types []string
	card := ""
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok {
			continue
		}
		var ev assistant.Event
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			t.Fatal(err)
		}
		types = append(types, ev.Type)
		for _, it := range ev.Items {
			if it.Sandbox != "" {
				card = it.Sandbox
			}
		}
		if ev.State.Status == assistant.StatusIdle && card != "" {
			break
		}
	}
	if types[0] != "snapshot" || !slices.Contains(types, "change") {
		t.Fatalf("events = %v", types)
	}
	// The card is a real sandbox on the project, with the task.
	got := f.waitFor(t, func(m map[string]SandboxView) bool { return m[card].Running })[card]
	if got.ProjectID != f.p.ID || !got.Clone {
		t.Fatalf("sandbox = %+v", got)
	}
	if _, ok := f.waitFor(t, func(map[string]SandboxView) bool { return true })[assistant.SandboxName]; ok {
		t.Fatal("the assistant's own sandbox is listed with the projects'")
	}
}

func TestAssistantNeedsATokenAndMayBeOff(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	if st := f.do(t, "GET", "/v1/assistant", "", nil); st != http.StatusNotFound {
		t.Fatalf("no assistant: %d", st)
	}
	f.token = "nope"
	for _, p := range []string{"GET /v1/assistant", "GET /v1/assistant/events", "GET /v1/assistant/terminal", "GET /v1/assistant/images/1", "POST /v1/assistant/messages", "POST /v1/assistant/answer", "POST /v1/assistant/new", "POST /v1/assistant/cancel", "POST /v1/assistant/settings"} {
		m, path, _ := strings.Cut(p, " ")
		if st := f.do(t, m, path, "{}", nil); st != http.StatusUnauthorized {
			t.Fatalf("%s without a token: %d", p, st)
		}
	}
}

// toolHost is a chat for calling tools without one.
type toolHost struct {
	yes     bool
	asked   []string
	started map[string]int64
	cards   []string
	shown   []assistant.Picture
	limit   int
	// asking runs while a question is open.
	asking func()
}

func (h *toolHost) Confirm(_ context.Context, q, _ string) bool {
	h.asked = append(h.asked, q)
	if h.asking != nil {
		h.asking()
	}
	return h.yes
}
func (h *toolHost) Card(s string) { h.cards = append(h.cards, s) }
func (h *toolHost) Show(_ context.Context, p []assistant.Picture) error {
	h.shown = append(h.shown, p...)
	return nil
}
func (h *toolHost) Started() map[string]int64     { return h.started }
func (h *toolHost) RemoveStarted(s string)        { delete(h.started, s) }
func (h *toolHost) AddStarted(s string, at int64) { h.started[s] = at }
func (h *toolHost) Limit() int                    { return h.limit }

func TestTools(t *testing.T) {
	t.Parallel()
	f, mock := withChat(t, []sbx.MockSeed{
		{Name: "claude-a", Agent: "claude", Workspace: "/src/repo", Branch: "feat/a", Running: true, AgentUp: true, Clone: true,
			Commits: []string{"abc1234\t1\tfeat: a"}, Events: []map[string]any{{"ts": 1, "ev": "Stop", "msg": "All done"}}},
	})
	f.waitFor(t, func(m map[string]SandboxView) bool { return m["claude-a"].HasReply })
	if err := f.st.SetRemote(f.p.ID, "me/repo"); err != nil {
		t.Fatal(err)
	}
	f.reload(t)
	tb, h := NewToolbox(f.srvHandler), &toolHost{limit: 1, started: map[string]int64{}}
	call := func(name, args string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return tb.Call(ctx, name, json.RawMessage(args), h)
	}
	ok := func(name, args, want string) string {
		t.Helper()
		out, err := call(name, args)
		if err != nil || !strings.Contains(out, want) {
			t.Fatalf("%s: %q, %v; want %q in it", name, out, err, want)
		}
		return out
	}
	refused := func(name, args, want string) {
		t.Helper()
		if out, err := call(name, args); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %q, %v; want an error with %q", name, out, err, want)
		}
	}

	ok("list_projects", `{}`, `"name":"repo"`)
	ok("list_sandboxes", `{"project":"Repo"}`, "claude-a")
	refused("list_sandboxes", `{"project":"other"}`, "The projects are repo")
	ok("get_sandbox", `{"sandbox":"claude-a"}`, "feat: a")
	ok("get_reply", `{"sandbox":"claude-a"}`, "All done")
	ok("get_diff", `{"sandbox":"claude-a"}`, "files")
	refused("get_sandbox", `{"sandbox":"gone"}`, "no sandbox called gone")
	refused("nonsense", `{}`, "no tool called")
	ok("wait_for_sandboxes", `{"sandboxes":["claude-a"]}`, "claude-a")

	// A draft PR is for the user to agree to.
	refused("open_draft_pr", `{"sandbox":"claude-a"}`, "Declined")
	if len(h.asked) != 1 || !strings.Contains(h.asked[0], "feat/a") {
		t.Fatalf("asked = %q", h.asked)
	}
	h.yes = true
	ok("open_draft_pr", `{"sandbox":"claude-a"}`, "claude-a")

	// Ports only of its own sandboxes, on this machine only.
	refused("open_port", `{"sandbox":"claude-a","port":3000}`, "sandboxes you started")
	var v SandboxView
	if err := json.Unmarshal([]byte(ok("start_sandbox", `{"project":"repo","task":"Say hi","branch":"feat/hi"}`, "feat/hi")), &v); err != nil {
		t.Fatal(err)
	}
	f.waitFor(t, func(m map[string]SandboxView) bool { return m[v.Name].Running && !m[v.Name].Busy })
	refused("start_sandbox", `{"project":"repo","task":"Say hi"}`, "most the user allows")
	refused("start_sandbox", `{"project":"repo"}`, "a task")
	args := fmt.Sprintf(`{"sandbox":%q,"port":3000}`, v.Name)
	out := ok("open_port", args, "http://host.docker.internal:")
	ports := f.waitFor(t, func(m map[string]SandboxView) bool { return len(m[v.Name].Ports) == 1 })[v.Name].Ports
	if p := ports[0]; p.HostIP != "127.0.0.1" || p.SandboxPort != 3000 || !strings.Contains(out, fmt.Sprint(p.HostPort)) ||
		!slices.Equal(mock.Allowed(assistant.SandboxName), []int{p.HostPort}) {
		t.Fatalf("ports = %+v, allowed = %v", ports, mock.Allowed(assistant.SandboxName))
	}
	if again := ok("open_port", args, "http"); again != out {
		t.Fatalf("opened twice: %s then %s", out, again)
	}
	ok("close_port", args, "ok")
	f.waitFor(t, func(m map[string]SandboxView) bool { return len(m[v.Name].Ports) == 0 })
	refused("close_port", args, "no port 3000")
	ok("open_port", args, "http")

	// Removing is for its own sandboxes, once the user agrees.
	both, mine := fmt.Sprintf(`{"sandboxes":["claude-a",%q]}`, v.Name), fmt.Sprintf(`{"sandboxes":[%q]}`, v.Name)
	asked := len(h.asked)
	refused("remove_sandboxes", both, "claude-a isn't one")
	h.started[v.Name]--
	refused("remove_sandboxes", mine, "sandboxes you started") // the name was used again
	h.started[v.Name]++
	if len(h.asked) != asked {
		t.Fatal("asked about sandboxes it can't remove")
	}
	h.yes = false
	refused("remove_sandboxes", mine, "Declined")
	ok("list_sandboxes", `{}`, v.Name)
	h.yes = true
	ok("send_message", fmt.Sprintf(`{"sandbox":%q,"text":"Hello"}`, v.Name), v.Name)
	f.waitFor(t, func(m map[string]SandboxView) bool { return !m[v.Name].Busy && len(m[v.Name].Ports) == 1 })
	ok("remove_sandboxes", mine, v.Name)
	left := f.waitFor(t, func(m map[string]SandboxView) bool { _, there := m[v.Name]; return !there })
	if _, there := left["claude-a"]; !there || len(h.started) != 0 || len(mock.Allowed(assistant.SandboxName)) != 0 {
		t.Fatalf("left %v, started %v, allowed %v", left, h.started, mock.Allowed(assistant.SandboxName))
	}
}

func TestToolsStartInTheWorkingDirectory(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := filepath.Join(t.TempDir(), "site")
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=T", "-c", "user.email=t@example.com"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
		return string(out)
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	git("init", "-q", "-b", "wip")
	git("commit", "-q", "--allow-empty", "-m", "first")
	git("branch", "other")
	draft := filepath.Join(dir, "draft.txt")
	if err := os.WriteFile(draft, []byte("not committed"), 0o644); err != nil {
		t.Fatal(err)
	}
	f, _ := withChat(t, nil)
	f.srvHandler.Monitor.svc.Demo = false // so the real checkout is read
	p, err := f.st.AddProject(store.Project{Name: "site", Path: dir, Remote: "me/site"})
	if err != nil {
		t.Fatal(err)
	}
	f.reload(t)
	tb, h := NewToolbox(f.srvHandler), &toolHost{limit: 3, started: map[string]int64{}}
	call := func(name, args string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return tb.Call(ctx, name, json.RawMessage(args), h)
	}
	start := func(args string) (SandboxView, error) {
		t.Helper()
		var v SandboxView
		out, err := call("start_sandbox", `{"project":"site","task":"Tidy up"`+args+`}`)
		if err == nil {
			err = json.Unmarshal([]byte(out), &v)
			f.waitFor(t, func(m map[string]SandboxView) bool { return m[v.Name].Running && !m[v.Name].Busy })
		}
		return v, err
	}
	refused := func(args, want string, asked int) {
		t.Helper()
		if _, err := start(args); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("start %s: %v; want an error with %q", args, err, want)
		}
		if len(h.asked) != asked || len(h.started) != 0 {
			t.Fatalf("start %s: asked %q, started %v", args, h.asked, h.started)
		}
	}

	// Another branch would mean switching, so it is refused before asking.
	refused(`,"in_working_directory":true,"branch":"other"`, "on branch wip", 0)
	refused(`,"in_working_directory":true,"branch":"feat/new"`, "doesn't switch branches", 0)
	refused(`,"in_working_directory":true`, "Declined", 1)
	if q := h.asked[0]; !strings.Contains(q, dir) || !strings.Contains(q, "on branch wip") || !strings.Contains(q, "real files") {
		t.Fatalf("asked %q", q)
	}
	h.yes = true
	h.asking = func() { git("checkout", "-q", "other") }
	refused(`,"in_working_directory":true`, "Another branch was checked out", 2)
	h.asking = nil
	git("checkout", "-q", "--detach")
	refused(`,"in_working_directory":true,"branch":"wip"`, "no branch checked out", 2)
	git("checkout", "-q", "wip")

	direct, err := start(`,"in_working_directory":true,"branch":"wip"`)
	if err != nil || direct.Clone || direct.ProjectID != p.ID || len(h.asked) != 3 {
		t.Fatalf("direct = %+v, %v; asked %q", direct, err, h.asked)
	}
	if _, err := start(`,"in_working_directory":true`); err != nil {
		t.Fatalf("with no branch: %v", err)
	}
	// A private clone is the default, and starts unasked.
	asked := len(h.asked)
	clone, err := start(`,"branch":"feat/x"`)
	if err != nil || !clone.Clone || clone.Branch != "feat/x" || len(h.asked) != asked {
		t.Fatalf("clone = %+v, %v; asked %q", clone, err, h.asked)
	}
	// Ones in the working directory count toward the limit.
	if _, err := start(`,"in_working_directory":true`); err == nil || !strings.Contains(err.Error(), "most the user allows") || len(h.asked) != asked {
		t.Fatalf("over the limit: %v; asked %q", err, h.asked)
	}
	// There is no PR to ask about.
	if _, err := call("open_draft_pr", fmt.Sprintf(`{"sandbox":%q}`, direct.Name)); err == nil || !strings.Contains(err.Error(), "private clone") || len(h.asked) != asked {
		t.Fatalf("PR: %v; asked %q", err, h.asked)
	}

	remove := func(want string, names ...string) {
		t.Helper()
		b, _ := json.Marshal(map[string][]string{"sandboxes": names})
		if _, err := call("remove_sandboxes", string(b)); err != nil {
			t.Fatal(err)
		}
		if q := h.asked[len(h.asked)-1]; !strings.HasSuffix(q, want) {
			t.Fatalf("asked %q, want %q", q, want)
		}
	}
	var second string
	for n := range h.started {
		if n != direct.Name && n != clone.Name {
			second = n
		}
	}
	remove("? Your project folder and the changes in it stay.", direct.Name)
	remove("? Commits in private clones that weren't pushed are lost. Your project folders and the changes in them stay.", second, clone.Name)
	// The user's checkout is as they left it.
	if b, err := os.ReadFile(draft); err != nil || string(b) != "not committed" {
		t.Fatalf("draft: %q, %v", b, err)
	}
	if got := git("status", "--porcelain", "-b"); got != "## wip\n?? draft.txt\n" {
		t.Fatalf("status = %q", got)
	}
}

func TestToolsPickMCPServers(t *testing.T) {
	t.Parallel()
	f, mock := withChat(t, nil)
	mock.SetMCPServers([]sbx.MCPServer{{Name: "notion", Status: "ready"}, {Name: "mobile-device-manager", Status: "ready"},
		{Name: "linear", Status: "needs-auth", NextStep: "sbx mcp auth linear"}, {Name: "odd", Status: "error"}})
	remembered := []string{"notion"}
	if err := f.st.SetMCPs(f.p.ID, remembered); err != nil {
		t.Fatal(err)
	}
	f.reload(t)
	tb, h := NewToolbox(f.srvHandler), &toolHost{limit: 5, started: map[string]int64{}}
	call := func(name, args string) (string, error) {
		return tb.Call(context.Background(), name, json.RawMessage(args), h)
	}
	var list []MCPServerView
	if out, err := call("list_mcp_servers", `{}`); err != nil || json.Unmarshal([]byte(out), &list) != nil || len(list) != 4 ||
		!list[1].Ready || list[2].Ready || list[2].NextStep != "sbx mcp auth linear" {
		t.Fatalf("list: %s, %v", out, err)
	}
	for args, want := range map[string]string{
		`["notion","nope"]`:   `no MCP server called "nope" on the user's Mac. The ones ready to use are notion, mobile-device-manager.`,
		`["notion","linear"]`: "linear can't be used yet (needs auth). The user has to run this on their Mac first: sbx mcp auth linear.",
		`["odd"]`:             "odd can't be used yet (error). The user has to fix that",
		`["none"]`:            "no MCP server called",
	} {
		_, err := call("start_sandbox", `{"project":"repo","task":"Try it","mcp_servers":`+args+`}`)
		if err == nil || !strings.Contains(err.Error(), want) || len(h.started) != 0 {
			t.Fatalf("%s: %v, started %v", args, err, h.started)
		}
	}
	for args, want := range map[string][]string{
		``: nil,
		`,"mcp_servers":["mobile-device-manager","mobile-device-manager"]`: {"mobile-device-manager"},
	} {
		out, err := call("start_sandbox", `{"project":"repo","task":"Try it"`+args+`}`)
		var v SandboxView
		if err != nil || json.Unmarshal([]byte(out), &v) != nil || !slices.Equal(v.MCPs, want) {
			t.Fatalf("start %s: %s, %v", args, out, err)
		}
		f.waitFor(t, func(m map[string]SandboxView) bool { return m[v.Name].Running && !m[v.Name].Busy })
		if got := mock.MCPs(v.Name); !slices.Equal(got, want) {
			t.Fatalf("start %s: created with %v, want %v", args, got, want)
		}
		ps, err := f.st.Projects()
		if err != nil || !slices.Equal(ps[0].MCPs, remembered) {
			t.Fatalf("start %s: remembered %v, %v", args, ps[0].MCPs, err)
		}
	}
	// The user's own pick in the form is still remembered.
	if st := f.do(t, "POST", "/v1/sandboxes", `{"projectId":1,"agent":"claude","source":"branch","value":"x","clone":true,"mcps":["mobile-device-manager"]}`, nil); st != http.StatusAccepted {
		t.Fatalf("create: %d", st)
	}
	if ps, _ := f.st.Projects(); !slices.Equal(ps[0].MCPs, []string{"mobile-device-manager"}) {
		t.Fatalf("remembered %v", ps[0].MCPs)
	}
}

func TestAssistantShowsPictures(t *testing.T) {
	t.Parallel()
	f, mock := withChat(t, nil)
	pic := func(w, h int) []byte {
		var b bytes.Buffer
		if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, w, h))); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	a, b := pic(30, 20), pic(8, 9)
	mock.Images = map[string][]byte{"/tmp/shots/a.png": a, "/tmp/shots/b.png": b}
	say := func(n int) []assistant.Item {
		t.Helper()
		f.do(t, "POST", "/v1/assistant/messages", `{"text":"take a screenshot"}`, nil)
		return f.chatUntil(t, func(ev assistant.Event) bool { return ev.State.Status == assistant.StatusIdle && len(ev.Items) >= n }).Items
	}
	get := func(id int64) (*http.Response, []byte) {
		t.Helper()
		req, _ := http.NewRequest("GET", fmt.Sprintf("%s/v1/assistant/images/%d", f.srv.URL, id), nil)
		req.Header.Set("Authorization", "Bearer "+f.token)
		resp, err := f.srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp, body
	}

	// The pictures stand where they were shown, with no step for the tool.
	items := say(4)
	if len(items) != 4 || items[1].Kind != assistant.KindImage || items[2].Kind != assistant.KindImage || items[3].Kind != assistant.KindText {
		t.Fatalf("items = %+v", items)
	}
	one, two := items[1], items[2]
	if one.Text != "A: blue accent" || one.Image.Width != 30 || one.Image.Height != 20 || two.Image.Width != 8 {
		t.Fatalf("pictures = %+v, %+v", one, two)
	}
	// They stay when the sandbox is gone.
	if err := mock.Remove(context.Background(), assistant.SandboxName); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64][]byte{one.Image.ID: a, two.Image.ID: b} {
		resp, body := get(id)
		if h := resp.Header; resp.StatusCode != 200 || !bytes.Equal(body, want) || h.Get("Content-Type") != "image/png" ||
			h.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(h.Get("Cache-Control"), "immutable") {
			t.Fatalf("picture %d: %d, %v", id, resp.StatusCode, h)
		}
	}
	if resp, _ := get(two.Image.ID + 1); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("no such picture: %d", resp.StatusCode)
	}

	// A new chat drops them. Then one that isn't an image keeps out the rest.
	f.do(t, "POST", "/v1/assistant/new", "", nil)
	f.chatUntil(t, func(ev assistant.Event) bool { return len(ev.Items) == 0 })
	if resp, _ := get(one.Image.ID); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("a cleared chat's picture: %d", resp.StatusCode)
	}
	mock.Images["/tmp/shots/b.png"] = []byte("<svg onload=alert(1)>")
	if items := say(2); len(items) != 2 || !strings.Contains(items[1].Text, "couldn't take") {
		t.Fatalf("items = %+v", items)
	}
	tb := NewToolbox(f.srvHandler)
	for args, want := range map[string]string{
		`{"images":[{"path":"/tmp/shots/d.png","caption":"d"}]}`: "no file /tmp/shots/d.png",
		`{"images":[{"path":"shots/c.png","caption":"c"}]}`:      "no file " + assistant.Workspace + "/shots/c.png",
		`{"images":[]}`: "from 1 to",
	} {
		if _, err := tb.Call(context.Background(), assistant.ShowImages, json.RawMessage(args), &toolHost{}); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %v", args, err)
		}
	}
}

func TestToolsCopyFilesFromASandbox(t *testing.T) {
	t.Parallel()
	seed := func(name string, running bool) sbx.MockSeed {
		return sbx.MockSeed{Name: name, Agent: "claude", Workspace: "/src/repo", Running: running, AgentUp: running, Clone: true,
			Images: map[string][]byte{"/tmp/a/home.png": []byte("one"), "docs/home.png": []byte("two"), "~/it's.png": []byte("three")}}
	}
	f, mock := withChat(t, []sbx.MockSeed{seed("claude-a", true), seed("claude-off", false)})
	f.waitFor(t, func(m map[string]SandboxView) bool { return m["claude-a"].Running })
	if err := mock.Create(context.Background(), sbx.CreateOptions{Name: assistant.SandboxName, Agent: "claude"}); err != nil {
		t.Fatal(err)
	}
	tb, h := NewToolbox(f.srvHandler), &toolHost{}
	call := func(name, args string) (string, error) {
		return tb.Call(context.Background(), name, json.RawMessage(args), h)
	}
	for args, want := range map[string]string{
		`{"sandbox":"claude-off","paths":["docs/home.png"]}`:             "claude-off is stopped",
		`{"sandbox":"nope","paths":["docs/home.png"]}`:                   "no sandbox called nope",
		`{"sandbox":"` + assistant.SandboxName + `","paths":["/tmp/x"]}`: "no sandbox called",
		`{"sandbox":"claude-a","paths":["/tmp/a/home.png","/tmp/gone"]}`: "no file /tmp/gone in claude-a. Nothing was copied",
		`{"sandbox":"claude-a","paths":["/tmp/a/home.png","/tmp/a\nb"]}`: "isn't a path",
		`{"sandbox":"claude-a","paths":[]}`:                              "from 1 to",
	} {
		if _, err := call("copy_files", args); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %v", args, err)
		}
	}
	if got := mock.Copied(assistant.SandboxName); len(got) != 0 {
		t.Fatalf("copied %v", got)
	}

	// Files with one name stay apart, and none lands outside its folder.
	out, err := call("copy_files", `{"sandbox":"claude-a","paths":["/tmp/a/home.png","docs/home.png","~/it's.png"]}`)
	if err != nil {
		t.Fatal(err)
	}
	from := assistant.Workspace + "/from/claude-a"
	want := []string{from + "/tmp/a/home.png", from + "/docs/home.png", from + "/home/it's.png"}
	if got := mock.Copied(assistant.SandboxName); !slices.Equal(got, want) || !strings.Contains(out, want[1]) || !slices.Contains(h.cards, "claude-a") {
		t.Fatalf("copied %v, said %s", got, out)
	}
	// What was copied can be shown.
	if _, err := call(assistant.ShowImages, `{"images":[{"path":"from/claude-a/docs/home.png","caption":"Home"}]}`); err != nil {
		t.Fatal(err)
	}
	if len(h.shown) != 1 || string(h.shown[0].Data) != "two" {
		t.Fatalf("shown = %+v", h.shown)
	}
}

func TestAssistantTakesFiles(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	f, mock := withChat(t, []sbx.MockSeed{{Name: "claude-a", Agent: "claude", Workspace: "/src/repo", Running: true, AgentUp: true, Clone: true}})
	f.waitFor(t, func(m map[string]SandboxView) bool { return m["claude-a"].Running })
	left := func() int {
		dirs, _ := filepath.Glob(filepath.Join(os.TempDir(), "sbx-projects-*"))
		return len(dirs)
	}
	var pic bytes.Buffer
	if err := png.Encode(&pic, image.NewGray(image.Rect(0, 0, 30, 20))); err != nil {
		t.Fatal(err)
	}
	send := func(text string, files map[string][]byte) int {
		t.Helper()
		var b bytes.Buffer
		w := multipart.NewWriter(&b)
		_ = w.WriteField("text", text)
		_ = w.WriteField("sandbox", "claude-a")
		for _, n := range slices.Sorted(maps.Keys(files)) {
			p, _ := w.CreateFormFile("file", n)
			_, _ = p.Write(files[n])
		}
		w.Close()
		req, _ := http.NewRequest("POST", f.srv.URL+"/v1/assistant/messages", &b)
		req.Header.Set("Authorization", "Bearer "+f.token)
		req.Header.Set("Content-Type", w.FormDataContentType())
		resp, err := f.srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if st := send(" ", nil); st != http.StatusBadRequest {
		t.Fatalf("nothing to send: %d", st)
	}
	// With no text, and before there is a sandbox to put them in.
	if st := send("", map[string][]byte{"it's a plan.pdf": []byte("pdf"), "mock up.png": pic.Bytes(), "z.png": []byte("not one")}); st != http.StatusAccepted {
		t.Fatalf("send: %d", st)
	}
	ev := f.chatUntil(t, func(ev assistant.Event) bool { return ev.State.Status == assistant.StatusIdle && len(ev.Items) > 1 })
	got := ev.Items[0]
	if got.Kind != assistant.KindUser || got.Text != "" || len(got.Files) != 3 || got.Files[0].Name != "it_s_a_plan.pdf" || got.Files[0].Image != nil ||
		got.Files[1].Image == nil || got.Files[1].Image.Width != 30 || got.Files[2].Image != nil {
		t.Fatalf("message = %+v", got)
	}
	if !strings.Contains(ev.Items[1].Text, "what you attached") {
		t.Fatalf("the agent wasn't told of the files: %+v", ev.Items[1])
	}
	in := mock.Copied(assistant.SandboxName)
	if len(in) != 3 || !strings.HasPrefix(in[1], assistant.Workspace+"/attached/") || path.Base(in[1]) != "mock_up.png" {
		t.Fatalf("copied %v", in)
	}
	if st := f.do(t, "GET", fmt.Sprintf("/v1/assistant/images/%d", got.Files[1].Image.ID), "", nil); st != 200 {
		t.Fatalf("thumbnail: %d", st)
	}
	if n := left(); n != 0 {
		t.Fatalf("%d folders left on the host", n)
	}

	// What was attached can go on to an agent, old or new.
	tb, h := NewToolbox(f.srvHandler), &toolHost{limit: 5, started: map[string]int64{}}
	call := func(name string, args map[string]any) (string, error) {
		b, _ := json.Marshal(args)
		return tb.Call(context.Background(), name, b, h)
	}
	if _, err := call("send_message", map[string]any{"sandbox": "claude-a", "text": "Build this", "files": []string{in[1], "/tmp/gone"}}); err == nil || !strings.Contains(err.Error(), "no file /tmp/gone in your sandbox. Nothing was sent") {
		t.Fatalf("a missing file: %v", err)
	}
	if _, err := call("send_message", map[string]any{"sandbox": "nope", "text": "Build this", "files": in[1:2]}); err == nil {
		t.Fatal("sent to no sandbox")
	}
	if len(mock.Copied("claude-a")) != 0 || left() != 0 {
		t.Fatalf("copied %v, %d folders left", mock.Copied("claude-a"), left())
	}
	if _, err := call("send_message", map[string]any{"sandbox": "claude-a", "text": "Build this", "files": in[:2]}); err != nil {
		t.Fatal(err)
	}
	out, err := call("start_sandbox", map[string]any{"project": "repo", "branch": "feat/x", "task": "Build this", "files": in[1:2]})
	if err != nil {
		t.Fatal(err)
	}
	var v SandboxView
	if err := json.Unmarshal([]byte(out), &v); err != nil || v.Title != "Build this" {
		t.Fatalf("started %s: %v", out, err)
	}
	f.waitFor(t, func(m map[string]SandboxView) bool {
		return !m["claude-a"].Busy && m[v.Name].Running && !m[v.Name].Busy
	})
	for name, n := range map[string]int{"claude-a": 2, v.Name: 1} {
		c := mock.Copied(name)
		if len(c) != n || !strings.HasPrefix(c[0], core.AttachDir+"/") || path.Base(c[n-1]) != "mock_up.png" {
			t.Fatalf("%s got %v", name, c)
		}
	}
	for i := 0; left() != 0; i++ {
		if i > 100 {
			t.Fatalf("%d folders left on the host", left())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// echoProgram stands in for the chat's drawing.
type echoProgram struct {
	tty  *os.File
	quit chan struct{}
}

func (p *echoProgram) Run() error {
	fmt.Fprint(p.tty, "the chat")
	b := make([]byte, 1)
	_, _ = p.tty.Read(b)
	return nil
}
func (p *echoProgram) Resize(int, int) {}
func (p *echoProgram) Quit()           {}

func TestAssistantTerminal(t *testing.T) {
	t.Parallel()
	f, mock := withChat(t, nil)
	f.srvHandler.ChatProgram = func(tty *os.File, cols, rows int) Program {
		if cols != 45 || rows != 16 {
			t.Errorf("size = %dx%d", cols, rows)
		}
		return &echoProgram{tty: tty}
	}
	dial := func(query string) *websocket.Conn {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		t.Cleanup(cancel)
		c, _, err := websocket.Dial(ctx, "wss"+strings.TrimPrefix(f.srv.URL, "https")+"/v1/assistant/terminal?cols=45&rows=16"+query,
			&websocket.DialOptions{HTTPClient: f.srv.Client(), Subprotocols: []string{TerminalProtocol, bearerProtocol + f.token}})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	reason := func(c *websocket.Conn) string {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for {
			if _, _, err := c.Read(ctx); err != nil {
				return err.Error()
			}
		}
	}
	c := dial("")
	readUntil(t, c, "the chat")
	if err := c.Write(context.Background(), websocket.MessageBinary, []byte("\r")); err != nil {
		t.Fatal(err)
	}
	if got := reason(c); !strings.Contains(got, "Closed the assistant") {
		t.Fatalf("closed with %s", got)
	}
	// Leaving while it runs ends it too.
	c = dial("")
	readUntil(t, c, "the chat")
	c.CloseNow()

	if got := reason(dial("&shell=1")); !strings.Contains(got, "no sandbox yet") {
		t.Fatalf("shell with no sandbox: %s", got)
	}
	if err := mock.Create(context.Background(), sbx.CreateOptions{Name: assistant.SandboxName, Agent: "claude"}); err != nil {
		t.Fatal(err)
	}
	readUntil(t, dial("&shell=1"), "sbx exec -it "+assistant.SandboxName)
}

// A device that lost the answer to a message sends it again, maybe by
// another way and while the first is still coming.
func TestAssistantTakesARepeatedMessageOnce(t *testing.T) {
	f, _ := withChat(t, nil)
	said := func(text string) func(assistant.Event) bool {
		return func(ev assistant.Event) bool {
			return slices.ContainsFunc(ev.Items, func(it assistant.Item) bool { return it.Kind == assistant.KindUser && it.Text == text })
		}
	}
	count := func(ev assistant.Event, text string) (n int) {
		for _, it := range ev.Items {
			if it.Kind == assistant.KindUser && it.Text == text {
				n++
			}
		}
		return n
	}
	send := func(body string, want int) {
		t.Helper()
		if st := f.do(t, "POST", "/v1/assistant/messages", body, nil); st != want {
			t.Fatalf("%s: %d", body, st)
		}
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { send(`{"text":"once","id":"a"}`, http.StatusAccepted) })
	}
	wg.Wait()
	// One that was refused wasn't taken, so its ID can be used again.
	send(`{"text":" ","id":"b"}`, http.StatusBadRequest)
	send(`{"text":"after refusal","id":"b"}`, http.StatusAccepted)
	// The same words are no repeat with another ID, or none.
	send(`{"text":"twice","id":"c"}`, http.StatusAccepted)
	send(`{"text":"twice","id":"d"}`, http.StatusAccepted)
	send(`{"text":"plain"}`, http.StatusAccepted)
	send(`{"text":"plain"}`, http.StatusAccepted)
	send(`{"text":"last"}`, http.StatusAccepted)
	ev := f.chatUntil(t, said("last"))
	for text, want := range map[string]int{"once": 1, "after refusal": 1, "twice": 2, "plain": 2} {
		if n := count(ev, text); n != want {
			t.Errorf("%q is in the chat %d times, not %d", text, n, want)
		}
	}
	// In a new chat it's sent again, as it isn't there.
	send(`{"text":"moved","id":"e"}`, http.StatusAccepted)
	f.chatUntil(t, said("moved"))
	f.do(t, "POST", "/v1/assistant/new", "", nil)
	f.chatUntil(t, func(ev assistant.Event) bool { return ev.State.Chat > 1 && !said("moved")(ev) })
	send(`{"text":"moved","id":"e"}`, http.StatusAccepted)
	f.chatUntil(t, said("moved"))
	send(`{"text":"x","id":"`+strings.Repeat("a", 101)+`"}`, http.StatusBadRequest)
}
