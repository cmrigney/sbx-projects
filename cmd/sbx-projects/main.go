// Command sbx-projects is a terminal UI for running coding agents in sandboxes
// through the sbx CLI, organised by project.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/cmrigney/sbx-projects/internal/api"
	"github.com/cmrigney/sbx-projects/internal/applog"
	"github.com/cmrigney/sbx-projects/internal/assistant"
	"github.com/cmrigney/sbx-projects/internal/core"
	"github.com/cmrigney/sbx-projects/internal/sbx"
	"github.com/cmrigney/sbx-projects/internal/store"
	"github.com/cmrigney/sbx-projects/internal/ui"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "api" {
		if err := runAPICmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "sbx-projects api:", err)
			os.Exit(1)
		}
		return
	}
	defPath, _ := store.DefaultPath()
	dbPath := flag.String("db", defPath, "path to the projects database")
	sbxBin := flag.String("sbx", "sbx", "sbx binary to run")
	demo := flag.Bool("demo", false, "run against built-in demo data instead of sbx")
	logPath := flag.String("log", os.Getenv("SBX_PROJECTS_LOG"), `debug log file; empty for a new one in the temp directory, "off" for none`)
	logLevel := slog.LevelInfo
	flag.TextVar(&logLevel, "log-level", logLevel, "debug log level: debug, info, warn or error")
	flag.Parse()

	path, closer, err := applog.Open(*logPath, logLevel)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sbx-projects: no debug log:", err)
	}
	defer closer.Close()
	if path != "" {
		fmt.Fprintln(os.Stderr, "sbx-projects: debug log at", path)
	}
	slog.Info("starting", "args", os.Args[1:], "db", *dbPath, "sbx", *sbxBin, "demo", *demo, "os", runtime.GOOS, "arch", runtime.GOARCH)

	if err := run(*dbPath, *sbxBin, *demo, path); err != nil {
		slog.Error("exiting", "err", err)
		closer.Close()
		fmt.Fprintln(os.Stderr, "sbx-projects:", err)
		if path != "" {
			fmt.Fprintln(os.Stderr, "sbx-projects: details in", path)
		}
		os.Exit(1)
	}
	slog.Info("exiting")
}

func run(dbPath, sbxBin string, demo bool, logPath string) error {
	st, be, err := openBackend(dbPath, sbxBin, demo)
	if err != nil {
		return err
	}
	defer st.Close()

	start := ui.DefaultProjectPath()
	if demo {
		start = demoStartPath
	}
	var logs func() []applog.Entry
	if logPath != "" {
		logs = applog.Recent
	}
	// The assistant's tools are the API's, served to no one else here.
	ctx, cancel := context.WithCancel(context.Background())
	mon, err := api.NewMonitor(&core.Service{Backend: be, Store: st, Demo: demo})
	if err != nil {
		cancel()
		return err
	}
	tools := newLazyTools(ctx, mon)
	chat, err := newAssistant(st, be, tools, dbPath, demo, true)
	if err != nil {
		cancel()
		return err
	}
	done := make(chan struct{})
	go func() { chat.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	m, err := ui.New(ui.Options{Backend: be, Chat: chat, Store: st, Mock: demo, StartPath: start, HostCPUs: runtime.NumCPU(), HostMemMiB: hostMemMiB(), LogPath: logPath, Logs: logs})
	if err != nil {
		return err
	}
	_, err = tea.NewProgram(m).Run()
	return err
}

// newAssistant sets up the chat that the TUI and the API share through the
// database. guest is set in the TUI, which leaves running it to an API
// server when there is one.
func newAssistant(st *store.Store, be sbx.Backend, tools assistant.Toolbox, dbPath string, demo, guest bool) (*assistant.Service, error) {
	o := assistant.Options{Store: st, Backend: be, Tools: tools}
	if !demo {
		o.LockPath = filepath.Join(filepath.Dir(dbPath), "assistant.lock")
		if guest {
			o.Patience, o.IdleAfter = 1500*time.Millisecond, time.Minute
		}
	}
	return assistant.New(o)
}

// lazyTools starts watching sandboxes for the assistant once it first uses
// a tool, as the TUI already watches them for itself.
type lazyTools struct {
	assistant.Toolbox
	start func()
}

func newLazyTools(ctx context.Context, mon *api.Monitor) *lazyTools {
	return &lazyTools{api.NewToolbox(&api.Server{Monitor: mon}), sync.OnceFunc(func() {
		mon.List(ctx)
		go mon.Run(ctx)
	})}
}

func (t *lazyTools) Call(ctx context.Context, name string, args json.RawMessage, h assistant.Host) (string, error) {
	t.start()
	return t.Toolbox.Call(ctx, name, args, h)
}

// openBackend opens the store and sbx, or demo data in memory.
func openBackend(dbPath, sbxBin string, demo bool) (*store.Store, sbx.Backend, error) {
	if demo {
		dbPath = ":memory:"
	}
	st, err := store.Open(dbPath)
	if err != nil {
		return nil, nil, err
	}
	if demo {
		return st, seedDemo(st), nil
	}
	cli := sbx.NewCLI(sbxBin)
	if err := cli.Check(); err != nil {
		st.Close()
		return nil, nil, fmt.Errorf("%w; install the sbx CLI or pass --sbx", err)
	}
	ps, err := st.Projects()
	if err != nil {
		st.Close()
		return nil, nil, err
	}
	if len(ps) == 0 {
		if p := ui.DefaultProjectPath(); p != "" {
			addIfRepo(st, p)
		}
	}
	return st, cli, nil
}

// addIfRepo seeds the first project from the working directory so a fresh
// install opens on something useful.
func addIfRepo(st *store.Store, path string) {
	p, err := core.InspectRepo(path)
	if err != nil {
		return
	}
	if _, err := st.AddProject(p); err != nil {
		slog.Warn("add the first project", "path", p.Path, "err", err)
	}
}

func hostMemMiB() int64 {
	switch runtime.GOOS {
	case "darwin":
		out, err := exec.Command("sysctl", "-n", "hw.memsize").Output()
		if err != nil {
			return 0
		}
		n, _ := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
		return n / (1 << 20)
	case "linux":
		b, err := os.ReadFile("/proc/meminfo")
		if err != nil {
			return 0
		}
		for _, l := range strings.Split(string(b), "\n") {
			if f := strings.Fields(l); len(f) >= 2 && f[0] == "MemTotal:" {
				kb, _ := strconv.ParseInt(f[1], 10, 64)
				return kb / 1024
			}
		}
	}
	return 0
}
