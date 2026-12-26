package api

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cmrigney/sbx-projects/internal/sbx"
)

// scripted attaches to a shell script in place of an agent's session.
type scripted struct {
	*sbx.Mock
	script string
}

func (b scripted) Interactive(string, ...string) *exec.Cmd { return exec.Command("sh", "-c", b.script) }

// echoKeys shows what it's sent, with control characters as ^[ and so on.
const echoKeys = `stty raw -echo; printf 'ready\r\n'; exec cat -v`

func screenFixture(t *testing.T, script string) *fixture {
	t.Helper()
	f := newFixtureWith(t, []sbx.MockSeed{{Name: "claude-a", Agent: "claude", Workspace: "/src/repo", Running: true, AgentUp: true}},
		func(m *sbx.Mock) sbx.Backend { return scripted{m, script} })
	f.waitFor(t, func(m map[string]SandboxView) bool { return m["claude-a"].AgentUp })
	return f
}

func (f *fixture) openScreen(t *testing.T, name string) string {
	t.Helper()
	var res struct{ ID string }
	if st := f.do(t, "POST", "/v1/sandboxes/"+name+"/screen", `{"cols":40,"rows":10}`, &res); st != http.StatusCreated || res.ID == "" {
		t.Fatalf("opening: %d %+v", st, res)
	}
	return "/v1/screens/" + res.ID
}

func screenText(v ScreenView) string {
	var out strings.Builder
	for _, line := range v.Lines {
		col := 0
		for _, r := range line {
			out.WriteString(strings.Repeat(" ", max(r.X-col, 0)) + r.Text)
			col = r.X + len([]rune(r.Text))
		}
		out.WriteString("\n")
	}
	return out.String()
}

// screenUntil follows the screen, as the watch does, until ok accepts it.
func (f *fixture) screenUntil(t *testing.T, path string, ok func(ScreenView) bool) ScreenView {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var v ScreenView
	for time.Now().Before(deadline) {
		after := v.Rev
		v = ScreenView{}
		if st := f.do(t, "GET", fmt.Sprintf("%s?after=%d&wait=1", path, after), "", &v); st != http.StatusOK {
			t.Fatalf("screen: %d", st)
		}
		if ok(v) {
			return v
		}
	}
	t.Fatalf("timed out; last screen %+v:\n%s", v, screenText(v))
	return v
}

func shows(want string) func(ScreenView) bool {
	return func(v ScreenView) bool { return strings.Contains(screenText(v), want) }
}

func TestScreenTypesWithoutEnterAndPressesKeys(t *testing.T) {
	f := screenFixture(t, echoKeys)
	path := f.openScreen(t, "claude-a")
	v := f.screenUntil(t, path, shows("ready"))
	if v.Status != screenOpen || v.Cols != 40 || v.Rows != 10 || len(v.Lines) != 10 || v.Cursor == nil {
		t.Fatalf("screen = %+v", v)
	}
	for _, in := range []string{`{"text":"Forward slash compact.\n"}`, `{"key":"up"}`, `{"key":"esc"}`, `{"key":"shift-tab"}`, `{"key":"ctrl-c"}`, `{"key":"enter"}`} {
		if st := f.do(t, "POST", path+"/input", in, nil); st != http.StatusAccepted {
			t.Fatalf("%s: %d", in, st)
		}
	}
	f.screenUntil(t, path, shows("/compact ^[[A^[^[[Z^C^M"))
	for _, in := range []string{`{}`, `{"text":" \n "}`, `{"key":"f99"}`} {
		if st := f.do(t, "POST", path+"/input", in, nil); st != http.StatusBadRequest {
			t.Fatalf("%s: %d", in, st)
		}
	}
}

func TestScreenScrollsOnlyWhereTheMouseIsOn(t *testing.T) {
	f := screenFixture(t, `printf '\033[?1000h\033[?1006h'; `+echoKeys)
	path := f.openScreen(t, "claude-a")
	f.screenUntil(t, path, shows("ready"))
	f.do(t, "POST", path+"/input", `{"scroll":2}`, nil)
	f.screenUntil(t, path, shows("^[[<64;21;6M^[[<64;21;6M"))
	f.do(t, "POST", path+"/input", `{"scroll":-1}`, nil)
	f.screenUntil(t, path, shows("^[[<65;21;6M"))

	f = screenFixture(t, echoKeys)
	path = f.openScreen(t, "claude-a")
	f.screenUntil(t, path, shows("ready"))
	f.do(t, "POST", path+"/input", `{"scroll":2}`, nil)
	f.do(t, "POST", path+"/input", `{"text":"after"}`, nil)
	if v := f.screenUntil(t, path, shows("after")); strings.Contains(screenText(v), "^[") {
		t.Fatalf("scrolled a program without the mouse:\n%s", screenText(v))
	}
}

func TestScreenKeepsStyles(t *testing.T) {
	f := screenFixture(t, `stty raw -echo; printf '\033[1;31mred\033[0m  plain \033[38;2;1;2;3;48;5;4mrgb\033[0m \033[7minv\033[0m 日本x'; exec cat`)
	path := f.openScreen(t, "claude-a")
	v := f.screenUntil(t, path, shows("本"))
	want := []ScreenRun{
		{X: 0, Text: "red", FG: "1", Bold: true},
		{X: 5, Text: "plain"},
		{X: 11, Text: "rgb", FG: "010203", BG: "4"},
		{X: 15, Text: "inv", Reverse: true},
		{X: 19, Text: "日本x"},
	}
	if fmt.Sprint(v.Lines[0]) != fmt.Sprint(want) {
		t.Fatalf("runs = %+v", v.Lines[0])
	}
	if len(v.Lines[1]) != 0 {
		t.Fatalf("a blank line has %+v", v.Lines[1])
	}
}

func TestScreenWaitsForAChange(t *testing.T) {
	f := screenFixture(t, echoKeys)
	path := f.openScreen(t, "claude-a")
	f.screenUntil(t, path, shows("ready"))
	time.Sleep(1200 * time.Millisecond) // past the redraw after SyncTimeout
	var v, same ScreenView
	f.do(t, "GET", path, "", &v)
	f.do(t, "GET", fmt.Sprintf("%s?after=%d", path, v.Rev), "", &same)
	if same.Rev != v.Rev || same.Lines != nil || same.Status != screenOpen {
		t.Fatalf("unchanged screen = %+v", same)
	}
	go func() {
		time.Sleep(200 * time.Millisecond)
		f.do(t, "POST", path+"/input", `{"text":"hello"}`, nil)
	}()
	began := time.Now()
	f.do(t, "GET", fmt.Sprintf("%s?after=%d&wait=5", path, v.Rev), "", &v)
	if took := time.Since(began); !shows("hello")(v) || took < 150*time.Millisecond || took > 3*time.Second {
		t.Fatalf("after %s: %+v", took, v)
	}
}

func TestScreenSaysWhyItClosed(t *testing.T) {
	f := screenFixture(t, `exit 0`)
	closed := func(v ScreenView) bool { return v.Status == screenClosed }
	path := f.openScreen(t, "claude-a")
	if v := f.screenUntil(t, path, closed); v.Message != "Detached" {
		t.Fatalf("message = %q", v.Message)
	}
	if st := f.do(t, "POST", path+"/input", `{"key":"enter"}`, nil); st != http.StatusConflict {
		t.Fatalf("typing into a closed terminal: %d", st)
	}
	if v := f.screenUntil(t, f.openScreen(t, "nope"), closed); !strings.Contains(v.Message, "no sandbox called nope") {
		t.Fatalf("message = %q", v.Message)
	}
}

func TestScreenBelongsToItsDevice(t *testing.T) {
	f := screenFixture(t, echoKeys)
	path := f.openScreen(t, "claude-a")
	own := f.token
	code := f.devs.OpenPairing(time.Minute, nil)
	var res struct{ Token string }
	f.do(t, "POST", "/v1/pair", `{"code":"`+code+`","device":"Other"}`, &res)
	f.token = res.Token
	if st := f.do(t, "GET", path, "", nil); st != http.StatusNotFound {
		t.Fatalf("another device got %d", st)
	}
	f.token = "wrong"
	if st := f.do(t, "GET", path, "", nil); st != http.StatusUnauthorized {
		t.Fatalf("a bad token got %d", st)
	}
	f.token = own
	if st := f.do(t, "GET", path, "", nil); st != http.StatusOK {
		t.Fatalf("its own device got %d", st)
	}
}

func (f *fixture) screenGone(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		// Counted here, as asking for the screen would keep it open.
		f.srvHandler.screens.mu.Lock()
		_, ok := f.srvHandler.screens.open[strings.TrimPrefix(path, "/v1/screens/")]
		f.srvHandler.screens.mu.Unlock()
		if !ok {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s is still open", path)
}

func TestScreenIsLetGo(t *testing.T) {
	old := screenIdle
	t.Cleanup(func() { screenIdle = old })

	f := screenFixture(t, echoKeys)
	path := f.openScreen(t, "claude-a")
	if st := f.do(t, "DELETE", path, "", nil); st != http.StatusOK {
		t.Fatalf("closing: %d", st)
	}
	f.screenGone(t, path)

	first := f.openScreen(t, "claude-a")
	for range maxScreens {
		time.Sleep(2 * time.Millisecond)
		path = f.openScreen(t, "claude-a")
	}
	f.screenGone(t, first)
	f.screenUntil(t, path, shows("ready"))

	screenIdle = 100 * time.Millisecond
	f.screenGone(t, f.openScreen(t, "claude-a"))
}

// openCount is how many screens the server has open.
func (f *fixture) openCount() int {
	f.srvHandler.screens.mu.Lock()
	defer f.srvHandler.screens.mu.Unlock()
	return len(f.srvHandler.screens.open)
}

// A program can let go of the terminal and keep running. There's nothing
// left to show or type to then.
func TestScreenClosesWhenItsProgramLetsGoOfTheTerminal(t *testing.T) {
	f := screenFixture(t, `trap '' HUP; printf ready; exec sleep 20 </dev/null >/dev/null 2>&1`)
	path := f.openScreen(t, "claude-a")
	f.screenUntil(t, path, func(v ScreenView) bool { return v.Status == screenClosed })
	if st := f.do(t, "POST", path+"/input", `{"key":"enter"}`, nil); st != http.StatusConflict {
		t.Fatalf("typing to nothing: %d", st)
	}
	f.do(t, "DELETE", path, "", nil)
	f.screenGone(t, path)
}

// Ending the attach client can take seconds, which must not leave closed
// screens around or let more than maxScreens be open.
func TestScreenLimitHoldsWhileOthersEnd(t *testing.T) {
	f := screenFixture(t, `trap '' HUP; printf ready; exec sleep 5`)
	var path string
	for range 3 * maxScreens {
		path = f.openScreen(t, "claude-a")
		if n := f.openCount(); n > maxScreens {
			t.Fatalf("%d screens are open", n)
		}
	}
	f.screenUntil(t, path, shows("ready"))
	f.do(t, "DELETE", path, "", nil)
	if st := f.do(t, "GET", path, "", nil); st != http.StatusNotFound {
		t.Fatalf("a closed screen answers %d", st)
	}
}

func TestScreenShowsNothingAfterItsDeviceIsRemoved(t *testing.T) {
	// The regular check would close it first.
	old := recheckEvery
	recheckEvery = time.Hour
	t.Cleanup(func() { recheckEvery = old })

	flag := filepath.Join(t.TempDir(), "go")
	f := screenFixture(t, `printf ready; while [ ! -e '`+flag+`' ]; do sleep 0.05; done; printf secret; exec sleep 5`)
	path := f.openScreen(t, "claude-a")
	f.screenUntil(t, path, shows("ready"))
	time.Sleep(1200 * time.Millisecond) // past the redraw after SyncTimeout
	var v ScreenView
	f.do(t, "GET", path, "", &v)

	status, got := make(chan int, 1), ScreenView{}
	go func() { status <- f.do(t, "GET", fmt.Sprintf("%s?after=%d&wait=5", path, v.Rev), "", &got) }()
	time.Sleep(200 * time.Millisecond)
	for _, d := range f.devs.List() {
		if _, err := f.devs.Remove(d.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if st := <-status; st != http.StatusUnauthorized || got.Lines != nil {
		t.Fatalf("a removed device got %d:\n%s", st, screenText(got))
	}
	f.screenGone(t, path)
}
