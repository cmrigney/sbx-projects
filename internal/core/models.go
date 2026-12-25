package core

import (
	"strings"

	"github.com/cmrigney/sbx-projects/internal/store"
)

// Agent is one agent a sandbox can run.
type Agent struct {
	ID, Label string
}

// Agents are the agents the New sandbox form offers, in its order.
var Agents = []Agent{
	{"claude", "Claude Code"}, {"codex", "Codex"}, {"opencode", "opencode"}, {"shell", "Shell"},
}

// AgentLabel is the agent's name in the UI.
func AgentLabel(id string) string {
	for _, a := range Agents {
		if a.ID == id {
			return a.Label
		}
	}
	switch id {
	case "":
		return "Agent"
	case "gemini":
		// sbx 0.53 retired it, but sandboxes made before still run.
		return "Gemini CLI"
	}
	return id
}

// Model is one choice for an agent's --model. An empty ID leaves the
// choice to the agent.
type Model struct {
	ID, Label string
}

// ClaudeModels are Claude Code's model aliases, which track the latest
// release of each family.
var ClaudeModels = []Model{
	{"", "Default"}, {"fable", "Fable"}, {"opus", "Opus"}, {"sonnet", "Sonnet"}, {"haiku", "Haiku"},
}

// CodexModels are the Codex model families recommended by OpenAI. Default
// leaves selection to Codex, so its default can continue to evolve.
var CodexModels = []Model{
	{"", "Default"}, {"astra", "Astra"}, {"sol", "Sol"}, {"terra", "Terra"}, {"luna", "Luna"},
}

// codexLatest maps each Codex family to its newest model. Codex has no
// family aliases like Claude Code's, so a pick stores the family and is
// resolved here when the agent starts; bump these when OpenAI releases.
var codexLatest = map[string]string{
	"astra": "gpt-6.2-astra",
	"sol":   "gpt-6.2-sol",
	"terra": "gpt-6.1-terra",
	"luna":  "gpt-6-luna",
}

// codexFamily is the family of a Codex pick, accepting both a family and
// a versioned ID such as gpt-6.1-sol remembered before families, or ""
// when the pick isn't in a known family.
func codexFamily(id string) string {
	if _, ok := codexLatest[id]; ok {
		return id
	}
	if i := strings.LastIndex(id, "-"); i >= 0 && strings.HasPrefix(id, "gpt-") {
		if _, ok := codexLatest[id[i+1:]]; ok {
			return id[i+1:]
		}
	}
	return ""
}

// ModelsFor lists an agent's models, or nil when it has no choice.
func ModelsFor(agentName string) []Model {
	switch agentName {
	case "claude":
		return ClaudeModels
	case "codex":
		return CodexModels
	}
	return nil
}

// ModelLabel is the model's name in the UI, or its ID when it isn't one
// of the agent's choices.
func ModelLabel(agentName, id string) string {
	id = PickedModel(agentName, id)
	for _, c := range ModelsFor(agentName) {
		if c.ID == id {
			return c.Label
		}
	}
	return id
}

// SandboxModel is the --model a sandbox's agent starts with.
func SandboxModel(rec *store.Sandbox) string {
	switch rec.Agent {
	case "claude":
		return rec.ClaudeModel
	case "codex":
		if f := codexFamily(rec.CodexModel); f != "" {
			return codexLatest[f]
		}
		return rec.CodexModel
	}
	return ""
}

// PickedModel is a remembered pick as one of the agent's choices, so a
// versioned Codex ID from before families selects its family.
func PickedModel(agentName, id string) string {
	if agentName == "codex" {
		if f := codexFamily(id); f != "" {
			return f
		}
	}
	return id
}

// Effort is one choice for an agent's reasoning level. An empty ID leaves
// the choice to the agent, whose default can differ by model.
type Effort struct {
	ID, Label string
}

var (
	effortDefault = Effort{"", "Default"}
	effortLow     = Effort{"low", "Low"}
	effortMedium  = Effort{"medium", "Medium"}
	effortHigh    = Effort{"high", "High"}
	effortXHigh   = Effort{"xhigh", "Extra high"}
	effortMax     = Effort{"max", "Max"}
	effortUltra   = Effort{"ultra", "Ultra"}
)

// ClaudeEfforts are Claude Code's --effort levels, the same for every model.
var ClaudeEfforts = []Effort{effortDefault, effortLow, effortMedium, effortHigh, effortXHigh, effortMax}

// codexEfforts are the model_reasoning_effort levels each Codex family's
// latest model supports, from "codex debug models". Codex passes any value
// through to the API, so a level the model lacks would fail its first turn.
var codexEfforts = map[string][]Effort{
	"astra": {effortDefault, effortLow, effortMedium, effortHigh, effortXHigh, effortMax, effortUltra},
	"sol":   {effortDefault, effortLow, effortMedium, effortHigh, effortXHigh, effortMax, effortUltra},
	"terra": {effortDefault, effortLow, effortMedium, effortHigh, effortXHigh, effortMax, effortUltra},
	"luna":  {effortDefault, effortLow, effortMedium, effortHigh, effortXHigh, effortMax},
}

// codexCommonEfforts are the levels every Codex family supports, offered
// when the model is Codex's default or isn't in a known family.
var codexCommonEfforts = []Effort{effortDefault, effortLow, effortMedium, effortHigh, effortXHigh, effortMax}

// EffortsFor lists the reasoning levels an agent offers with a model pick,
// or nil when it has no choice.
func EffortsFor(agentName, model string) []Effort {
	switch agentName {
	case "claude":
		return ClaudeEfforts
	case "codex":
		if e, ok := codexEfforts[codexFamily(model)]; ok {
			return e
		}
		return codexCommonEfforts
	}
	return nil
}

// FitEffort is the effort if the model offers it, or "" (the agent's
// default) when it doesn't, such as Ultra after switching to Luna.
func FitEffort(agentName, model, effort string) string {
	for _, e := range EffortsFor(agentName, model) {
		if e.ID == effort {
			return effort
		}
	}
	return ""
}

// EffortLabel is the reasoning level's name in the UI, or its ID when it
// isn't one of the agent's choices.
func EffortLabel(agentName, model, id string) string {
	for _, e := range EffortsFor(agentName, model) {
		if e.ID == id {
			return e.Label
		}
	}
	return id
}

// SandboxEffort is the reasoning level a sandbox's agent starts with. It
// is dropped when the sandbox's model no longer offers it.
func SandboxEffort(rec *store.Sandbox) string {
	switch rec.Agent {
	case "claude":
		return FitEffort("claude", rec.ClaudeModel, rec.ClaudeEffort)
	case "codex":
		return FitEffort("codex", rec.CodexModel, rec.CodexEffort)
	}
	return ""
}
