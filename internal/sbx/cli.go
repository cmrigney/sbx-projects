package sbx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/cmrigney/sbx-projects/internal/applog"
)

type CLI struct {
	Bin string
}

func NewCLI(bin string) *CLI {
	if bin == "" {
		bin = "sbx"
	}
	return &CLI{Bin: bin}
}

func (c *CLI) run(ctx context.Context, stdin string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, c.Bin, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	start := time.Now()
	err := cmd.Run()
	// Scripts on stdin carry prompts, so only their size is logged.
	attrs := []any{"args", args, "stdin_bytes", len(stdin), "took", time.Since(start).Round(time.Millisecond)}
	if err != nil {
		slog.Error("sbx failed", append(attrs, "err", err,
			"stderr", applog.Tail(errb.String(), 4096), "stdout", applog.Tail(out.String(), 1024))...)
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = strings.TrimSpace(out.String())
		}
		if msg != "" {
			return out.String(), fmt.Errorf("sbx %s: %s", args[0], lastLine(msg))
		}
		return out.String(), fmt.Errorf("sbx %s: %w", args[0], err)
	}
	level := slog.LevelDebug
	if changes(args) {
		level = slog.LevelInfo
	}
	slog.Log(context.Background(), level, "sbx ran", attrs...)
	return out.String(), nil
}

// changes reports whether the call changes a sandbox, as opposed to the
// listing and probing that runs every few seconds.
func changes(args []string) bool {
	switch args[0] {
	case "run", "create", "stop", "rm", "ports", "cp", "policy":
		return true
	}
	return false
}

func (c *CLI) List(ctx context.Context) ([]Sandbox, error) {
	out, err := c.run(ctx, "", "ls", "--json")
	if err != nil {
		return nil, err
	}
	return parseList([]byte(out))
}

func parseList(b []byte) ([]Sandbox, error) {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		return nil, nil
	}
	var list []Sandbox
	if b[0] == '[' {
		err := json.Unmarshal(b, &list)
		return list, err
	}
	var wrapped struct {
		Sandboxes []Sandbox `json:"sandboxes"`
	}
	if err := json.Unmarshal(b, &wrapped); err != nil {
		return nil, err
	}
	return wrapped.Sandboxes, nil
}

func (c *CLI) MCPServers(ctx context.Context) ([]MCPServer, error) {
	out, err := c.run(ctx, "", "mcp", "ls", "--json")
	if err != nil {
		return nil, err
	}
	b := bytes.TrimSpace([]byte(out))
	if len(b) == 0 || string(b) == "null" {
		return nil, nil
	}
	var list []MCPServer
	err = json.Unmarshal(b, &list)
	return list, err
}

func (c *CLI) Create(ctx context.Context, o CreateOptions) error {
	args := []string{"run", "-d", "--name", o.Name}
	if o.Path == "" {
		// sbx run shares the current folder when it is given no path. Only
		// sbx create leaves the folder out.
		args = []string{"create", "--name", o.Name}
	}
	if o.Clone {
		args = append(args, "--clone")
	}
	for _, k := range o.Kits {
		args = append(args, "--kit", k)
	}
	if len(o.MCPs) > 0 {
		args = append(args, "--static-mcp", strings.Join(o.MCPs, ","))
	}
	args = append(args, o.Agent)
	if o.Path != "" {
		args = append(args, o.Path)
	}
	if _, err := c.run(ctx, "", args...); err != nil || o.Path != "" {
		return err
	}
	// Detached, so it keeps running with nothing attached.
	return c.Start(ctx, o.Name)
}

func (c *CLI) Start(ctx context.Context, name string) error {
	_, err := c.run(ctx, "", "run", "-d", "--name", name)
	return err
}

func (c *CLI) Stop(ctx context.Context, name string) error {
	_, err := c.run(ctx, "", "stop", name)
	return err
}

func (c *CLI) Remove(ctx context.Context, name string) error {
	_, err := c.run(ctx, "", "rm", "-f", name)
	return err
}

func (c *CLI) PublishPort(ctx context.Context, name string, p Port) error {
	_, err := c.run(ctx, "", "ports", name, "--publish", p.Spec())
	return err
}

func (c *CLI) UnpublishPort(ctx context.Context, name string, p Port) error {
	_, err := c.run(ctx, "", "ports", name, "--unpublish", p.Spec())
	return err
}

func (c *CLI) CopyIn(ctx context.Context, name, src, dst string) error {
	_, err := c.run(ctx, "", "cp", src, name+":"+dst)
	return err
}

// Exec feeds the script on stdin so it never has to survive argv quoting.
func (c *CLI) Exec(ctx context.Context, name, script string) (string, error) {
	return c.run(ctx, script, "exec", "-i", name, "bash", "-s")
}

// Connect keeps the end of the program's stderr, which says why it ended
// when that wasn't asked for.
func (c *CLI) Connect(name string, argv ...string) (io.ReadWriteCloser, error) {
	// Never -t: a terminal would change the bytes.
	cmd := exec.Command(c.Bin, append([]string{"exec", "-i", name}, argv...)...)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	p := &process{cmd: cmd, in: in, out: out}
	cmd.Stderr = &p.stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	slog.Info("sbx connect", "sandbox", name, "argv", argv)
	return p, nil
}

// process is a program's stdin and stdout.
type process struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    io.ReadCloser
	stderr tail
	once   sync.Once
	err    error
}

func (p *process) Write(b []byte) (int, error) { return p.in.Write(b) }

// Read reports why the program failed instead of io.EOF, if it did.
func (p *process) Read(b []byte) (int, error) {
	n, err := p.out.Read(b)
	if err != nil {
		p.wait()
		if p.err != nil {
			err = p.err
		}
	}
	return n, err
}

func (p *process) wait() {
	p.once.Do(func() {
		if err := p.cmd.Wait(); err != nil {
			p.err = err
			if s := p.stderr.String(); s != "" {
				p.err = errors.New(lastLine(s))
			}
			slog.Warn("sbx connection ended", "err", err, "stderr", p.stderr.String())
		}
	})
}

// closeWait is how long a program has to end once its stdin closes.
const closeWait = 3 * time.Second

func (p *process) Close() error {
	_ = p.in.Close()
	kill := time.AfterFunc(closeWait, func() { _ = p.cmd.Process.Kill() })
	go func() {
		// Until the output is drained, a program blocked on writing can't end.
		_, _ = io.Copy(io.Discard, p.out)
		p.wait()
		kill.Stop()
	}()
	return nil
}

// tail keeps the last few KiB written to it.
type tail struct {
	mu sync.Mutex
	b  []byte
}

func (t *tail) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, b...)
	if n := len(t.b) - 4096; n > 0 {
		t.b = append([]byte(nil), t.b[n:]...)
	}
	return len(b), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.b))
}

func (c *CLI) AllowHostPort(ctx context.Context, name string, port int) error {
	_, err := c.run(ctx, "", "policy", "allow", "network", "--sandbox", name, fmt.Sprintf("localhost:%d", port))
	return err
}

func (c *CLI) DenyHostPort(ctx context.Context, name string, port int) error {
	_, err := c.run(ctx, "", "policy", "rm", "network", "--sandbox", name, "--resource", fmt.Sprintf("localhost:%d", port))
	return err
}

func (c *CLI) Interactive(name string, argv ...string) *exec.Cmd {
	slog.Info("sbx interactive", "sandbox", name, "argv", argv)
	return exec.Command(c.Bin, append([]string{"exec", "-it", name}, argv...)...)
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			return l
		}
	}
	return s
}

// ErrNotFound reports that the sbx binary is not on PATH.
var ErrNotFound = errors.New("sbx not found on PATH")

func (c *CLI) Check() error {
	if _, err := exec.LookPath(c.Bin); err != nil {
		return ErrNotFound
	}
	return nil
}
