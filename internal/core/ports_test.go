package core

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/cmrigney/sbx-projects/internal/sbx"
)

// stuck can't take access back while no is set.
type stuck struct {
	*sbx.Mock
	no    bool
	tries int
}

func (b *stuck) DenyHostPort(ctx context.Context, name string, port int) error {
	b.tries++
	if b.no {
		return errors.New("no")
	}
	return b.Mock.DenyHostPort(ctx, name, port)
}

func TestSweepPorts(t *testing.T) {
	ctx := context.Background()
	port := func(host int) sbx.Port { return sbx.Port{HostIP: "127.0.0.1", HostPort: host, SandboxPort: 3000} }
	s, mock, _ := newTestService(t, []sbx.MockSeed{
		{Name: AssistantSandbox, Agent: "claude", Running: true},
		{Name: "kept", Running: true, Ports: []sbx.Port{port(1)}},
		{Name: "closed", Running: true},
		{Name: "stopped", Ports: []sbx.Port{port(3)}},
	})
	be := &stuck{Mock: mock}
	s.Backend = be
	for i, name := range []string{"kept", "closed", "stopped", "gone"} {
		if err := s.GrantPort(ctx, name, port(i+1), true); err != nil {
			t.Fatal(err)
		}
	}
	live, _ := mock.List(ctx)
	check := func(what string, want ...int) {
		t.Helper()
		if got := mock.Allowed(AssistantSandbox); !slices.Equal(got, want) {
			t.Fatalf("%s: allowed %v, want %v", what, got, want)
		}
	}
	later := time.Now().Add(time.Minute)

	s.SweepPorts(ctx, live, time.Now())
	check("a listing that may be from before", 1, 2, 3, 4)
	s.SweepPorts(ctx, live[1:], later)
	check("no sandbox to use them", 1, 2, 3, 4)
	be.no = true
	s.SweepPorts(ctx, live, later)
	s.SweepPorts(ctx, live, later.Add(time.Second))
	if be.tries != 3 {
		t.Fatalf("tried %d times, want once each", be.tries)
	}
	be.no = false
	s.SweepPorts(ctx, live, later.Add(2*sweepRetry))
	check("what ended", 1)
	// Who published the stopped sandbox's port is remembered.
	gs, err := s.Store.AssistantPorts()
	if err != nil || len(gs) != 2 || gs[1].Sandbox != "stopped" || gs[1].Granted || !gs[1].Published {
		t.Fatalf("records = %+v, %v", gs, err)
	}

	// A grant that can't be taken back doesn't keep the port published, and
	// is tried again later.
	be.no = true
	if err := Run(ctx, s.UnpublishPort("kept", port(1))); err != nil {
		t.Fatal(err)
	}
	check("still stuck", 1)
	be.no = false
	live, _ = mock.List(ctx)
	s.SweepPorts(ctx, live, later.Add(4*sweepRetry))
	check("unstuck")
}
