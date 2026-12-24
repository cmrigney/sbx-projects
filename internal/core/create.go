package core

import (
	"context"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cmrigney/sbx-projects/internal/agent"
	"github.com/cmrigney/sbx-projects/internal/sbx"
	"github.com/cmrigney/sbx-projects/internal/store"
)

// CreateRequest is what the New sandbox form asks for.
type CreateRequest struct {
	Agent string
	// Source is "branch", "pr" or "repo" (the project's one shared sandbox).
	Source string
	// Value is the branch name or the PR number or URL.
	Value string
	// Task is the agent's first instruction, and the sandbox's title.
	Task  string
	Clone bool
	Kits  []string
	// Model is the agent's --model; empty keeps its default.
	Model string
	// Effort is the agent's reasoning level; empty keeps its default. A
	// level the model doesn't offer is dropped.
	Effort string
	// RememberEffort makes Effort the project's pick for its next sandbox
	// with the agent. A client that doesn't offer the choice leaves it
	// unset, so its sandboxes don't reset the pick to Default.
	RememberEffort bool
	// MCPs are passed to sbx run as --static-mcp.
	MCPs []string
	// RememberMCPs makes MCPs the project's pick for its next sandbox.
	RememberMCPs bool
	// Files on the host are copied into FilesDir in the sandbox before the
	// agent starts, and the task names them there.
	Files    []string
	FilesDir string
}

// Create records a new sandbox and returns the steps that make it: sbx
// run, then the branch in a private clone, then the agent. taken reports
// sandbox names already in use besides those on record. p is updated with what the project
// remembers for next time.
func (s *Service) Create(p *store.Project, r CreateRequest, taken func(string) bool) (*store.Sandbox, []Step, error) {
	recs, err := s.Store.Sandboxes()
	if err != nil {
		return nil, nil, err
	}
	used := map[string]bool{}
	for _, sb := range recs {
		used[sb.Name] = true
	}
	name := uniqueName(SandboxName(r.Agent, p.Name, r.Source, r.Value), func(n string) bool {
		return used[n] || (taken != nil && taken(n))
	})
	branch := strings.TrimSpace(r.Value)
	title := strings.TrimSpace(r.Task)
	switch {
	case r.Source == "repo":
		branch, title = "", "Working sandbox for "+p.Name
	case title == "" && r.Source == "pr":
		title = "Review PR " + branch
	case title == "":
		title = branch
	}
	rec := &store.Sandbox{Name: name, ProjectID: p.ID, Title: title, Branch: branch, Agent: r.Agent, Clone: r.Clone,
		Kits: r.Kits, MCPs: r.MCPs, Source: r.Source, CreatedAt: time.Now()}
	switch r.Agent {
	case "claude":
		rec.ClaudeModel = r.Model
		if r.Model != p.ClaudeModel {
			p.ClaudeModel = r.Model
			warn(s.Store.SetClaudeModel(p.ID, r.Model), "remember the Claude model", "project", p.Name)
		}
		rec.ClaudeEffort = FitEffort(r.Agent, r.Model, r.Effort)
		if r.RememberEffort && rec.ClaudeEffort != p.ClaudeEffort {
			p.ClaudeEffort = rec.ClaudeEffort
			warn(s.Store.SetClaudeEffort(p.ID, rec.ClaudeEffort), "remember the Claude reasoning level", "project", p.Name)
		}
	case "codex":
		rec.CodexModel = r.Model
		if r.Model != p.CodexModel {
			p.CodexModel = r.Model
			warn(s.Store.SetCodexModel(p.ID, r.Model), "remember the Codex model", "project", p.Name)
		}
		rec.CodexEffort = FitEffort(r.Agent, r.Model, r.Effort)
		if r.RememberEffort && rec.CodexEffort != p.CodexEffort {
			p.CodexEffort = rec.CodexEffort
			warn(s.Store.SetCodexEffort(p.ID, rec.CodexEffort), "remember the Codex reasoning level", "project", p.Name)
		}
	}
	if r.RememberMCPs && !slices.Equal(r.MCPs, p.MCPs) {
		p.MCPs = r.MCPs
		warn(s.Store.SetMCPs(p.ID, r.MCPs), "remember the MCP servers", "project", p.Name)
	}
	if err := s.Store.UpsertSandbox(*rec); err != nil {
		return nil, nil, err
	}
	if p.Layout == store.LayoutRepo && r.Clone {
		p.Layout = store.LayoutFeature
		warn(s.Store.SetLayout(p.ID, p.Layout), "save the layout", "project", p.Name)
	}

	prompt := strings.TrimSpace(r.Task)
	if r.Source == "pr" && prompt == "" {
		prompt = ReviewPrompt
	}
	var inside []string
	for _, f := range r.Files {
		inside = append(inside, path.Join(r.FilesDir, filepath.Base(f)))
	}
	prompt = AttachNote(prompt, inside)
	be, st := s.Backend, s.Store
	opts := sbx.CreateOptions{Name: name, Agent: r.Agent, Path: p.Path, Clone: r.Clone, Kits: r.Kits, MCPs: r.MCPs}
	steps := []Step{{Busy: "Creating the sandbox", Verb: "Creating", Run: func(ctx context.Context) (string, error) {
		return "", be.Create(ctx, opts)
	}}}
	if r.Clone && (r.Source != "pr" || branch != "") {
		script := agent.GitSetupScript(r.Source, branch, p.DefaultBranch)
		busy := "Checking out " + branch
		if branch == "" {
			busy = "Checking out the default branch"
		}
		steps = append(steps, Step{Busy: busy, Verb: "Checking out a branch in",
			Run: func(ctx context.Context) (string, error) {
				out, err := be.Exec(ctx, name, script)
				if err != nil {
					return "", err
				}
				b := strings.TrimSpace(lastLine(out))
				if b != "" {
					warn(st.SetBranch(name, b), "save the branch", "sandbox", name)
				}
				return b, nil
			},
			Apply: func(b string) {
				if b != "" {
					rec.Branch = b
				}
			}})
	}
	if len(r.Files) > 0 {
		steps = append(steps, s.copyIn(name, r.FilesDir, r.Files))
	}
	steps = append(steps, s.StartAgent(rec, prompt, false))
	return rec, steps, nil
}
