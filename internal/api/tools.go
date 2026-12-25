package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/cmrigney/sbx-projects/internal/agent"
	"github.com/cmrigney/sbx-projects/internal/assistant"
	"github.com/cmrigney/sbx-projects/internal/core"
	"github.com/cmrigney/sbx-projects/internal/store"
)

// waitMax is the longest wait_for_sandboxes blocks, so the assistant gets a
// turn to say something now and then.
const waitMax = 4 * time.Minute

// maxCopyFiles is how many files copy_files takes at once.
const maxCopyFiles = 20

// maxToolText bounds what one tool puts in front of the assistant.
const maxToolText = 60_000

// Toolbox lets the assistant do what the apps can, through the same
// handlers and so the same checks. It leaves out what can lose work or
// reaches further than the user asked: removing sandboxes it didn't start and
// publishing to GitHub. The user has to agree before an agent is started in
// the project's own checkout.
type Toolbox struct{ s *Server }

func NewToolbox(s *Server) *Toolbox { return &Toolbox{s} }

func object(required []string, props map[string]any) map[string]any {
	return map[string]any{"type": "object", "properties": props, "required": append([]string{}, required...), "additionalProperties": false}
}

func text(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }

var toolList = func() []assistant.Tool {
	sandbox := text("The sandbox's name")
	files := map[string]any{"type": "array", "maxItems": maxUploadFiles, "description": "Files in your sandbox to give the agent, such as a mockup the user attached. It gets copies, and is told where they are.",
		"items": text("A file in your sandbox")}
	return []assistant.Tool{
		{Name: "list_projects", Label: "Look at your projects", Description: "Lists the user's projects, which are git repos on their Mac.", Schema: object(nil, map[string]any{})},
		{Name: "list_sandboxes", Label: "Look at your sandboxes", Description: "Lists sandboxes with what each one's agent is doing. state is stopped, starting, working, needsYou (it asked the user something), failed, ready (it finished its turn) or idle.",
			Schema: object(nil, map[string]any{"project": text("Only this project's, by name")})},
		{Name: "get_sandbox", Label: "Look at a sandbox", Description: "One sandbox's recent activity, changed files and commits.", Schema: object([]string{"sandbox"}, map[string]any{"sandbox": sandbox})},
		{Name: "get_reply", Label: "Read an agent's reply", Description: "The last reply of a sandbox's agent, in full.", Schema: object([]string{"sandbox"}, map[string]any{"sandbox": sandbox})},
		{Name: "get_diff", Label: "Read a diff", Description: "The changes a sandbox's agent has made, against its base branch.", Schema: object([]string{"sandbox"}, map[string]any{"sandbox": sandbox})},
		{Name: "create_project", Label: "Create a project", Description: "Makes a new project on the user's Mac: an empty git repo, or a clone of a repo.",
			Schema: object([]string{"name"}, map[string]any{"name": text("The project's folder name"), "clone_url": text("A git URL to clone instead of starting empty")})},
		{Name: "start_sandbox", Label: "Start a sandbox", Description: "Starts a new sandbox on a project, with a coding agent working on a task in its own private clone and branch, unless in_working_directory is set. Returns at once; the agent works on its own.",
			Schema: object([]string{"project", "task"}, map[string]any{
				"project": text("The project's name"),
				"task":    text("What the agent should do. It sees nothing of this chat, so say everything it needs."),
				"branch":  text("The branch to work on, such as feat/health-check. Give each sandbox its own. With in_working_directory, leave it out: the agent works on the branch checked out there, and any other is refused."),
				"in_working_directory": map[string]any{"type": "boolean", "description": "Work directly in the project's folder on the user's Mac instead of a private clone. Only when the user asks for it: the agent then edits their real files, alongside work they haven't committed, and shares them with everything else that uses the folder. " +
					"The app asks the user to confirm, so call this without asking them yourself. It never switches branches there, so don't have the agent do so, or stash or discard anything, unless the user asked for that."},
				"mcp_servers": map[string]any{"type": "array", "description": "MCP servers to give the agent, by their names in list_mcp_servers. It gets these and no others, and that can't be changed later. They can reach the user's Mac and accounts, so name only ones the user asked for or the task clearly needs, and tell the user which you gave. " +
					"Left out, it starts with none, and can look for registered servers and add them itself.",
					"items": text("A server's name")},
				"files": files,
				"agent": map[string]any{"type": "string", "enum": []string{"claude", "codex"}, "description": "The coding agent; claude unless the user asks for another"},
			})},
		{Name: "list_mcp_servers", Label: "Look at your MCP servers", Description: "Lists the MCP servers registered on the user's Mac, which start_sandbox can give a new sandbox. One that isn't ready can't be used until the user has run its nextStep on their Mac.",
			Schema: object(nil, map[string]any{})},
		{Name: "send_message", Label: "Message an agent", Description: "Sends a message to a sandbox's agent, starting the sandbox if it is stopped.",
			Schema: object([]string{"sandbox", "text"}, map[string]any{"sandbox": sandbox, "text": text("The message"), "files": files})},
		{Name: "wait_for_sandboxes", Label: "Wait for agents", Description: "Waits until any of the sandboxes' agents stops working, for up to 4 minutes, and returns how they all stand. Call it again to keep waiting.",
			Schema: object([]string{"sandboxes"}, map[string]any{"sandboxes": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1}})},
		{Name: "copy_files", Label: "Copy files from a sandbox", Description: "Copies files from a sandbox into yours and returns where they are, such as the screenshots an agent took: get_reply lists them under images. Show those with show_images. The sandbox must be running. Files up to 20 MB each; copying one again replaces your copy.",
			Schema: object([]string{"sandbox", "paths"}, map[string]any{"sandbox": sandbox, "paths": map[string]any{"type": "array", "minItems": 1, "maxItems": maxCopyFiles,
				"items": text("A file in that sandbox. A relative path is taken from its workspace")}})},
		{Name: assistant.ShowImages, Label: "Show pictures", Description: "Shows the user images from your sandbox in the chat, in this order, such as screenshots you took. PNG, JPEG and GIF. The chat keeps its own copy.",
			Schema: object([]string{"images"}, map[string]any{"images": map[string]any{"type": "array", "minItems": 1, "maxItems": assistant.MaxImages,
				"items": object([]string{"path", "caption"}, map[string]any{"path": text("The file in your sandbox"), "caption": text("A few words that say what it shows")})}})},
		{Name: "open_draft_pr", Label: "Open a draft PR", Description: "Asks a sandbox's agent to push its branch and open a draft pull request. Only for sandboxes on a private clone. The app asks the user to confirm, so call this without asking them yourself.",
			Schema: object([]string{"sandbox"}, map[string]any{"sandbox": sandbox})},
		{Name: "remove_sandboxes", Label: "Remove sandboxes", Description: "Deletes sandboxes you started. A private clone goes too, with any commits that weren't pushed; one started in the working directory leaves the user's folder as it is. The app asks the user to confirm once for the whole list, so call this without asking them yourself.",
			Schema: object([]string{"sandboxes"}, map[string]any{"sandboxes": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1}})},
		{Name: "open_port", Label: "Open a port", Description: "Makes a server running in a sandbox you started reachable from yours, and returns its URL. The server must listen on 0.0.0.0. A dev server may also need host.docker.internal among its allowed hosts.",
			Schema: object([]string{"sandbox", "port"}, map[string]any{"sandbox": sandbox, "port": map[string]any{"type": "integer", "description": "The port in the sandbox"}})},
		{Name: "close_port", Label: "Close a port", Description: "Undoes open_port. A port the user published stays published.",
			Schema: object([]string{"sandbox", "port"}, map[string]any{"sandbox": sandbox, "port": map[string]any{"type": "integer", "description": "The port in the sandbox"}})},
	}
}()

func (t *Toolbox) Tools() []assistant.Tool { return toolList }

type toolArgs struct {
	Project   string   `json:"project"`
	Sandbox   string   `json:"sandbox"`
	Sandboxes []string `json:"sandboxes"`
	Name      string   `json:"name"`
	CloneURL  string   `json:"clone_url"`
	Task      string   `json:"task"`
	Text      string   `json:"text"`
	Branch    string   `json:"branch"`
	InPlace   bool     `json:"in_working_directory"`
	MCPs      []string `json:"mcp_servers"`
	Agent     string   `json:"agent"`
	Port      int      `json:"port"`
	Paths     []string `json:"paths"`
	Files     []string `json:"files"`
	Images    []struct {
		Path    string `json:"path"`
		Caption string `json:"caption"`
	} `json:"images"`
}

func (t *Toolbox) Call(ctx context.Context, name string, raw json.RawMessage, h assistant.Host) (string, error) {
	var a toolArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", fmt.Errorf("The arguments aren't valid: %w", err)
	}
	box := "/v1/sandboxes/" + url.PathEscape(a.Sandbox)
	switch name {
	case "list_projects":
		return t.get(ctx, "/v1/projects")
	case "list_sandboxes":
		return t.sandboxes(ctx, a.Project)
	case "get_sandbox":
		h.Card(a.Sandbox)
		return t.get(ctx, box)
	case "get_reply":
		h.Card(a.Sandbox)
		return t.get(ctx, box+"/reply")
	case "get_diff":
		h.Card(a.Sandbox)
		return t.get(ctx, box+"/diff")
	case "create_project":
		return t.post(ctx, "/v1/projects", NewProjectRequest{Name: a.Name, CloneURL: a.CloneURL})
	case "start_sandbox":
		return t.start(ctx, a, h)
	case "list_mcp_servers":
		list, err := t.mcpServers(ctx)
		if err != nil {
			return "", err
		}
		b, err := json.Marshal(list)
		return shorten(string(b)), err
	case "send_message":
		h.Card(a.Sandbox)
		ctx, err := t.withFiles(ctx, a.Files)
		if err != nil {
			return "", err
		}
		return t.post(ctx, box+"/messages", map[string]string{"text": a.Text})
	case "wait_for_sandboxes":
		return t.wait(ctx, a.Sandboxes)
	case "open_draft_pr":
		h.Card(a.Sandbox)
		var v SandboxView
		if err := t.call(ctx, "GET", box, nil, &v); err != nil {
			return "", err
		}
		if !v.Clone {
			return "", fmt.Errorf("%s works directly in the project's folder, and pull requests are opened from sandboxes on a private clone", a.Sandbox)
		}
		if !h.Confirm(ctx, fmt.Sprintf("Push %s from %s and open a draft PR on GitHub?", orThis(v.Branch), a.Sandbox), "Open draft PR") {
			return "", errors.New("Declined by the user")
		}
		return t.post(ctx, box+"/pr", nil)
	case "copy_files":
		h.Card(a.Sandbox)
		return t.copyFiles(ctx, a.Sandbox, a.Paths)
	case assistant.ShowImages:
		return t.show(ctx, a, h)
	case "remove_sandboxes":
		return t.remove(ctx, a.Sandboxes, h)
	case "open_port":
		return t.openPort(ctx, a, h)
	case "close_port":
		return t.closePort(ctx, a, h)
	}
	return "", fmt.Errorf("There's no tool called %s", name)
}

func orThis(branch string) string {
	if branch == "" {
		return "the branch"
	}
	return branch
}

// answer collects a handler's response.
type answer struct {
	header http.Header
	status int
	bytes.Buffer
}

func (w *answer) Header() http.Header    { return w.header }
func (w *answer) WriteHeader(status int) { w.status = status }

// call makes a request to the API's own handlers and decodes the answer.
func (t *Toolbox) call(ctx context.Context, method, path string, body, out any) error {
	var b []byte
	if body != nil {
		var err error
		if b, err = json.Marshal(body); err != nil {
			return err
		}
	}
	r, err := http.NewRequestWithContext(ctx, method, path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	w := &answer{header: http.Header{}, status: http.StatusOK}
	t.s.local().ServeHTTP(w, r)
	if w.status >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(w.Bytes(), &e) != nil || e.Error == "" {
			e.Error = http.StatusText(w.status)
		}
		return errors.New(e.Error)
	}
	if raw, ok := out.(*json.RawMessage); ok {
		*raw = bytes.TrimSpace(w.Bytes())
		return nil
	}
	return json.Unmarshal(w.Bytes(), out)
}

func (t *Toolbox) get(ctx context.Context, path string) (string, error) {
	var out json.RawMessage
	err := t.call(ctx, "GET", path, nil, &out)
	return shorten(string(out)), err
}

func (t *Toolbox) post(ctx context.Context, path string, body any) (string, error) {
	var out json.RawMessage
	err := t.call(ctx, "POST", path, body, &out)
	return shorten(string(out)), err
}

func shorten(s string) string {
	if len(s) <= maxToolText {
		return s
	}
	cut := maxToolText
	for cut > 0 && !utf8Start(s[cut]) {
		cut--
	}
	return s[:cut] + "\n[Cut short: the rest is too long to show here.]"
}

func (t *Toolbox) project(name string) (store.Project, error) {
	m := t.s.Monitor
	m.mu.Lock()
	defer m.mu.Unlock()
	var names []string
	for _, p := range m.projects {
		if strings.EqualFold(p.Name, strings.TrimSpace(name)) {
			return p, nil
		}
		names = append(names, p.Name)
	}
	if len(names) == 0 {
		return store.Project{}, errors.New("There are no projects yet. create_project makes one")
	}
	return store.Project{}, fmt.Errorf("There's no project called %q. The projects are %s", name, strings.Join(names, ", "))
}

func (t *Toolbox) views() map[string]SandboxView {
	m := t.s.Monitor
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]SandboxView{}
	for _, v := range m.views() {
		out[v.Name] = v
	}
	return out
}

func (t *Toolbox) sandboxes(ctx context.Context, project string) (string, error) {
	if project == "" {
		return t.get(ctx, "/v1/sandboxes")
	}
	p, err := t.project(project)
	if err != nil {
		return "", err
	}
	var all, out []SandboxView
	if err := t.call(ctx, "GET", "/v1/sandboxes", nil, &all); err != nil {
		return "", err
	}
	for _, v := range all {
		if v.ProjectID == p.ID {
			out = append(out, v)
		}
	}
	b, err := json.Marshal(orEmptyViews(out))
	return shorten(string(b)), err
}

func orEmptyViews(v []SandboxView) []SandboxView {
	if v == nil {
		return []SandboxView{}
	}
	return v
}

func (t *Toolbox) start(ctx context.Context, a toolArgs, h assistant.Host) (string, error) {
	if strings.TrimSpace(a.Task) == "" {
		return "", errors.New("Give the agent a task")
	}
	p, err := t.project(a.Project)
	if err != nil {
		return "", err
	}
	if err := t.room(h); err != nil {
		return "", err
	}
	mcps, err := t.pickMCPs(ctx, a.MCPs)
	if err != nil {
		return "", err
	}
	a.Branch = strings.TrimSpace(a.Branch)
	if a.InPlace {
		if err := t.confirmInPlace(ctx, p, a.Branch, h); err != nil {
			return "", err
		}
	}
	if a.Agent == "" {
		a.Agent = "claude"
	}
	req := CreateRequest{ProjectID: p.ID, Agent: a.Agent, Source: "branch", Value: a.Branch, Task: a.Task, Clone: !a.InPlace, Kits: p.Kits, MCPs: mcps}
	// As the New sandbox form does, start with the picks remembered for
	// the project.
	switch a.Agent {
	case "claude":
		req.Model = p.ClaudeModel
	case "codex":
		req.Model = p.CodexModel
	}
	if ctx, err = t.withFiles(ctx, a.Files); err != nil {
		return "", err
	}
	ctx = context.WithValue(ctx, keepMCPsKey{}, true)
	var v SandboxView
	if err := t.call(ctx, "POST", "/v1/sandboxes", req, &v); err != nil {
		return "", err
	}
	h.AddStarted(v.Name, v.CreatedAt)
	h.Card(v.Name)
	b, err := json.Marshal(v)
	return string(b), err
}

// mcpServers are the servers registered on the Mac.
func (t *Toolbox) mcpServers(ctx context.Context) ([]MCPServerView, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	list, err := t.s.Monitor.svc.Backend.MCPServers(ctx)
	if err != nil {
		return nil, fmt.Errorf("Could not list the MCP servers: %w", err)
	}
	out := []MCPServerView{}
	for _, ms := range list {
		out = append(out, mcpServerView(ms))
	}
	return out, nil
}

// pickMCPs checks the servers named for a new sandbox. As in the New sandbox
// form, only registered ones that are ready can be picked.
func (t *Toolbox) pickMCPs(ctx context.Context, names []string) ([]string, error) {
	if len(names) == 0 {
		return nil, nil
	}
	list, err := t.mcpServers(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w. Nothing was started", err)
	}
	var ready, picked []string
	for _, ms := range list {
		if ms.Ready {
			ready = append(ready, ms.Name)
		}
	}
	valid := "None are ready to use"
	if len(ready) > 0 {
		valid = "The ones ready to use are " + strings.Join(ready, ", ")
	}
	for _, n := range names {
		n = strings.TrimSpace(n)
		i := slices.IndexFunc(list, func(ms MCPServerView) bool { return ms.Name == n })
		switch {
		case i < 0:
			return nil, fmt.Errorf("There's no MCP server called %q on the user's Mac. %s. The user can register another with sbx mcp add. Nothing was started", n, valid)
		case !list[i].Ready:
			fix := "The user has to fix that on their Mac first"
			if next := list[i].NextStep; next != "" {
				fix = "The user has to run this on their Mac first: " + next
			}
			return nil, fmt.Errorf("The MCP server %s can't be used yet (%s). %s. Nothing was started", n, cmp.Or(strings.ReplaceAll(list[i].Status, "-", " "), "not ready"), fix)
		case !slices.Contains(picked, n):
			picked = append(picked, n)
		}
	}
	return picked, nil
}

// room refuses another sandbox once the user's limit are running.
func (t *Toolbox) room(h assistant.Host) error {
	running := 0
	for _, v := range t.own(h) {
		if v.Running || v.Busy {
			running++
		}
	}
	if limit := h.Limit(); running >= limit {
		return fmt.Errorf("%d of the sandboxes you started are running, which is the most the user allows. Wait for some to be stopped, or ask the user to raise the limit in the assistant's settings", limit)
	}
	return nil
}

// confirmInPlace has the user agree to an agent working in the project's own
// folder. As when they start one there themselves, it works on whatever is
// checked out, so a request for another branch is refused: switching could
// disturb their work.
func (t *Toolbox) confirmInPlace(ctx context.Context, p store.Project, branch string, h assistant.Host) error {
	svc := t.s.Monitor.svc
	current, err := svc.CurrentBranch(p)
	if err != nil {
		return err
	}
	on := "on branch " + current
	if current == "" {
		on = "with no branch checked out"
	}
	if branch != "" && branch != current {
		return fmt.Errorf("The project's folder is %s, and the app doesn't switch branches there. Leave branch out to work on what is checked out, start a private clone for %s, or ask the user to switch first", on, branch)
	}
	if !h.Confirm(ctx, fmt.Sprintf("Start an agent directly in your project folder %s, %s? It will edit your real files there, alongside anything you haven't committed.", p.Path, on), "Start there") {
		return errors.New("Declined by the user")
	}
	// The answer can take a while, so look again.
	if now, err := svc.CurrentBranch(p); err != nil {
		return err
	} else if now != current {
		return fmt.Errorf("Another branch was checked out in %s while the user was asked. Nothing was started", p.Path)
	}
	return t.room(h)
}

// withFiles reads files out of the assistant's own sandbox to go with the
// request made with the context it returns, which deletes the host's copy.
func (t *Toolbox) withFiles(ctx context.Context, paths []string) (context.Context, error) {
	if len(paths) == 0 {
		return ctx, nil
	}
	if len(paths) > maxUploadFiles {
		return nil, fmt.Errorf("Give an agent at most %d files at once", maxUploadFiles)
	}
	dir, err := os.MkdirTemp("", "sbx-projects-upload-")
	if err != nil {
		return nil, err
	}
	up := &upload{dir: dir, id: uploadID()}
	taken, total := map[string]bool{}, int64(0)
	for _, p := range paths {
		p, data, err := t.readOwn(ctx, p)
		if total += int64(len(data)); err == nil && total > maxUpload {
			err = fmt.Errorf("The files are over %d MB together", maxUpload>>20)
		}
		if err == nil {
			f := filepath.Join(dir, uniqueName(safeName(p), taken))
			up.files = append(up.files, f)
			err = saveFile(f, bytes.NewReader(data))
		}
		if err != nil {
			up.remove()
			return nil, fmt.Errorf("%w. Nothing was sent", err)
		}
	}
	return context.WithValue(ctx, uploadKey{}, up), nil
}

// readOwn reads a file in the assistant's own sandbox, and returns its whole
// path there.
func (t *Toolbox) readOwn(ctx context.Context, p string) (string, []byte, error) {
	p = strings.TrimPrefix(p, "file://")
	if !path.IsAbs(p) && !strings.HasPrefix(p, "~/") {
		p = path.Join(assistant.Workspace, p)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	out, err := t.s.Monitor.svc.Backend.Exec(ctx, assistant.SandboxName, agent.ImageScript(p, ""))
	var f agent.Image
	if err == nil {
		f, err = agent.ParseImage(out)
	}
	switch {
	case errors.Is(err, agent.ErrNoImage):
		return p, nil, fmt.Errorf("There is no file %s in your sandbox", p)
	case errors.Is(err, agent.ErrLargeImage):
		return p, nil, fmt.Errorf("%s is over %d MB, which is too large", p, agent.MaxImage>>20)
	case err != nil:
		return p, nil, fmt.Errorf("Could not read %s: %w", p, err)
	}
	return p, f.Data, nil
}

// copyFiles copies files out of a sandbox into the assistant's own, all of
// them or none. Both ends are paths inside sandboxes: on the Mac the bytes
// only pass through a temporary folder.
func (t *Toolbox) copyFiles(ctx context.Context, name string, paths []string) (string, error) {
	if n := len(paths); n < 1 || n > maxCopyFiles {
		return "", fmt.Errorf("Name from 1 to %d files", maxCopyFiles)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	tmp, err := os.MkdirTemp("", "sbx-projects-copy-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	dsts := make([]string, len(paths))
	for i, p := range paths {
		p = strings.TrimPrefix(p, "file://")
		if p == "" || strings.ContainsFunc(p, unicode.IsControl) {
			return "", fmt.Errorf("%q isn't a path. Nothing was copied", p)
		}
		data, err := t.readFile(ctx, name, p)
		if err != nil {
			return "", fmt.Errorf("%w. Nothing was copied", err)
		}
		if err := saveFile(filepath.Join(tmp, strconv.Itoa(i)), bytes.NewReader(data)); err != nil {
			return "", err
		}
		// Kept under its whole path, so files with the same name stay apart.
		if rest, ok := strings.CutPrefix(p, "~/"); ok {
			p = "home/" + rest
		}
		dsts[i] = path.Join(assistant.Workspace, "from", name, path.Clean("/"+p))
	}
	be := t.s.Monitor.svc.Backend
	out := []map[string]string{}
	for i, dst := range dsts {
		dir := base64.StdEncoding.EncodeToString([]byte(path.Dir(dst)))
		if _, err := be.Exec(ctx, assistant.SandboxName, `mkdir -p -- "$(printf '%s' '`+dir+`' | base64 -d)"`); err != nil {
			return "", fmt.Errorf("Could not make a folder for %s: %w", paths[i], err)
		}
		if err := be.CopyIn(ctx, assistant.SandboxName, filepath.Join(tmp, strconv.Itoa(i)), dst); err != nil {
			return "", fmt.Errorf("Could not copy %s: %w", paths[i], err)
		}
		out = append(out, map[string]string{"from": paths[i], "to": dst})
	}
	b, err := json.Marshal(map[string]any{"copied": out})
	return string(b), err
}

// readFile reads a file in a project's sandbox, as the apps read a reply's
// images: only while it runs, and never holding up a stop.
func (t *Toolbox) readFile(ctx context.Context, name, p string) ([]byte, error) {
	m := t.s.Monitor
	m.mu.Lock()
	it, ok := m.lookup(name)
	if !ok {
		m.mu.Unlock()
		return nil, fmt.Errorf("There's no sandbox called %s", name)
	}
	read, err := m.svc.ReadImage(it.rec, it.running(), p, "")
	if err != nil {
		m.mu.Unlock()
		if errors.Is(err, core.ErrNeedsStart) {
			err = fmt.Errorf("%s is stopped, and its files can only be read while it runs. Ask the user to resume it", name)
		}
		return nil, err
	}
	ctx, done, err := m.startRead(ctx, name)
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	defer done()
	f, err := read(ctx)
	switch {
	case errors.Is(err, agent.ErrNoImage):
		return nil, fmt.Errorf("There is no file %s in %s", p, name)
	case errors.Is(err, agent.ErrLargeImage):
		return nil, fmt.Errorf("%s is over %d MB, which is too large to copy", p, agent.MaxImage>>20)
	case err != nil:
		return nil, fmt.Errorf("Could not read %s: %w", p, err)
	}
	return f.Data, nil
}

// show copies images out of the assistant's own sandbox into the chat. Only
// that sandbox is read, never the Mac.
func (t *Toolbox) show(ctx context.Context, a toolArgs, h assistant.Host) (string, error) {
	if n := len(a.Images); n < 1 || n > assistant.MaxImages {
		return "", fmt.Errorf("Name from 1 to %d images", assistant.MaxImages)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var pics []assistant.Picture
	for _, im := range a.Images {
		p, data, err := t.readOwn(ctx, im.Path)
		if err != nil {
			return "", fmt.Errorf("%w. Nothing was shown", err)
		}
		pics = append(pics, assistant.Picture{Name: p, Caption: im.Caption, Data: data})
	}
	if err := h.Show(ctx, pics); err != nil {
		return "", err
	}
	return `{"ok":true}`, nil
}

// own are the sandboxes the assistant started that are still there. One
// made since under the same name isn't among them.
func (t *Toolbox) own(h assistant.Host) map[string]SandboxView {
	started, views := h.Started(), t.views()
	for name, v := range views {
		if created, ok := started[name]; !ok || created != v.CreatedAt {
			delete(views, name)
		}
	}
	return views
}

// remove deletes sandboxes the assistant started, after one question for
// all of them.
func (t *Toolbox) remove(ctx context.Context, names []string, h assistant.Host) (string, error) {
	slices.Sort(names)
	names = slices.Compact(names)
	if len(names) == 0 {
		return "", errors.New("Name the sandboxes to remove")
	}
	before := t.own(h)
	for _, n := range names {
		if _, ok := before[n]; !ok {
			return "", fmt.Errorf("You can only remove sandboxes you started, and %s isn't one. Nothing was removed", n)
		}
	}
	q, yes := "Remove "+names[0]+"?", "Remove"
	if len(names) > 1 {
		q, yes = fmt.Sprintf("Remove %d sandboxes: %s?", len(names), strings.Join(names, ", ")), "Remove all"
	}
	clones := 0
	for _, n := range names {
		if before[n].Clone {
			clones++
		}
	}
	lost := "Commits that weren't pushed are lost."
	switch clones {
	case len(names):
	case 0:
		lost = "Your project folder and the changes in it stay."
	default:
		lost = "Commits in private clones that weren't pushed are lost. Your project folders and the changes in them stay."
	}
	if !h.Confirm(ctx, q+" "+lost, yes) {
		return "", errors.New("Declined by the user")
	}
	var removed, failed []string
	for _, n := range names {
		// The answer can take a while, so look again.
		v, ok := t.own(h)[n]
		if !ok || v.CreatedAt != before[n].CreatedAt {
			failed = append(failed, n+": it was removed or replaced in the meantime")
			continue
		}
		if err := t.settle(ctx, "DELETE", n, "", nil); err != nil {
			failed = append(failed, n+": "+err.Error())
			continue
		}
		h.RemoveStarted(n)
		removed = append(removed, n)
	}
	if len(failed) > 0 {
		return "", fmt.Errorf("Removed %d of %d. Not removed: %s", len(removed), len(names), strings.Join(failed, "; "))
	}
	b, err := json.Marshal(map[string][]string{"removed": removed})
	return string(b), err
}

// wait returns once an agent isn't working, or after waitMax.
func (t *Toolbox) wait(ctx context.Context, names []string) (string, error) {
	views := t.views()
	for _, n := range names {
		if _, ok := views[n]; !ok {
			return "", fmt.Errorf("There's no sandbox called %s", n)
		}
	}
	deadline := time.After(waitMax)
	tick := time.NewTicker(listEvery)
	defer tick.Stop()
	// A sandbox can look idle for a moment between one step and the next,
	// so it has to hold still for two looks in a row.
	still := 0
	for timeUp := false; ; {
		out, settled := []SandboxView{}, false
		views = t.views()
		for _, n := range names {
			v, ok := views[n]
			if ok {
				out = append(out, v)
			}
			if !ok || v.State != "working" && v.State != "starting" {
				settled = true
			}
		}
		if settled {
			still++
		} else {
			still = 0
		}
		if still >= 2 || timeUp {
			b, err := json.Marshal(out)
			return shorten(string(b)), err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-deadline:
			timeUp = true
		case <-tick.C:
		}
	}
}

// openPort publishes the port on this machine only, and lets the
// assistant's sandbox, and no other, reach it.
func (t *Toolbox) openPort(ctx context.Context, a toolArgs, h assistant.Host) (string, error) {
	v, ok := t.own(h)[a.Sandbox]
	if !ok {
		return "", errors.New("You can only open ports of sandboxes you started")
	}
	h.Card(a.Sandbox)
	if !v.Running {
		return "", fmt.Errorf("%s is stopped, so nothing listens there", a.Sandbox)
	}
	svc := t.s.Monitor.svc
	reach := func(host int) string {
		return fmt.Sprintf(`{"url":"http://host.docker.internal:%d"}`, host)
	}
	for _, p := range v.Ports {
		// What it is allowed to reach is localhost, where a port published
		// on another address could be something else.
		if p.SandboxPort == a.Port && core.TCP(p.port()) && onLocalhost(p.HostIP) {
			if err := svc.GrantPort(ctx, a.Sandbox, p.port(), false); err != nil {
				return "", err
			}
			return reach(p.HostPort), nil
		}
	}
	// Variations of one app all use the same port, so each gets a free one.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	p := PortView{HostIP: "127.0.0.1", HostPort: l.Addr().(*net.TCPAddr).Port, SandboxPort: a.Port}
	l.Close()
	if err := t.settle(ctx, "POST", a.Sandbox, "/ports", p); err != nil {
		return "", err
	}
	if err := svc.GrantPort(ctx, a.Sandbox, p.port(), true); err != nil {
		return "", err
	}
	return reach(p.HostPort), nil
}

// onLocalhost says whether a port published on ip is reached at localhost.
func onLocalhost(ip string) bool {
	p := net.ParseIP(ip)
	return ip == "" || p != nil && (p.IsLoopback() || p.IsUnspecified())
}

// closePort undoes openPort: a port the user published stays published, and
// only the assistant's access to it ends.
func (t *Toolbox) closePort(ctx context.Context, a toolArgs, h assistant.Host) (string, error) {
	v, ok := t.own(h)[a.Sandbox]
	if !ok {
		return "", errors.New("You can only close ports of sandboxes you started")
	}
	svc := t.s.Monitor.svc
	grants, err := svc.Store.AssistantPorts()
	if err != nil {
		return "", err
	}
	out := ""
	for _, g := range grants {
		if g.Sandbox != a.Sandbox || g.SandboxPort != a.Port {
			continue
		}
		if err := svc.RevokePort(ctx, g); err != nil {
			return "", err
		}
		i := slices.IndexFunc(v.Ports, func(p PortView) bool {
			return p.HostPort == g.HostPort && p.SandboxPort == g.SandboxPort && core.TCP(p.port())
		})
		switch {
		case i >= 0 && g.Published:
			if err := t.settle(ctx, "POST", a.Sandbox, "/ports/unpublish", v.Ports[i]); err != nil {
				return "", err
			}
			out = cmp.Or(out, `{"ok":true}`)
			continue
		case i >= 0:
			out = `{"ok":true,"note":"The user published this port, so it is still published. You can't reach it anymore."}`
		default:
			out = cmp.Or(out, `{"ok":true}`)
		}
		if err := svc.Store.RemoveAssistantPort(g); err != nil {
			return "", err
		}
	}
	if out == "" {
		return "", fmt.Errorf("You have no port %d of %s open", a.Port, a.Sandbox)
	}
	return out, nil
}

// settle runs an action on a sandbox and waits for how it ends.
func (t *Toolbox) settle(ctx context.Context, method, name, path string, body any) error {
	events, cancel := t.s.Monitor.Subscribe()
	defer cancel()
	var v SandboxView
	if err := t.call(ctx, method, "/v1/sandboxes/"+url.PathEscape(name)+path, body, &v); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev, ok := <-events:
			if !ok {
				return errors.New("Lost track of the action; check the sandbox's ports")
			}
			if ev.Type == "action" && ev.Name == name {
				if !ev.OK {
					return errors.New(ev.Message)
				}
				return nil
			}
		}
	}
}
