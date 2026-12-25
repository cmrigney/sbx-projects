package core

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cmrigney/sbx-projects/internal/sbx"
	"github.com/cmrigney/sbx-projects/internal/store"
)

// AssistantSandbox is the sandbox the assistant lives in, and the only one
// that is ever allowed to reach ports on the host.
//
// Such a grant is for a port number, whatever listens there, so it must not
// outlive the forwarding it was made for. Each is recorded before it is made,
// and the record goes only once the grant has. What ends the forwarding here
// takes the grant back first, and SweepPorts catches the rest.
const AssistantSandbox = "sbx-assistant"

const (
	// sweepGrace is how old a grant is before a listing without its
	// forwarding counts, as sbx may take a moment to list a new port.
	sweepGrace = 10 * time.Second
	sweepRetry = time.Minute
)

// portSweep keeps sweeps from overlapping, and from trying what failed
// again at every listing.
type portSweep struct {
	mu    sync.Mutex
	retry map[int]time.Time
}

// GrantPort lets the assistant reach a port that sandbox name publishes.
// published says that it was published for the assistant.
func (s *Service) GrantPort(ctx context.Context, name string, p sbx.Port, published bool) error {
	if err := s.Store.SaveAssistantPort(store.AssistantPort{
		HostPort: p.HostPort, Sandbox: name, SandboxPort: p.SandboxPort, Published: published, Granted: true}); err != nil {
		return err
	}
	return s.Backend.AllowHostPort(ctx, AssistantSandbox, p.HostPort)
}

// RevokePort takes a grant back. The record stays, for who published it.
func (s *Service) RevokePort(ctx context.Context, g store.AssistantPort) error {
	if !g.Granted {
		return nil
	}
	if err := s.Backend.DenyHostPort(ctx, AssistantSandbox, g.HostPort); err != nil {
		return err
	}
	return s.Store.RevokeAssistantPort(g)
}

// revokePorts takes back the grants match accepts. One that can't be is
// left for SweepPorts, so it doesn't keep the user from closing the port.
func (s *Service) revokePorts(ctx context.Context, match func(store.AssistantPort) bool) {
	gs, err := s.Store.AssistantPorts()
	warn(err, "read the assistant's ports")
	for _, g := range gs {
		if match(g) {
			warn(s.RevokePort(ctx, g), "take back the assistant's access to a port", "sandbox", g.Sandbox, "port", g.HostPort)
		}
	}
}

// forgetPorts drops the records match accepts whose grants are gone.
func (s *Service) forgetPorts(match func(store.AssistantPort) bool) {
	gs, err := s.Store.AssistantPorts()
	warn(err, "read the assistant's ports")
	for _, g := range gs {
		if match(g) && !g.Granted {
			warn(s.Store.RemoveAssistantPort(g), "forget a port of the assistant's", "port", g.HostPort)
		}
	}
}

// SweepPorts takes back grants whose forwarding ended some other way, such
// as sbx ports --unpublish or sbx rm in a terminal. live is what sbx listed
// when asked at the time asked.
func (s *Service) SweepPorts(ctx context.Context, live []sbx.Sandbox, asked time.Time) {
	if !s.sweep.mu.TryLock() {
		return
	}
	defer s.sweep.mu.Unlock()
	gs, err := s.Store.AssistantPorts()
	if err != nil {
		slog.Warn("read the assistant's ports", "err", err)
		return
	}
	find := func(name string) *sbx.Sandbox {
		if i := slices.IndexFunc(live, func(l sbx.Sandbox) bool { return l.Name == name }); i >= 0 {
			return &live[i]
		}
		return nil
	}
	// With no sandbox to use them, grants can wait until there is one.
	reachable := find(AssistantSandbox) != nil
	for _, g := range gs {
		box := find(g.Sandbox)
		stopped := box != nil && !box.Running()
		listed := box != nil && slices.ContainsFunc(box.Ports, func(p sbx.Port) bool {
			return p.HostPort == g.HostPort && p.SandboxPort == g.SandboxPort && TCP(p)
		})
		// A stopped sandbox holds no port, whether or not it is listed.
		if listed && !stopped || asked.Sub(g.At) < sweepGrace {
			continue
		}
		if g.Granted {
			if !reachable || asked.Before(s.sweep.retry[g.HostPort]) {
				continue
			}
			if err := s.RevokePort(ctx, g); err != nil {
				slog.Warn("take back the assistant's access to a port", "sandbox", g.Sandbox, "port", g.HostPort, "err", err)
				if s.sweep.retry == nil {
					s.sweep.retry = map[int]time.Time{}
				}
				s.sweep.retry[g.HostPort] = asked.Add(sweepRetry)
				continue
			}
			delete(s.sweep.retry, g.HostPort)
		}
		// A stopped sandbox may publish its ports again when it starts.
		if !stopped {
			warn(s.Store.RemoveAssistantPort(g), "forget a port of the assistant's", "port", g.HostPort)
		}
	}
}

// TCP says whether the port forwards TCP, as one without a protocol does.
func TCP(p sbx.Port) bool { return p.Protocol == "" || strings.HasPrefix(p.Protocol, "tcp") }
