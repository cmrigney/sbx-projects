package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/cmrigney/sbx-projects/internal/assistant"
	"github.com/cmrigney/sbx-projects/internal/sbx"
)

// The assistant's access to a port on the host ends with the forwarding it
// was given for, and only forwarding made for it is its to end.
func TestAssistantPortsEndTogether(t *testing.T) {
	t.Parallel()
	f, mock := withChat(t, []sbx.MockSeed{{Name: "claude-a", Agent: "claude", Workspace: "/src/repo", Running: true, AgentUp: true, Clone: true}})
	box := f.waitFor(t, func(m map[string]SandboxView) bool { return m["claude-a"].Running })["claude-a"]
	tb, h := NewToolbox(f.srvHandler), &toolHost{limit: 1, started: map[string]int64{"claude-a": box.CreatedAt}}
	call := func(name string, port int) (string, error) {
		return tb.Call(context.Background(), name, json.RawMessage(fmt.Sprintf(`{"sandbox":"claude-a","port":%d}`, port)), h)
	}
	open := func(port int) {
		t.Helper()
		if _, err := call("open_port", port); err != nil {
			t.Fatal(err)
		}
	}
	do := func(method, path, body string) {
		t.Helper()
		if st := f.do(t, method, "/v1/sandboxes/claude-a"+path, body, nil); st != http.StatusAccepted {
			t.Fatalf("%s %s = %d", method, path, st)
		}
	}
	// ports waits until n are published, with nothing going on.
	ports := func(n int) []PortView {
		t.Helper()
		return f.waitFor(t, func(m map[string]SandboxView) bool { return !m["claude-a"].Busy && len(m["claude-a"].Ports) == n })["claude-a"].Ports
	}
	allowed := func(n int) {
		t.Helper()
		if got := mock.Allowed(assistant.SandboxName); len(got) != n {
			t.Fatalf("allowed %v, want %d", got, n)
		}
	}

	// The user unpublishes what the assistant opened.
	open(3000)
	allowed(1)
	do("POST", "/ports/unpublish", fmt.Sprintf(`{"hostPort":%d}`, ports(1)[0].HostPort))
	ports(0)
	allowed(0)

	// The assistant is done with what the user published, on this Mac only.
	do("POST", "/ports", `{"hostIp":"127.0.0.1","hostPort":8080,"sandboxPort":3000}`)
	ports(1)
	if _, err := call("close_port", 3000); err == nil {
		t.Fatal("closed a port it never opened")
	}
	open(3000)
	allowed(1)
	if out, err := call("close_port", 3000); err != nil || !strings.Contains(out, "still published") {
		t.Fatalf("close = %s, %v", out, err)
	}
	allowed(0)
	if p := ports(1)[0]; p.HostPort != 8080 {
		t.Fatalf("ports = %+v", p)
	}

	// localhost isn't where a port published on another address is.
	do("POST", "/ports", `{"hostIp":"192.168.1.5","hostPort":9090,"sandboxPort":4000}`)
	ports(2)
	open(4000)
	ports(3)
	for _, p := range mock.Allowed(assistant.SandboxName) {
		if p == 9090 {
			t.Fatal("allowed whatever is on localhost:9090")
		}
	}

	// What it opened stays its to close, though its access ended.
	do("POST", "/stop", "")
	f.waitFor(t, func(m map[string]SandboxView) bool { return !m["claude-a"].Busy && !m["claude-a"].Running })
	allowed(0)
	if _, err := call("open_port", 4000); err == nil {
		t.Fatal("opened a port of a stopped sandbox")
	}
	do("POST", "/resume", "")
	f.waitFor(t, func(m map[string]SandboxView) bool { return !m["claude-a"].Busy && m["claude-a"].Running })
	open(4000)
	ports(3)
	allowed(1)
	if _, err := call("close_port", 4000); err != nil {
		t.Fatal(err)
	}
	ports(2)
	allowed(0)

	// The user removes the sandbox.
	open(3000)
	allowed(1)
	do("DELETE", "", "")
	f.waitFor(t, func(m map[string]SandboxView) bool { _, there := m["claude-a"]; return !there })
	allowed(0)
}
