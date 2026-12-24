package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/cmrigney/sbx-projects/internal/acp"
)

// DemoAgent speaks the protocol as the ACP adapter does, with canned
// replies that use the real tools. It serves --demo and the tests.
func DemoAgent(rwc io.ReadWriteCloser) {
	a := &demoAgent{stop: make(chan struct{}, 1), ready: make(chan struct{})}
	a.conn = acp.NewConn(rwc, a)
	close(a.ready)
	<-a.conn.Done()
}

// demoPause is how long the demo takes over each word.
var demoPause = 35 * time.Millisecond

type demoAgent struct {
	conn  *acp.Conn
	ready chan struct{}
	stop  chan struct{}

	mu    sync.Mutex
	n     int
	turns int
}

func (a *demoAgent) id(kind string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.n++
	return fmt.Sprintf("%s_%d", kind, a.n)
}

func (a *demoAgent) Notify(method string, _ json.RawMessage) {
	if method == "session/cancel" {
		select {
		case a.stop <- struct{}{}:
		default:
		}
	}
}

func (a *demoAgent) Request(ctx context.Context, method string, params json.RawMessage) (any, error) {
	<-a.ready
	config := []map[string]any{{"id": "model", "options": []map[string]string{
		{"value": "default", "name": "Default (recommended)"}, {"value": "opus", "name": "Opus 5.6"}, {"value": "sonnet", "name": "Sonnet 5.6"}, {"value": "haiku", "name": "Haiku 5.5"}}}}
	switch method {
	case "initialize":
		return map[string]any{"protocolVersion": acp.Version, "agentCapabilities": map[string]any{
			"mcpCapabilities": map[string]bool{"acp": true}, "sessionCapabilities": map[string]any{"resume": map[string]any{}}}}, nil
	case "session/new":
		return map[string]any{"sessionId": "demo-session", "configOptions": config}, nil
	case "session/resume":
		return map[string]any{"configOptions": config}, nil
	case "session/prompt":
		var p struct {
			Prompt []struct {
				Text string `json:"text"`
			} `json:"prompt"`
		}
		_ = json.Unmarshal(params, &p)
		if len(p.Prompt) == 0 {
			return nil, &acp.Error{Code: acp.CodeInvalidParams, Message: "The prompt is empty"}
		}
		select {
		case <-a.stop:
		default:
		}
		reason := "end_turn"
		files := false
		for _, b := range p.Prompt {
			files = files || strings.HasPrefix(b.Text, "Attached file")
		}
		if !a.answer(ctx, p.Prompt[len(p.Prompt)-1].Text, files) {
			reason = "cancelled"
		}
		return map[string]string{"stopReason": reason}, nil
	}
	return map[string]any{}, nil
}

func (a *demoAgent) update(u map[string]any) {
	_ = a.conn.Notify("session/update", map[string]any{"sessionId": "demo-session", "update": u})
}

// say streams text a word at a time. It returns false once stopped.
func (a *demoAgent) say(text string) bool {
	id := a.id("msg")
	for _, w := range strings.SplitAfter(text, " ") {
		select {
		case <-a.stop:
			return false
		case <-time.After(demoPause):
		}
		a.update(map[string]any{"sessionUpdate": "agent_message_chunk", "messageId": id, "content": map[string]string{"type": "text", "text": w}})
	}
	return true
}

// use calls one of the assistant's tools and returns what it answered.
func (a *demoAgent) use(ctx context.Context, tool string, args any) (string, bool) {
	id, name := a.id("tool"), map[string]any{"claudeCode": map[string]string{"toolName": toolPrefix + tool}}
	a.update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": id, "title": serverName + ": " + tool, "status": "pending", "_meta": name})
	raw, _ := json.Marshal(args)
	var out struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	err := a.conn.Call(ctx, "mcp/message", map[string]any{"serverId": serverID, "requestId": id, "toolCallId": id, "method": "tools/call",
		"params": map[string]any{"name": tool, "arguments": json.RawMessage(raw)}}, &out)
	text := ""
	for _, c := range out.Result.Content {
		text += c.Text
	}
	ok, status := err == nil && !out.Result.IsError, "completed"
	if !ok {
		status = "failed"
	}
	a.update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": id, "status": status, "_meta": name,
		"content": []map[string]any{{"type": "content", "content": map[string]string{"type": "text", "text": text}}}})
	return text, ok
}

func (a *demoAgent) answer(ctx context.Context, prompt string, files bool) bool {
	a.mu.Lock()
	a.turns++
	first := a.turns == 1
	a.mu.Unlock()
	if first {
		a.update(map[string]any{"sessionUpdate": "session_info_update", "title": clip(prompt, 40)})
	}
	prompt = strings.ToLower(prompt)
	var projects []struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	has := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(prompt, w) {
				return true
			}
		}
		return false
	}
	switch {
	case files:
		return a.say("I have what you attached. Tell me what to do with it, or which project it's for, and I can pass it to an agent there.")
	case has("screenshot", "picture", "look like"):
		if _, ok := a.use(ctx, ShowImages, map[string]any{"images": []map[string]string{
			{"path": "/tmp/shots/a.png", "caption": "A: blue accent"}, {"path": "/tmp/shots/b.png", "caption": "B: orange accent"}}}); !ok {
			return a.say("I couldn't take those screenshots.")
		}
		return a.say("**A** reads better: its spinner stands out from the sidebar.")
	case has("remove", "clean up"):
		if _, ok := a.use(ctx, "remove_sandboxes", map[string]any{"sandboxes": []string{"claude-assistant-demo"}}); !ok {
			return a.say("Nothing was removed. I can only remove sandboxes I started, and only when you agree.")
		}
		return a.say("Removed **claude-assistant-demo**.")
	case has("start", "build", "try", "variation"):
		text, _ := a.use(ctx, "list_projects", map[string]any{})
		_ = json.Unmarshal([]byte(text), &projects)
		if len(projects) == 0 {
			return a.say("You have no projects yet. Shall I create one?")
		}
		if _, ok := a.use(ctx, "start_sandbox", map[string]any{"project": projects[0].Name, "branch": "feat/assistant-demo", "task": "Add a health check endpoint with a test"}); !ok {
			return a.say("I couldn't start that sandbox. The step above says why.")
		}
		return a.say("Started a sandbox on **" + projects[0].Name + "**. Its agent is adding a health check endpoint with a test, on `feat/assistant-demo`.\n\nAsk me how it's going at any time.")
	case has("pull request", " pr"):
		text, _ := a.use(ctx, "list_sandboxes", map[string]any{})
		var sbxs []struct {
			Name  string `json:"name"`
			CanPR bool   `json:"canPR"`
		}
		_ = json.Unmarshal([]byte(text), &sbxs)
		for _, sb := range sbxs {
			if sb.CanPR {
				if _, ok := a.use(ctx, "open_draft_pr", map[string]any{"sandbox": sb.Name}); ok {
					return a.say("Asked **" + sb.Name + "** to push its branch and open a draft PR.")
				}
				return a.say("OK, I left **" + sb.Name + "** as it is.")
			}
		}
		return a.say("No sandbox has commits to open a PR with.")
	case has("sandbox", "project", "going", "status", "agent"):
		a.use(ctx, "list_projects", map[string]any{})
		a.use(ctx, "list_sandboxes", map[string]any{})
		return a.say("Two things need you:\n\n- **claude-skill-validation** asks whether missing descriptions should block publishing.\n- **claude-windows-paths** stopped with 2 failing tests.\n\nThe rest are working or done.")
	}
	return a.say("I'm the assistant. I can look across your projects, start sandboxes, and tell you how they're going.\n\nTry *What are my agents doing?* or *Start a sandbox to add a health check*.")
}
