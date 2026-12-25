package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/cmrigney/sbx-projects/internal/acp"
	"github.com/cmrigney/sbx-projects/internal/core"
	"github.com/cmrigney/sbx-projects/internal/sbx"
)

const (
	serverName = "sbx-projects"
	serverID   = "sbx-projects:assistant"
	toolPrefix = "mcp__" + serverName + "__"
	// mcpVersion is the only MCP revision that runs over ACP.
	mcpVersion = "2026-07-28"
)

// turn is one message being answered.
type turn struct {
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	// stopped is set when the user asked to stop. Guarded by Service.mu.
	stopped bool
}

// link is a live connection to the agent.
type link struct {
	s       *Service
	conn    *acp.Conn
	session string
}

// start begins a turn. Callers hold s.mu.
func (s *Service) start(c command) {
	ctx, cancel := context.WithCancel(context.Background())
	t := &turn{ctx: ctx, cancel: cancel, done: make(chan struct{})}
	s.turn = t
	s.s.Status, s.s.Detail = StatusStarting, "Waking up"
	if s.link != nil {
		s.s.Status, s.s.Detail = StatusWorking, ""
	}
	s.unsaved = true
	go s.run(t, c)
}

// run answers a message, then the next one waiting.
func (s *Service) run(t *turn, c command) {
	defer close(t.done)
	defer t.cancel()
	reason, err := s.prompt(t, c)
	c.Files.Remove()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.turn, s.idleAt = nil, time.Now()
	s.settle()
	clear(s.cards)
	s.unsaved = true
	if t.ctx.Err() != nil {
		// A new chat or closing takes it from here. Until then the status
		// stays busy, so a save in between can't show the turn as done.
		return
	}
	s.s.Status, s.s.Detail = StatusIdle, ""
	var ae *acp.Error
	switch {
	case t.stopped:
		s.add(Item{Kind: KindNotice, Text: "Stopped"})
	case errors.As(err, &ae) && ae.Code == acp.CodeAuthRequired:
		s.add(Item{Kind: KindError, SignIn: true,
			Text: "Claude isn't signed in inside the assistant's sandbox. Open its terminal, run `claude auth login`, then send your message again."})
		s.disconnect()
	case err != nil:
		slog.Error("assistant: turn failed", "err", err)
		s.add(Item{Kind: KindError, Text: err.Error()})
	case reason == "max_tokens" || reason == "max_turn_requests":
		s.add(Item{Kind: KindNotice, Text: "The reply reached its length limit. Send a message to carry on."})
	case reason == "refusal":
		s.add(Item{Kind: KindNotice, Text: "The assistant declined to answer that."})
	}
	if l := s.link; l != nil && l.conn.Err() != nil {
		s.link = nil
	}
	if len(s.queue) > 0 {
		next := s.queue[0]
		s.queue = s.queue[1:]
		s.start(next)
	}
	s.flush()
}

func (s *Service) prompt(t *turn, c command) (reason string, err error) {
	l, err := s.connect(t.ctx)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	if t.stopped {
		s.mu.Unlock()
		return "cancelled", nil
	}
	s.s.Status, s.s.Detail = StatusWorking, ""
	if len(c.Files.Names) > 0 {
		s.s.Detail = "Copying your files"
	}
	s.soon()
	s.mu.Unlock()

	note := ""
	if len(c.Files.Names) > 0 {
		// A folder for each message, so files with one name stay apart.
		dir := fmt.Sprintf("%s/attached/%s-%d", Workspace, time.Now().Format("20060102-150405"), c.Item)
		if err := core.CopyFiles(t.ctx, s.o.Backend, SandboxName, dir, c.Files.paths()); err != nil {
			return "", fmt.Errorf("Could not copy your files to the assistant. Send them again: %w", err)
		}
		var inside []string
		for _, n := range c.Files.Names {
			inside = append(inside, dir+"/"+n)
		}
		note = core.AttachNote("", inside)
		s.mu.Lock()
		stopped := t.stopped
		if !stopped {
			s.s.Detail = ""
			s.soon()
		}
		s.mu.Unlock()
		if stopped {
			return "cancelled", nil
		}
	}

	content := []map[string]string{}
	if v := c.Viewing; v.Sandbox != "" || v.Project != "" {
		where := "project " + v.Project
		if v.Sandbox != "" {
			where = "sandbox " + v.Sandbox + " in " + where
		}
		content = append(content, map[string]string{"type": "text", "text": "[In the app, the user has " + where + " open. That may be what \"this\" means.]"})
	}
	// Apart from the words, which the agent names the chat after.
	for _, text := range []string{note, c.Text} {
		if text != "" {
			content = append(content, map[string]string{"type": "text", "text": text})
		}
	}
	var res struct {
		StopReason string `json:"stopReason"`
	}
	err = l.conn.Call(t.ctx, "session/prompt", map[string]any{"sessionId": l.session, "prompt": content}, &res)
	return res.StopReason, err
}

// cancelTurn asks the agent to stop, and ends the connection if it doesn't.
func (s *Service) cancelTurn() {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.turn
	if t == nil || t.stopped {
		return
	}
	t.stopped = true
	s.dropQueue()
	s.s.Detail = "Stopping"
	s.unsaved = true
	s.flush()
	l := s.link
	if l == nil {
		// Still starting: the sandbox is left to finish, and then nothing
		// is asked of it.
		return
	}
	for _, ch := range s.asks {
		select {
		case ch <- "":
		default:
		}
	}
	go func() {
		_ = l.conn.Notify("session/cancel", map[string]string{"sessionId": l.session})
		select {
		case <-t.done:
		case <-time.After(cancelWait):
			_ = l.conn.Close()
		}
	}()
}

// stopTurn ends the turn at once and waits it out, along with any that
// waited. It reports whether there was one.
func (s *Service) stopTurn() bool {
	s.mu.Lock()
	t := s.turn
	s.dropQueue()
	if t != nil {
		t.cancel()
		s.disconnect()
	}
	s.mu.Unlock()
	if t == nil {
		return false
	}
	<-t.done
	return true
}

// disconnect ends the agent's process. Callers hold s.mu.
func (s *Service) disconnect() {
	if s.link != nil {
		_ = s.link.conn.Close()
		s.link = nil
	}
}

func (s *Service) detail(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.s.Detail = text
	s.unsaved = true
	s.flush()
}

// startAdapter runs the ACP adapter with the Playwright kit's variables, which
// say where its browser is. The kit sets them for login shells only, and a
// login shell would also reset PATH.
const startAdapter = `f=/etc/profile.d/playwright-env.sh; [ -r "$f" ] && . "$f"; exec claude-agent-acp`

// connect returns the live connection, making the sandbox, starting it and
// starting the agent as needed.
func (s *Service) connect(ctx context.Context) (*link, error) {
	s.mu.Lock()
	l := s.link
	s.mu.Unlock()
	if l != nil && l.conn.Err() == nil {
		return l, nil
	}
	fresh, err := s.wake(ctx)
	if err != nil {
		return nil, err
	}
	s.detail("Starting the assistant")
	be := s.o.Backend
	if _, err := be.Exec(ctx, SandboxName, "mkdir -p "+Workspace); err != nil {
		return nil, fmt.Errorf("Could not reach the assistant's sandbox: %w", err)
	}
	rwc, err := be.Connect(SandboxName, "sh", "-c", startAdapter)
	if err != nil {
		return nil, fmt.Errorf("Could not start the assistant: %w", err)
	}
	l = &link{s: s}
	l.conn = acp.NewConn(rwc, l)
	if err := l.open(ctx, fresh); err != nil {
		l.conn.Close()
		var ae *acp.Error
		if errors.As(err, &ae) {
			return nil, err
		}
		return nil, fmt.Errorf("Could not start the assistant: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		l.conn.Close()
		return nil, ctx.Err()
	}
	s.link = l
	return l, nil
}

// Workspace is where the assistant works in its sandbox.
const Workspace = "/home/agent/workspace"

// wake makes sure the sandbox runs. fresh says it was just made, so it
// knows nothing of the conversation.
func (s *Service) wake(ctx context.Context) (fresh bool, err error) {
	be := s.o.Backend
	lctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	list, err := be.List(lctx)
	cancel()
	if err != nil {
		return false, fmt.Errorf("Could not list sandboxes: %w", err)
	}
	i := slices.IndexFunc(list, func(b sbx.Sandbox) bool { return b.Name == SandboxName })
	switch {
	case i < 0:
		s.detail("Setting up the assistant's sandbox. The first time can take a few minutes")
		if err := be.Create(ctx, sbx.CreateOptions{Name: SandboxName, Agent: Workload, Kits: s.o.Kits}); err != nil {
			return false, createError(err)
		}
		return true, nil
	case !list[i].Running():
		s.detail("Starting the assistant's sandbox")
		if err := be.Start(ctx, SandboxName); err != nil {
			return false, fmt.Errorf("Could not start the assistant's sandbox: %w", err)
		}
	}
	return false, nil
}

// createError says what to do when sbx is too old for Workload: until 0.51 it
// refused any kit named after one of its built-in agents.
func createError(err error) error {
	if strings.Contains(err.Error(), "built-in agents cannot be overridden by a kit") {
		return errors.New("The assistant needs sbx 0.51 or later. Update sbx, then send your message again.")
	}
	return fmt.Errorf("Could not make the assistant's sandbox: %w", err)
}

// open starts the protocol and picks up the conversation where it was.
func (l *link) open(ctx context.Context, fresh bool) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var init struct {
		AgentCapabilities struct {
			MCPCapabilities struct {
				ACP bool `json:"acp"`
			} `json:"mcpCapabilities"`
			SessionCapabilities struct {
				Resume *struct{} `json:"resume"`
			} `json:"sessionCapabilities"`
		} `json:"agentCapabilities"`
	}
	if err := l.conn.Call(ctx, "initialize", map[string]any{"protocolVersion": acp.Version, "clientCapabilities": map[string]any{},
		"clientInfo": map[string]string{"name": serverName, "version": "1"}}, &init); err != nil {
		return err
	}
	setup := map[string]any{"cwd": Workspace, "mcpServers": []any{},
		"_meta": map[string]any{"systemPrompt": map[string]string{"append": instructions}}}
	if init.AgentCapabilities.MCPCapabilities.ACP {
		setup["mcpServers"] = []any{map[string]string{"type": "acp", "name": serverName, "serverId": serverID}}
	} else {
		l.note("This version of the ACP adapter can't use the assistant's tools, so it can't see your projects. Remove the sandbox " + SandboxName + " to get a newer one.")
	}

	type session struct {
		SessionID string         `json:"sessionId"`
		Config    []configOption `json:"configOptions"`
	}
	l.s.mu.Lock()
	old, model := l.s.s.Session, l.s.s.Model
	l.s.mu.Unlock()
	var res session
	resumed := false
	if old != "" && !fresh && init.AgentCapabilities.SessionCapabilities.Resume != nil {
		setup["sessionId"] = old
		err := l.conn.Call(ctx, "session/resume", setup, &res)
		var ae *acp.Error
		switch {
		case err == nil:
			resumed, res.SessionID = true, old
		case errors.As(err, &ae) && ae.Code != acp.CodeAuthRequired:
			slog.Warn("assistant: resume the session", "err", err)
		default:
			return err
		}
	}
	if !resumed {
		delete(setup, "sessionId")
		res = session{}
		if err := l.conn.Call(ctx, "session/new", setup, &res); err != nil {
			return err
		}
		if old != "" {
			l.note("The assistant started over in a new session, so it doesn't remember what was said above.")
		}
	}
	l.session = res.SessionID
	// Its sandbox is the boundary, as for every agent sbx runs.
	if err := l.conn.Call(ctx, "session/set_mode", map[string]string{"sessionId": l.session, "modeId": "bypassPermissions"}, nil); err != nil {
		slog.Warn("assistant: set the permission mode; it may ask more often", "err", err)
	}
	l.s.mu.Lock()
	l.s.s.Session = l.session
	for _, o := range res.Config {
		if ms := o.models(); o.ID == "model" && len(ms) > 0 {
			l.s.s.Models = ms
		}
	}
	l.s.unsaved = true
	l.s.mu.Unlock()
	if model != "" {
		l.setModel(model)
	}
	return nil
}

type configOption struct {
	ID      string `json:"id"`
	Options []struct {
		Value string `json:"value"`
		Name  string `json:"name"`
	} `json:"options"`
}

// models leaves out the agent's own entry for its default, which is the
// empty pick here.
func (o configOption) models() []Option {
	out := []Option{}
	for _, m := range o.Options {
		if m.Value != "default" && m.Value != "" {
			out = append(out, Option{ID: m.Value, Label: m.Name})
		}
	}
	return out
}

func (l *link) setModel(model string) {
	if model == "" {
		model = "default"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := l.conn.Call(ctx, "session/set_config_option", map[string]string{"sessionId": l.session, "configId": "model", "value": model}, nil); err != nil {
		slog.Warn("assistant: set the model", "model", model, "err", err)
		l.note("Could not switch the model: " + err.Error())
	}
}

func (l *link) note(text string) {
	l.s.mu.Lock()
	defer l.s.mu.Unlock()
	l.s.add(Item{Kind: KindNotice, Text: text})
}

// update is one session/update.
type update struct {
	Kind       string          `json:"sessionUpdate"`
	MessageID  string          `json:"messageId"`
	Content    json.RawMessage `json:"content"`
	ToolCallID string          `json:"toolCallId"`
	Title      string          `json:"title"`
	Status     string          `json:"status"`
	Meta       struct {
		ClaudeCode struct {
			ToolName string `json:"toolName"`
		} `json:"claudeCode"`
	} `json:"_meta"`
}

// Notify takes what the agent reports as it works.
func (l *link) Notify(method string, params json.RawMessage) {
	if method != "session/update" {
		return
	}
	var p struct {
		SessionID string `json:"sessionId"`
		Update    update `json:"update"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		slog.Warn("assistant: read an update", "err", err)
		return
	}
	s, u := l.s, p.Update
	s.mu.Lock()
	defer s.mu.Unlock()
	// Not once a new chat has replaced this session.
	if s.link != l || p.SessionID != l.session {
		return
	}
	switch u.Kind {
	case "agent_message_chunk":
		var c struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(u.Content, &c) != nil || c.Type != "text" || c.Text == "" {
			return
		}
		if n := len(s.items); n > 0 && s.items[n-1].Kind == KindText && s.items[n-1].msg == u.MessageID {
			s.items[n-1].Text += c.Text
			s.touch(s.items[n-1].ID)
			return
		}
		if text := strings.TrimLeft(c.Text, "\n"); text != "" {
			s.add(Item{Kind: KindText, Text: text, msg: u.MessageID})
		}
	case "tool_call", "tool_call_update":
		s.tool(u)
	case "session_info_update":
		if u.Title != "" {
			s.s.Title = u.Title
			s.soon()
		}
	}
}

// tool records a tool call or a change to one. Callers hold s.mu.
func (s *Service) tool(u update) {
	name := u.Meta.ClaudeCode.ToolName
	// Looking up its own tools says nothing to the user, and pictures speak
	// for themselves.
	if name == "ToolSearch" || name == toolPrefix+ShowImages {
		return
	}
	i := len(s.items) - 1
	for i >= 0 && s.items[i].Call != u.ToolCallID {
		i--
	}
	if i < 0 {
		if u.Kind != "tool_call" {
			return
		}
		s.add(Item{Kind: KindTool, Call: u.ToolCallID, Title: s.toolTitle(name, u.Title), Status: ToolRunning, Sandbox: s.cards[u.ToolCallID]})
		return
	}
	it := &s.items[i]
	if u.Title != "" {
		it.Title = s.toolTitle(name, u.Title)
	}
	switch u.Status {
	case "completed":
		it.Status = ToolDone
	case "failed":
		it.Status, it.Text = ToolFailed, clip(contentText(u.Content), 600)
	}
	s.touch(it.ID)
}

func (s *Service) toolTitle(name, title string) string {
	if own, ok := strings.CutPrefix(name, toolPrefix); ok {
		for _, t := range s.o.Tools.Tools() {
			if t.Name == own {
				return t.Label
			}
		}
	}
	title, _, _ = strings.Cut(strings.TrimSpace(title), "\n")
	return clip(title, 200)
}

// contentText is the text of a tool call's content.
func contentText(raw json.RawMessage) string {
	var blocks []struct {
		Content struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	_ = json.Unmarshal(raw, &blocks)
	var b strings.Builder
	for _, bl := range blocks {
		b.WriteString(bl.Content.Text)
	}
	return strings.Trim(strings.TrimPrefix(strings.TrimSpace(b.String()), "```console"), "`\n ")
}

// clip keeps the end of a long text, where errors say what went wrong.
func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return "…" + string(r[len(r)-n+1:])
}

// Request answers the agent's questions and its calls to the tools.
func (l *link) Request(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case "session/request_permission":
		return l.permission(ctx, params)
	case "mcp/message":
		return l.mcp(ctx, params)
	}
	return nil, &acp.Error{Code: acp.CodeMethodNotFound, Message: "Method not found: " + method}
}

func (l *link) permission(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		ToolCall struct {
			Title string `json:"title"`
		} `json:"toolCall"`
		Options []struct {
			ID   string `json:"optionId"`
			Name string `json:"name"`
		} `json:"options"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &acp.Error{Code: acp.CodeInvalidParams, Message: err.Error()}
	}
	var opts []Option
	for _, o := range p.Options {
		opts = append(opts, Option{ID: o.ID, Label: o.Name})
	}
	picked := l.s.ask(ctx, "Allow this? "+p.ToolCall.Title, opts)
	if picked == "" {
		return map[string]any{"outcome": map[string]string{"outcome": "cancelled"}}, nil
	}
	return map[string]any{"outcome": map[string]string{"outcome": "selected", "optionId": picked}}, nil
}

// ask puts a question to the user and waits for the ID of their answer,
// which is empty when the turn ends first.
func (s *Service) ask(ctx context.Context, question string, opts []Option) string {
	ch := make(chan string, 1)
	s.mu.Lock()
	if s.turn == nil || s.turn.stopped {
		s.mu.Unlock()
		return ""
	}
	id := s.add(Item{Kind: KindAsk, Text: question, Options: opts})
	s.asks[id] = ch
	s.s.Status = StatusWaiting
	s.flush()
	s.mu.Unlock()

	picked := ""
	for picked == "" {
		select {
		case <-ctx.Done():
		case picked = <-ch:
			if picked != "" && !slices.ContainsFunc(opts, func(o Option) bool { return o.ID == picked }) {
				picked = ""
				continue
			}
		}
		break
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.asks, id)
	if it := s.item(id); it != nil {
		it.Answer = "Not answered"
		for _, o := range opts {
			if o.ID == picked {
				it.Answer = o.Label
			}
		}
		s.touch(id)
	}
	if len(s.asks) == 0 && s.s.Status == StatusWaiting {
		s.s.Status = StatusWorking
	}
	s.unsaved = true
	s.flush()
	return picked
}

// mcp answers one MCP request. The MCP outcome, a result or an error, is
// carried inside the ACP one.
func (l *link) mcp(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		ServerID   string `json:"serverId"`
		RequestID  string `json:"requestId"`
		Method     string `json:"method"`
		ToolCallID string `json:"toolCallId"`
		Params     struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
			Meta      struct {
				ProgressToken json.RawMessage `json:"progressToken"`
			} `json:"_meta"`
		} `json:"params"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &acp.Error{Code: acp.CodeInvalidParams, Message: err.Error()}
	}
	if p.ServerID != serverID {
		return nil, &acp.Error{Code: acp.CodeNotFound, Message: "No such server"}
	}
	result := func(m map[string]any) (any, error) {
		m["resultType"] = "complete"
		return map[string]any{"result": m}, nil
	}
	refuse := func(code int, msg string) (any, error) {
		return map[string]any{"error": map[string]any{"code": code, "message": msg}}, nil
	}
	tools := l.s.o.Tools.Tools()
	switch p.Method {
	case "server/discover":
		return result(map[string]any{"supportedVersions": []string{mcpVersion}, "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo": map[string]string{"name": serverName, "version": "1"}, "ttlMs": 0, "cacheScope": "private"})
	case "tools/list":
		list := []map[string]any{}
		for _, t := range tools {
			list = append(list, map[string]any{"name": t.Name, "description": t.Description, "inputSchema": t.Schema})
		}
		return result(map[string]any{"tools": list, "ttlMs": 0, "cacheScope": "private"})
	case "tools/call":
		if !slices.ContainsFunc(tools, func(t Tool) bool { return t.Name == p.Params.Name }) {
			return refuse(acp.CodeInvalidParams, "Unknown tool: "+p.Params.Name)
		}
		args := p.Params.Arguments
		if len(args) == 0 || string(args) == "null" {
			args = json.RawMessage("{}")
		}
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		if token := p.Params.Meta.ProgressToken; len(token) > 0 {
			go l.progress(ctx, p.RequestID, token)
		}
		text, err := l.s.o.Tools.Call(ctx, p.Params.Name, args, &host{l.s, p.ToolCallID})
		slog.Info("assistant tool", "tool", p.Params.Name, "err", err)
		if err != nil {
			text = err.Error()
		}
		return result(map[string]any{"content": []map[string]string{{"type": "text", "text": text}}, "isError": err != nil})
	}
	return refuse(acp.CodeMethodNotFound, "Method not found: "+p.Method)
}

// progressEvery is a variable so tests need not wait.
var progressEvery = 10 * time.Second

// progress keeps a slow call alive: Claude Code gives up on one that is
// silent for a minute, and a user can take longer than that to answer.
func (l *link) progress(ctx context.Context, request string, token json.RawMessage) {
	t := time.NewTicker(progressEvery)
	defer t.Stop()
	for n := 1; ; n++ {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_ = l.conn.Notify("mcp/message", map[string]any{"serverId": serverID, "requestId": request, "method": "notifications/progress",
				"params": map[string]any{"progressToken": token, "progress": n}})
		}
	}
}

type host struct {
	s    *Service
	call string
}

func (h *host) Confirm(ctx context.Context, question, yes string) bool {
	return h.s.ask(ctx, question, []Option{{"yes", yes}, {"no", "Don't"}}) == "yes"
}

func (h *host) Card(sandbox string) {
	s := h.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if h.call == "" {
		return
	}
	s.cards[h.call] = sandbox
	for i := len(s.items) - 1; i >= 0; i-- {
		if s.items[i].Call == h.call {
			s.items[i].Sandbox = sandbox
			s.touch(s.items[i].ID)
			return
		}
	}
}

func (h *host) Started() map[string]int64 {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	return maps.Clone(h.s.s.Started)
}

func (h *host) AddStarted(sandbox string, created int64) {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	if h.s.s.Started == nil {
		h.s.s.Started = map[string]int64{}
	}
	h.s.s.Started[sandbox] = created
	h.s.soon()
}

func (h *host) RemoveStarted(sandbox string) {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	delete(h.s.s.Started, sandbox)
	h.s.soon()
}

func (h *host) Limit() int {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	return h.s.s.Limit
}
