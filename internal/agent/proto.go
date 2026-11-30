// Package agent is the runtime every subagent runs: model → tools → model, until finish.
// It runs as a separate process (`code418 agent`) and talks to the core over stdin/stdout, one JSON object per line.
// The agent never touches the DB; anything that needs state (questions, secrets, skills, merge) is a core call.
package agent

import (
	"encoding/json"

	"code418/internal/llm"
	"code418/internal/plugins"
)

// Init is the first line the core writes to the agent's stdin.
type Init struct {
	SessionID    string              `json:"session_id"`
	TaskID       int64               `json:"task_id"`
	Role         string              `json:"role"`
	ModelRef     string              `json:"model_ref"`
	Model        string              `json:"model"`
	Spec         llm.Spec            `json:"spec"` // includes the API key: passed over the pipe, never via argv or env
	System       string              `json:"system"`
	Brief        string              `json:"brief"`
	Resume       bool                `json:"resume"`
	ResumeResult *llm.Block          `json:"resume_result,omitempty"`
	Workdir      string              `json:"workdir"`
	BaseBranch   string              `json:"base_branch"`
	ReadRoots    []string            `json:"read_roots"` // extra read-only dirs (installed skills)
	Tools        []string            `json:"tools"`      // built-in tool names for this role
	Plugins      []*plugins.Resolved `json:"plugins"`    // MCP servers to start; their tools join the registry
	MaxSteps     int                 `json:"max_steps"`
	Params       map[string]any      `json:"params,omitempty"` // request body fields for this model
	Window       int                 `json:"window,omitempty"` // context window in tokens; 0 disables the max_tokens clamp
	BudgetUSD    float64             `json:"budget_usd"`       // what this session may still spend
	Price        [2]float64          `json:"price"`            // USD per 1M tokens in/out
	JSONL        string              `json:"jsonl"`
}

// Out: agent → core.
type Out struct {
	T      string          `json:"t"` // hb | log | usage | call | exit
	Kind   string          `json:"kind,omitempty"`
	Text   string          `json:"text,omitempty"`
	In     int64           `json:"in,omitempty"`
	OutTok int64           `json:"out,omitempty"`
	Cost   float64         `json:"cost,omitempty"`
	ID     string          `json:"id,omitempty"`
	Name   string          `json:"name,omitempty"`
	Input  json.RawMessage `json:"input,omitempty"`
	Status string          `json:"status,omitempty"` // exit: done | hibernated | failed | aborted
}

// In: core → agent (after Init).
type In struct {
	T         string            `json:"t"` // reply | steer | abort
	ID        string            `json:"id,omitempty"`
	Result    string            `json:"result,omitempty"`
	Error     string            `json:"error,omitempty"`
	Hibernate bool              `json:"hibernate,omitempty"`
	Done      bool              `json:"done,omitempty"` // reply to finish: the core accepted the work
	Env       map[string]string `json:"env,omitempty"`  // secret_env reply: values for handles, kept in memory only
	Text      string            `json:"text,omitempty"`
}

var WorkerTools = []string{"bash", "read_file", "write_file", "edit_file", "list_files", "grep", "git_diff", "git_commit", "load_skill", "ask_human", "request_secret", "finish"}
