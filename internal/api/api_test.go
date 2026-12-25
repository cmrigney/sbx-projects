package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cmrigney/sbx-projects/internal/core"
	"github.com/cmrigney/sbx-projects/internal/sbx"
	"github.com/cmrigney/sbx-projects/internal/store"
)

func init() {
	listEvery = 50 * time.Millisecond
	recheckEvery = 50 * time.Millisecond
}

type fixture struct {
	srvHandler *Server
	srv        *httptest.Server
	devs       *Devices
	token      string
	p          store.Project
	st         *store.Store
}

func newFixture(t *testing.T, seeds []sbx.MockSeed) *fixture {
	t.Helper()
	return newFixtureWith(t, seeds, func(m *sbx.Mock) sbx.Backend { return m })
}

// newFixtureWith serves the seeds through a backend that wraps the mock.
func newFixtureWith(t *testing.T, seeds []sbx.MockSeed, wrap func(*sbx.Mock) sbx.Backend) *fixture {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	p, _ := st.AddProject(store.Project{Name: "repo", Path: "/src/repo"})
	for _, s := range seeds {
		_ = st.UpsertSandbox(store.Sandbox{Name: s.Name, ProjectID: p.ID, Title: "Title of " + s.Name, Agent: s.Agent, Clone: s.Clone, Source: "branch"})
	}
	mon, err := NewMonitor(&core.Service{Backend: wrap(sbx.NewMock(seeds)), Store: st, Demo: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go mon.Run(ctx)

	devs, _ := LoadDevices(filepath.Join(t.TempDir(), "devices.json"))
	handler := &Server{Monitor: mon, Devices: devs, ID: "abc", Name: "mac"}
	srv := httptest.NewTLSServer(handler.Handler())
	t.Cleanup(srv.Close)
	f := &fixture{srv: srv, srvHandler: handler, devs: devs, p: p, st: st}
	code := devs.OpenPairing(time.Minute, nil)
	var res struct{ Token string }
	if st := f.do(t, "POST", "/v1/pair", `{"code":"`+code[:4]+"-"+code[4:]+`","device":"Phone"}`, &res); st != 200 || res.Token == "" {
		t.Fatalf("pairing: %d %+v", st, res)
	}
	f.token = res.Token
	return f
}

func (f *fixture) do(t *testing.T, method, path, body string, out any) int {
	t.Helper()
	req, _ := http.NewRequest(method, f.srv.URL+path, strings.NewReader(body))
	if f.token != "" {
		req.Header.Set("Authorization", "Bearer "+f.token)
	}
	resp, err := f.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		_ = json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

// waitFor polls the sandbox list until ok accepts it.
func (f *fixture) waitFor(t *testing.T, ok func(map[string]SandboxView) bool) map[string]SandboxView {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var list []SandboxView
		f.do(t, "GET", "/v1/sandboxes", "", &list)
		byName := map[string]SandboxView{}
		for _, v := range list {
			byName[v.Name] = v
		}
		if ok(byName) {
			return byName
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out; last list: %+v", byName)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestPairing(t *testing.T) {
	f := newFixture(t, nil)
	if st := f.do(t, "POST", "/v1/pair", `{"code":"whatever"}`, nil); st != http.StatusForbidden {
		t.Fatalf("a used code should close pairing: %d", st)
	}
	f.devs.OpenPairing(time.Minute, nil)
	for i := 0; i < maxPairTries; i++ {
		if st := f.do(t, "POST", "/v1/pair", `{"code":"WRONG"}`, nil); st != http.StatusUnauthorized {
			t.Fatalf("try %d: %d", i, st)
		}
	}
	if f.devs.Pairing() {
		t.Fatal("too many wrong codes should close pairing")
	}

	token := f.token
	f.token = "nope"
	if st := f.do(t, "GET", "/v1/projects", "", nil); st != http.StatusUnauthorized {
		t.Fatalf("a bad token got %d", st)
	}
	f.token = token
	if st := f.do(t, "GET", "/v1/projects", "", nil); st != 200 {
		t.Fatalf("the paired token got %d", st)
	}
}

func TestRemovedDeviceIsSignedOutWithoutRestart(t *testing.T) {
	f := newFixture(t, nil)
	other, _ := LoadDevices(f.devs.path)
	// File times can be coarse; make sure the change is visible.
	time.Sleep(10 * time.Millisecond)
	if _, err := other.Remove("Phone"); err != nil {
		t.Fatal(err)
	}
	f.devs.mu.Lock()
	f.devs.mtime = time.Time{}
	f.devs.mu.Unlock()
	if st := f.do(t, "GET", "/v1/projects", "", nil); st != http.StatusUnauthorized {
		t.Fatalf("a removed device got %d", st)
	}
}

// stream opens /v1/events. next returns the next event, and false once the
// server ends the stream.
func (f *fixture) stream(t *testing.T) (next func() (Event, bool)) {
	t.Helper()
	req, _ := http.NewRequest("GET", f.srv.URL+"/v1/events", nil)
	req.Header.Set("Authorization", "Bearer "+f.token)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	resp, err := f.srv.Client().Do(req.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(nil, 1<<20)
	return func() (Event, bool) {
		for sc.Scan() {
			if b, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				var ev Event
				if err := json.Unmarshal([]byte(b), &ev); err != nil {
					t.Fatal(err)
				}
				return ev, true
			}
		}
		if ctx.Err() != nil {
			t.Fatal("timed out reading the stream")
		}
		return Event{}, false
	}
}

func TestEventsStartWithASnapshotThenChanges(t *testing.T) {
	f := newFixture(t, []sbx.MockSeed{{Name: "claude-a", Agent: "claude", Workspace: "/src/repo", Running: true, AgentUp: true, Clone: true}})
	stream := f.stream(t)
	next := func() Event {
		ev, ok := stream()
		if !ok {
			t.Fatal("stream ended")
		}
		return ev
	}
	if ev := next(); ev.Type != "snapshot" || len(ev.Sandboxes) != 1 || len(ev.Projects) != 1 {
		t.Fatalf("first event = %+v", ev)
	}
	f.do(t, "POST", "/v1/sandboxes/claude-a/stop", "", nil)
	for {
		ev := next()
		if ev.Type == "action" {
			if !ev.OK || ev.Name != "claude-a" {
				t.Fatalf("action = %+v", ev)
			}
			return
		}
		if ev.Type != "sandbox" || ev.Sandbox.Name != "claude-a" {
			t.Fatalf("unexpected event %+v", ev)
		}
	}
}

func TestStoppingSaysWhatIsKept(t *testing.T) {
	f := newFixture(t, []sbx.MockSeed{{Name: "claude-a", Agent: "claude", Workspace: "/src/repo", Running: true, AgentUp: true, Clone: true},
		{Name: "claude-here", Agent: "claude", Workspace: "/src/repo", Running: true, AgentUp: true}})
	f.waitFor(t, func(m map[string]SandboxView) bool { return m["claude-a"].AgentUp && m["claude-here"].AgentUp })
	next := f.stream(t)
	for name, want := range map[string]string{
		"claude-a":    "Stopped claude-a. Its clone and branch are kept.",
		"claude-here": "Stopped claude-here. The changes in your project folder stay.",
	} {
		if st := f.do(t, "POST", "/v1/sandboxes/"+name+"/stop", "", nil); st != http.StatusAccepted {
			t.Fatalf("stop %s: %d", name, st)
		}
		for {
			ev, ok := next()
			if !ok {
				t.Fatal("stream ended")
			}
			if ev.Type == "action" {
				if !ev.OK || ev.Name != name || ev.Message != want {
					t.Fatalf("action = %+v, want %q", ev, want)
				}
				break
			}
		}
	}
}

func TestCreateRunsThroughToTheAgent(t *testing.T) {
	f := newFixture(t, nil)
	var errBody map[string]string
	if st := f.do(t, "POST", "/v1/sandboxes", `{"projectId":99,"agent":"claude","source":"branch","value":"x"}`, &errBody); st != 404 {
		t.Fatalf("unknown project: %d %v", st, errBody)
	}
	if st := f.do(t, "POST", "/v1/sandboxes", `{"projectId":1,"agent":"claude","source":"pr","value":"nope"}`, nil); st != 400 {
		t.Fatalf("a PR needs a number: %d", st)
	}
	var plain SandboxView
	if st := f.do(t, "POST", "/v1/sandboxes", `{"projectId":1,"agent":"claude","source":"branch","value":" ","task":"Tidy up"}`, &plain); st != http.StatusAccepted || plain.Branch != "" || plain.Title != "Tidy up" {
		t.Fatalf("the branch is optional: %d %+v", st, plain)
	}
	var again SandboxView
	if st := f.do(t, "POST", "/v1/sandboxes", `{"projectId":1,"agent":"claude","source":"branch"}`, &again); st != http.StatusAccepted || again.Name != plain.Name+"-2" {
		t.Fatalf("a taken name should be numbered: %d %q after %q", st, again.Name, plain.Name)
	}
	var v SandboxView
	st := f.do(t, "POST", "/v1/sandboxes", `{"projectId":1,"agent":"claude","source":"pr","value":"#12","model":"opus","effort":"xhigh","mcps":["notion"]}`, &v)
	if st != http.StatusAccepted || v.Name != "claude-pr-12" || !v.Busy || !v.Clone || v.ModelLabel != "Opus" || v.EffortLabel != "Extra high" {
		t.Fatalf("create: %d %+v", st, v)
	}
	got := f.waitFor(t, func(m map[string]SandboxView) bool { return m["claude-pr-12"].Running && !m["claude-pr-12"].Busy })
	if got["claude-pr-12"].Branch != "pr/12" || strings.Join(got["claude-pr-12"].MCPs, ",") != "notion" {
		t.Fatalf("created = %+v", got["claude-pr-12"])
	}
	var opts OptionsView
	f.do(t, "GET", "/v1/options?project=1", "", &opts)
	if opts.Defaults.Models["claude"] != "opus" || opts.Defaults.Efforts["claude"] != "xhigh" || strings.Join(opts.Defaults.MCPs, ",") != "notion" {
		t.Fatalf("the project should remember the picks: %+v", opts.Defaults)
	}
	for _, a := range opts.Agents {
		for _, mo := range a.Models {
			hasUltra := slices.ContainsFunc(mo.Efforts, func(e EffortView) bool { return e.ID == "ultra" })
			if a.ID == "codex" && hasUltra != (mo.ID == "sol" || mo.ID == "astra" || mo.ID == "terra") {
				t.Errorf("codex %q efforts: %+v", mo.ID, mo.Efforts)
			}
			if len(mo.Efforts) == 0 || mo.Efforts[0].ID != "" {
				t.Errorf("%s %q should offer Default first: %+v", a.ID, mo.ID, mo.Efforts)
			}
		}
	}
	// A client from before the choice sends no level: it gets Default
	// and leaves the remembered pick alone.
	var old SandboxView
	if st := f.do(t, "POST", "/v1/sandboxes", `{"projectId":1,"agent":"claude","source":"branch","value":"old-client","model":"opus"}`, &old); st != http.StatusAccepted || old.Effort != "" {
		t.Fatalf("old client create: %d %+v", st, old)
	}
	f.do(t, "GET", "/v1/options?project=1", "", &opts)
	if opts.Defaults.Efforts["claude"] != "xhigh" {
		t.Fatalf("an old client should not reset the remembered level: %+v", opts.Defaults.Efforts)
	}
	if st := f.do(t, "POST", "/v1/sandboxes", `{"projectId":1,"agent":"codex","source":"branch","model":"luna","effort":"ultra"}`, nil); st != 400 {
		t.Fatalf("luna has no ultra: %d", st)
	}
	var sh SandboxView
	if st := f.do(t, "POST", "/v1/sandboxes", `{"projectId":1,"agent":"shell","source":"branch","value":"sh","effort":"high"}`, &sh); st != http.StatusAccepted || sh.Effort != "" {
		t.Fatalf("a level for an agent without one is dropped: %d %+v", st, sh)
	}
}

func TestForgettingAProjectElsewhereDropsItsRecords(t *testing.T) {
	f := newFixture(t, []sbx.MockSeed{{Name: "claude-a", Agent: "claude", Workspace: "/src/repo", Running: true, AgentUp: true, Clone: true}})
	f.waitFor(t, func(m map[string]SandboxView) bool { _, ok := m["claude-a"]; return ok })
	// As the TUI does, in another process.
	if err := f.st.RemoveProject(f.p.ID); err != nil {
		t.Fatal(err)
	}
	f.waitFor(t, func(m map[string]SandboxView) bool { return len(m) == 0 })
	if _, err := f.st.AddProject(store.Project{Name: "repo", Path: "/src/repo"}); err != nil {
		t.Fatal(err)
	}
	got := f.waitFor(t, func(m map[string]SandboxView) bool { _, ok := m["claude-a"]; return ok })
	if got["claude-a"].ProjectID == f.p.ID {
		t.Fatalf("the sandbox should be adopted into the new project: %+v", got["claude-a"])
	}
}

func TestActionsCheckTheSandboxsState(t *testing.T) {
	f := newFixture(t, []sbx.MockSeed{{Name: "claude-off", Agent: "claude", Workspace: "/src/repo", Clone: true}})
	f.waitFor(t, func(m map[string]SandboxView) bool { return m["claude-off"].State == "stopped" })
	for _, path := range []string{"/stop", "/pr", "/checkout"} {
		if st := f.do(t, "POST", "/v1/sandboxes/claude-off"+path, "", nil); st != http.StatusConflict {
			t.Errorf("%s on a stopped sandbox: %d", path, st)
		}
	}
	if st := f.do(t, "GET", "/v1/sandboxes/claude-off/diff", "", nil); st != 200 {
		t.Errorf("a sandbox with no changes has an empty diff: %d", st)
	}
	if st := f.do(t, "POST", "/v1/sandboxes/claude-off/resume", "", nil); st != http.StatusAccepted {
		t.Fatalf("resume: %d", st)
	}
	f.waitFor(t, func(m map[string]SandboxView) bool { return m["claude-off"].Running && !m["claude-off"].Busy })
}

func TestSigningOutEndsAnOpenStream(t *testing.T) {
	f := newFixture(t, nil)
	next := f.stream(t)
	if ev, _ := next(); ev.Type != "snapshot" {
		t.Fatalf("first event = %+v", ev)
	}
	other, _ := LoadDevices(f.devs.path)
	if _, err := other.Remove("Phone"); err != nil {
		t.Fatal(err)
	}
	f.devs.mu.Lock()
	f.devs.mtime = time.Time{}
	f.devs.mu.Unlock()
	for {
		ev, ok := next()
		if !ok {
			break
		}
		if ev.Type == "sandbox" || ev.Type == "snapshot" {
			t.Fatalf("a signed-out device was sent %+v", ev)
		}
	}
	if st := f.do(t, "GET", "/v1/events", "", nil); st != http.StatusUnauthorized {
		t.Fatalf("reconnecting got %d", st)
	}
}

// slowProbes holds every exec until it is cancelled, as an sbx exec still
// on its way to the sandbox would be, and notes a stop that lands while
// one is in flight.
type slowProbes struct {
	*sbx.Mock
	started  chan struct{}
	inFlight atomic.Int32
	raced    atomic.Bool
}

func (b *slowProbes) Exec(ctx context.Context, name, script string) (string, error) {
	b.inFlight.Add(1)
	defer b.inFlight.Add(-1)
	select {
	case b.started <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return "", ctx.Err()
}

func (b *slowProbes) Stop(ctx context.Context, name string) error {
	if b.inFlight.Load() > 0 {
		b.raced.Store(true)
	}
	return b.Mock.Stop(ctx, name)
}

func TestStopWaitsOutAProbeInFlight(t *testing.T) {
	be := &slowProbes{started: make(chan struct{}, 1)}
	f := newFixtureWith(t, []sbx.MockSeed{{Name: "claude-a", Agent: "claude", Workspace: "/src/repo", Running: true, AgentUp: true, Clone: true}},
		func(m *sbx.Mock) sbx.Backend { be.Mock = m; return be })
	select {
	case <-be.started:
	case <-time.After(5 * time.Second):
		t.Fatal("no probe started")
	}
	if st := f.do(t, "POST", "/v1/sandboxes/claude-a/stop", "", nil); st != http.StatusAccepted {
		t.Fatalf("stop: %d", st)
	}
	f.waitFor(t, func(m map[string]SandboxView) bool { return m["claude-a"].State == "stopped" && !m["claude-a"].Busy })
	if be.raced.Load() {
		t.Fatal("the sandbox was stopped while a probe's exec could still reach it")
	}
}

// flakyList fails to list while failing is set.
type flakyList struct {
	*sbx.Mock
	failing atomic.Bool
}

func (b *flakyList) List(ctx context.Context) ([]sbx.Sandbox, error) {
	if b.failing.Load() {
		return nil, errors.New("sandboxd isn't running")
	}
	return b.Mock.List(ctx)
}

func TestListErrorsReachOpenStreams(t *testing.T) {
	be := &flakyList{}
	f := newFixtureWith(t, nil, func(m *sbx.Mock) sbx.Backend { be.Mock = m; return be })
	next := f.stream(t)
	status := func() Event {
		for {
			ev, ok := next()
			if !ok {
				t.Fatal("stream ended")
			}
			if ev.Type == "status" {
				return ev
			}
		}
	}
	if ev, _ := next(); ev.Type != "snapshot" || ev.ListError != "" {
		t.Fatalf("first event = %+v", ev)
	}
	be.failing.Store(true)
	if ev := status(); ev.ListError != "sandboxd isn't running" {
		t.Fatalf("failing: %+v", ev)
	}
	be.failing.Store(false)
	if ev := status(); ev.ListError != "" {
		t.Fatalf("recovered: %+v", ev)
	}
}

func TestPublishAndUnpublishAPort(t *testing.T) {
	f := newFixture(t, []sbx.MockSeed{{Name: "claude-a", Agent: "claude", Workspace: "/src/repo", Running: true}})
	f.waitFor(t, func(m map[string]SandboxView) bool { return m["claude-a"].Running })
	for _, body := range []string{`{"sandboxPort":0}`, `{"sandboxPort":3000,"hostPort":70000}`, `{"sandboxPort":3000,"protocol":"sctp"}`, `{"sandboxPort":3000,"hostIP":"anywhere"}`} {
		if st := f.do(t, "POST", "/v1/sandboxes/claude-a/ports", body, nil); st != http.StatusBadRequest {
			t.Errorf("publish %s = %d, want 400", body, st)
		}
	}
	if st := f.do(t, "POST", "/v1/sandboxes/claude-a/ports", `{"sandboxPort":3000}`, nil); st != http.StatusAccepted {
		t.Fatalf("publish = %d", st)
	}
	got := f.waitFor(t, func(m map[string]SandboxView) bool { return len(m["claude-a"].Ports) == 1 && !m["claude-a"].Busy })
	if p := got["claude-a"].Ports[0]; p.HostPort != 3000 || p.SandboxPort != 3000 {
		t.Fatalf("port = %+v, want the sandbox's port on the host too", p)
	}
	if st := f.do(t, "POST", "/v1/sandboxes/claude-a/ports", `{"sandboxPort":3000}`, nil); st != http.StatusConflict {
		t.Errorf("publishing again = %d, want 409", st)
	}
	if st := f.do(t, "POST", "/v1/sandboxes/claude-a/ports/unpublish", `{"hostPort":8080}`, nil); st != http.StatusNotFound {
		t.Errorf("unpublishing an unknown port = %d, want 404", st)
	}
	if st := f.do(t, "POST", "/v1/sandboxes/claude-a/ports/unpublish", `{"hostPort":3000}`, nil); st != http.StatusAccepted {
		t.Fatalf("unpublish = %d", st)
	}
	f.waitFor(t, func(m map[string]SandboxView) bool { return len(m["claude-a"].Ports) == 0 && !m["claude-a"].Busy })

	if st := f.do(t, "POST", "/v1/sandboxes/claude-a/ports", `{"sandboxPort":5173,"hostIP":"0.0.0.0"}`, nil); st != http.StatusAccepted {
		t.Fatalf("publish on every interface = %d", st)
	}
	got = f.waitFor(t, func(m map[string]SandboxView) bool { return len(m["claude-a"].Ports) == 1 && !m["claude-a"].Busy })
	if p := got["claude-a"].Ports[0]; p.HostIP != "0.0.0.0" || p.HostPort != 5173 || p.SandboxPort != 5173 {
		t.Fatalf("port = %+v, want 0.0.0.0:5173 → 5173", p)
	}
}

func TestNewProject(t *testing.T) {
	f := newFixture(t, nil)
	var errBody map[string]string
	for _, body := range []string{`{"name":"../escape"}`, `{"name":"a/b"}`, `{}`, `{"name":"x","cloneUrl":"/etc"}`} {
		if st := f.do(t, "POST", "/v1/projects", body, &errBody); st != http.StatusBadRequest {
			t.Fatalf("%s: %d %v", body, st, errBody)
		}
	}
	var opts ProjectOptionsView
	if f.do(t, "GET", "/v1/project-options", "", &opts); opts.Dir != "~/Projects" {
		t.Fatalf("new projects should go in ~/Projects: %+v", opts)
	}

	// A URL names the project when no name is given.
	var cloned NewProjectView
	if st := f.do(t, "POST", "/v1/projects", `{"cloneUrl":"git@github.com:o/tools.git"}`, &cloned); st != http.StatusCreated ||
		cloned.Project.Name != "tools" || cloned.Project.Path != filepath.Join(core.ProjectsDir(), "tools") || cloned.Sandbox != nil {
		t.Fatalf("clone: %d %+v", st, cloned)
	}

	// With a task, the first sandbox starts too.
	var v NewProjectView
	st := f.do(t, "POST", "/v1/projects", `{"name":"fresh","task":"Build a todo app"}`, &v)
	if st != http.StatusCreated || v.Project.Name != "fresh" || v.Sandbox == nil || v.Sandbox.Title != "Build a todo app" || !v.Sandbox.Clone {
		t.Fatalf("new project: %d %+v", st, v)
	}
	f.waitFor(t, func(m map[string]SandboxView) bool { s := m[v.Sandbox.Name]; return s.Running && !s.Busy })
	var ps []ProjectView
	f.do(t, "GET", "/v1/projects", "", &ps)
	if len(ps) != 3 {
		t.Fatalf("projects = %+v", ps)
	}
	if st := f.do(t, "POST", "/v1/projects", `{"name":"fresh"}`, &errBody); st == http.StatusCreated {
		t.Fatal("a project can't be made twice")
	}
}

// postFiles sends a message with files as a multipart form.
func (f *fixture) postFiles(t *testing.T, name, text string, files map[string]string) int {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("text", text)
	names := slices.Sorted(maps.Keys(files))
	for _, n := range names {
		fw, _ := mw.CreateFormFile("file", n)
		_, _ = io.WriteString(fw, files[n])
	}
	mw.Close()
	req, _ := http.NewRequest("POST", f.srv.URL+"/v1/sandboxes/"+name+"/messages", &body)
	req.Header.Set("Authorization", "Bearer "+f.token)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := f.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// modes records the mode of each file copied into a sandbox.
type modes struct {
	*sbx.Mock
	mu    sync.Mutex
	modes []os.FileMode
}

func (m *modes) CopyIn(ctx context.Context, name, src, dst string) error {
	if fi, err := os.Stat(src); err == nil {
		m.mu.Lock()
		m.modes = append(m.modes, fi.Mode().Perm())
		m.mu.Unlock()
	}
	return m.Mock.CopyIn(ctx, name, src, dst)
}

func TestMessageWithFiles(t *testing.T) {
	var mock *sbx.Mock
	var be *modes
	f := newFixtureWith(t, []sbx.MockSeed{{Name: "claude-a", Agent: "claude", Workspace: "/src/repo"}},
		func(m *sbx.Mock) sbx.Backend { mock = m; be = &modes{Mock: m}; return be })
	f.waitFor(t, func(m map[string]SandboxView) bool { _, ok := m["claude-a"]; return ok })

	if st := f.postFiles(t, "claude-a", "  ", nil); st != http.StatusBadRequest {
		t.Errorf("an empty message = %d, want 400", st)
	}
	// The sandbox is stopped, so it is started before the files go in.
	files := map[string]string{"../../etc/passwd": "x", "my shot.png": "png", "dir/my shot.png": "png2"}
	if st := f.postFiles(t, "claude-a", "what's wrong here?", files); st != http.StatusAccepted {
		t.Fatalf("send = %d", st)
	}
	f.waitFor(t, func(m map[string]SandboxView) bool { return m["claude-a"].Running && !m["claude-a"].Busy })
	copied := mock.Copied("claude-a")
	if len(copied) != 3 {
		t.Fatalf("copied %v", copied)
	}
	var names []string
	for _, p := range copied {
		if !strings.HasPrefix(p, core.AttachDir+"/") {
			t.Errorf("%s isn't under %s", p, core.AttachDir)
		}
		names = append(names, path.Base(p))
	}
	if got := strings.Join(names, ","); got != "passwd,my_shot.png,my_shot-2.png" {
		t.Errorf("names = %s", got)
	}
	// sbx cp keeps the mode and the Mac user's uid, so the sandbox user
	// can only read files everyone can.
	be.mu.Lock()
	for _, m := range be.modes {
		if m&0o004 == 0 {
			t.Errorf("a file was copied with mode %v, which the sandbox user can't read", m)
		}
	}
	be.mu.Unlock()

	if st := f.postFiles(t, "claude-a", strings.Repeat("x", maxText+1), nil); st != http.StatusRequestEntityTooLarge {
		t.Errorf("text over the limit = %d, want 413", st)
	}

	big := maxUpload
	maxUpload = 10
	defer func() { maxUpload = big }()
	if st := f.postFiles(t, "claude-a", "", map[string]string{"a": strings.Repeat("x", 2<<20)}); st != http.StatusRequestEntityTooLarge {
		t.Errorf("a file over the limit = %d, want 413", st)
	}
}

// TestNames runs the cases the web and iPhone apps' copies of safeName
// and uniqueName are tested against too.
func TestNames(t *testing.T) {
	b, err := os.ReadFile("testdata/names.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases struct {
		Safe   [][2]string
		Unique []struct{ Names, Want []string }
	}
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases.Safe {
		got := safeName(c[0])
		if got != c[1] {
			t.Errorf("safeName(%q) = %q, want %q", c[0], got, c[1])
		}
		if again := safeName(got); again != got {
			t.Errorf("safeName(%q) = %q, want it unchanged", got, again)
		}
	}
	for _, c := range cases.Unique {
		taken := map[string]bool{}
		var got []string
		for _, n := range c.Names {
			name := uniqueName(safeName(n), taken)
			if again := safeName(name); again != name {
				t.Errorf("safeName(%q) = %q, want a numbered name unchanged", name, again)
			}
			got = append(got, name)
		}
		if !slices.Equal(got, c.Want) {
			t.Errorf("names for %q = %q, want %q", c.Names, got, c.Want)
		}
	}
}

func TestServerListsItsAddressesToPairedDevicesAndWhilePairing(t *testing.T) {
	f := newFixture(t, nil)
	f.srvHandler.Hosts = func(context.Context) []string {
		return []string{"192.168.1.20", "100.101.102.103", "mac.tail1234.ts.net"}
	}
	var info struct{ Hosts []string }

	if f.do(t, "GET", "/v1/server", "", &info); len(info.Hosts) != 3 {
		t.Fatalf("a paired device should see the addresses: %q", info.Hosts)
	}
	token := f.token
	f.token = ""
	if f.do(t, "GET", "/v1/server", "", &info); len(info.Hosts) != 0 {
		t.Fatalf("a stranger shouldn't see the addresses: %q", info.Hosts)
	}
	f.devs.OpenPairing(time.Minute, nil)
	if f.do(t, "GET", "/v1/server", "", &info); len(info.Hosts) != 3 {
		t.Fatalf("a device pairing should see the addresses: %q", info.Hosts)
	}
	f.token = token
}

func TestReplyImages(t *testing.T) {
	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{7}, 300)...)
	reply := "Took a screenshot: ![home](/tmp/shots/home.png). The old one, docs/old.png, is gone. Not /etc/passwd."
	f := newFixture(t, []sbx.MockSeed{{
		Name: "claude-a", Agent: "claude", Workspace: "/src/repo", Running: true,
		Events: []map[string]any{{"ts": time.Now().Unix(), "ev": "Stop", "msg": reply}},
		Images: map[string][]byte{"/tmp/shots/home.png": png, "/tmp/shots/other.png": png},
	}})
	f.waitFor(t, func(m map[string]SandboxView) bool { return m["claude-a"].HasReply })

	var rv ReplyView
	if st := f.do(t, "GET", "/v1/sandboxes/claude-a/reply", "", &rv); st != 200 {
		t.Fatalf("reply: %d", st)
	}
	if !slices.Equal(rv.Images, []string{"/tmp/shots/home.png", "docs/old.png"}) {
		t.Fatalf("images = %q", rv.Images)
	}

	get := func(p, etag string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest("GET", f.srv.URL+"/v1/sandboxes/claude-a/image?path="+url.QueryEscape(p), nil)
		req.Header.Set("Authorization", "Bearer "+f.token)
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		resp, err := f.srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}

	resp := get("/tmp/shots/home.png", "")
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !bytes.Equal(body, png) {
		t.Fatalf("image: %d, %d bytes", resp.StatusCode, len(body))
	}
	h := resp.Header
	if h.Get("Content-Type") != "image/png" || h.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(h.Get("Content-Security-Policy"), "sandbox") {
		t.Errorf("headers: %v", h)
	}
	etag := h.Get("ETag")
	if etag == "" {
		t.Fatal("no ETag")
	}
	if resp := get("/tmp/shots/home.png", etag); resp.StatusCode != http.StatusNotModified {
		t.Errorf("with its ETag: %d, want 304", resp.StatusCode)
	}
	if resp := get("/tmp/shots/home.png", `"`+strings.Repeat("0", 64)+`"`); resp.StatusCode != 200 {
		t.Errorf("with a stale ETag: %d, want 200", resp.StatusCode)
	}
	if resp := get("docs/old.png", ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("a named image that's gone: %d, want 404", resp.StatusCode)
	}
	// Only what the reply names is served, even if it is in the sandbox.
	for _, p := range []string{"/tmp/shots/other.png", "/etc/passwd", ""} {
		if resp := get(p, ""); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%q: %d, want 404", p, resp.StatusCode)
		}
	}
	f.token = ""
	if resp := get("/tmp/shots/home.png", ""); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("without a token: %d, want 401", resp.StatusCode)
	}
}

func TestReplyImagesNeedARunningSandbox(t *testing.T) {
	f := newFixture(t, []sbx.MockSeed{{
		Name: "claude-a", Agent: "claude", Workspace: "/src/repo", Running: true,
		Events: []map[string]any{{"ts": time.Now().Unix(), "ev": "Stop", "msg": "See /tmp/a.png"}},
		Images: map[string][]byte{"/tmp/a.png": []byte("png")},
	}})
	f.waitFor(t, func(m map[string]SandboxView) bool { return m["claude-a"].HasReply })
	if st := f.do(t, "POST", "/v1/sandboxes/claude-a/stop", "", nil); st != http.StatusAccepted {
		t.Fatalf("stop: %d", st)
	}
	f.waitFor(t, func(m map[string]SandboxView) bool { return !m["claude-a"].Running && !m["claude-a"].Busy })
	if st := f.do(t, "GET", "/v1/sandboxes/claude-a/image?path=/tmp/a.png", "", nil); st != http.StatusConflict {
		t.Errorf("a stopped sandbox's image: %d, want 409", st)
	}

	// Resumed while the stop still holds off reads: the resume ends that.
	mon := f.srvHandler.Monitor
	mon.mu.Lock()
	mon.noProbeUntil["claude-a"] = time.Now().Add(time.Minute)
	mon.mu.Unlock()
	if st := f.do(t, "POST", "/v1/sandboxes/claude-a/resume", "", nil); st != http.StatusAccepted {
		t.Fatalf("resume: %d", st)
	}
	f.waitFor(t, func(m map[string]SandboxView) bool { return m["claude-a"].Running && !m["claude-a"].Busy })
	if st := f.do(t, "GET", "/v1/sandboxes/claude-a/image?path=/tmp/a.png", "", nil); st != http.StatusOK {
		t.Errorf("an image right after a resume: %d, want 200", st)
	}
}

// slowImages holds image reads until their context ends, and notes any
// that could reach the sandbox once it is stopping.
type slowImages struct {
	*sbx.Mock
	started  chan struct{}
	inFlight atomic.Int32
	stopped  atomic.Bool
	raced    atomic.Bool
}

func (b *slowImages) Exec(ctx context.Context, name, script string) (string, error) {
	if !strings.Contains(script, "# @@image") {
		return b.Mock.Exec(ctx, name, script)
	}
	if b.stopped.Load() {
		b.raced.Store(true)
	}
	b.inFlight.Add(1)
	defer b.inFlight.Add(-1)
	select {
	case b.started <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return "", ctx.Err()
}

func (b *slowImages) Stop(ctx context.Context, name string) error {
	b.stopped.Store(true)
	if b.inFlight.Load() > 0 {
		b.raced.Store(true)
	}
	return b.Mock.Stop(ctx, name)
}

func TestStopWaitsOutAndRefusesImageReads(t *testing.T) {
	be := &slowImages{started: make(chan struct{}, 1)}
	f := newFixtureWith(t, []sbx.MockSeed{{
		Name: "claude-a", Agent: "claude", Workspace: "/src/repo", Running: true,
		Events: []map[string]any{{"ts": time.Now().Unix(), "ev": "Stop", "msg": "See /tmp/a.png"}},
		Images: map[string][]byte{"/tmp/a.png": []byte("png")},
	}}, func(m *sbx.Mock) sbx.Backend { be.Mock = m; return be })
	f.waitFor(t, func(m map[string]SandboxView) bool { return m["claude-a"].HasReply })

	first := make(chan int, 1)
	go func() { first <- f.do(t, "GET", "/v1/sandboxes/claude-a/image?path=/tmp/a.png", "", nil) }()
	select {
	case <-be.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the image read never started")
	}
	if st := f.do(t, "POST", "/v1/sandboxes/claude-a/stop", "", nil); st != http.StatusAccepted {
		t.Fatalf("stop: %d", st)
	}
	// While it stops, a new read is refused rather than sent to sbx exec.
	if st := f.do(t, "GET", "/v1/sandboxes/claude-a/image?path=/tmp/a.png", "", nil); st != http.StatusConflict {
		t.Errorf("an image read while stopping: %d, want 409", st)
	}
	if st := <-first; st != http.StatusConflict {
		t.Errorf("the read the stop cancelled: %d, want 409", st)
	}
	f.waitFor(t, func(m map[string]SandboxView) bool { return m["claude-a"].State == "stopped" && !m["claude-a"].Busy })
	if be.raced.Load() {
		t.Fatal("an image read could reach the sandbox while it was stopping")
	}
}
