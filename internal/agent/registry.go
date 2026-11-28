package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"code418/internal/llm"
	"code418/internal/mcp"
	"code418/internal/plugins"
)

// Tool is one registry entry: what the model sees and how the call runs.
// Core tools are executed by the core (they need the DB or the human); the rest run in the agent process.
// Adding a built-in tool = one entry here + its name in WorkerTools. Plugin tools are added at start-up from MCP servers.
type Tool struct {
	Def  llm.Tool
	Core bool
	Exec func(a *Agent, ctx context.Context, in Args, raw json.RawMessage) (string, error)
}

// writeFilePreserve keeps the mode of an existing file (so an executable stays executable) and uses 0644
// only for a new file.
func writeFilePreserve(path string, data []byte) error {
	mode := os.FileMode(0o644)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	return os.WriteFile(path, data, mode)
}

type Args map[string]any

func (a Args) Str(k string) string { v, _ := a[k].(string); return v }
func (a Args) Int(k string) int    { v, _ := a[k].(float64); return int(v) }

func def(name, desc string, schema map[string]any) llm.Tool {
	return llm.Tool{Name: name, Description: desc, InputSchema: schema}
}

var builtins = map[string]Tool{
	"bash": {Def: def("bash", "Run a shell command in the worktree. Output is truncated. Use {{secret:name}} for credentials; the value is injected via env and redacted from output.",
		obj(map[string]any{"command": str, "timeout_s": integer}, "command")),
		Exec: func(a *Agent, ctx context.Context, in Args, _ json.RawMessage) (string, error) {
			return a.bash(ctx, in.Str("command"), in.Int("timeout_s"))
		}},

	"read_file": {Def: def("read_file", "Read a text file (relative to the worktree, or an absolute path inside a skill directory). Optional 1-based line offset and limit.",
		obj(map[string]any{"path": str, "offset": integer, "limit": integer}, "path")),
		Exec: func(a *Agent, _ context.Context, in Args, _ json.RawMessage) (string, error) {
			p, err := a.resolve(in.Str("path"), false)
			if err != nil {
				return "", err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return "", err
			}
			lines := strings.Split(string(b), "\n")
			off, lim := max(in.Int("offset"), 1), in.Int("limit")
			if lim <= 0 {
				lim = 2000
			}
			var out strings.Builder
			for i := off - 1; i < len(lines) && i < off-1+lim; i++ {
				fmt.Fprintf(&out, "%6d\t%s\n", i+1, lines[i])
			}
			return clip(out.String()), nil
		}},

	"write_file": {Def: def("write_file", "Create or overwrite a file in the worktree.", obj(map[string]any{"path": str, "content": str}, "path", "content")),
		Exec: func(a *Agent, _ context.Context, in Args, _ json.RawMessage) (string, error) {
			p, err := a.resolve(in.Str("path"), true)
			if err != nil {
				return "", err
			}
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return "", err
			}
			return fmt.Sprintf("wrote %d bytes to %s", len(in.Str("content")), in.Str("path")), writeFilePreserve(p, []byte(in.Str("content")))
		}},

	"edit_file": {Def: def("edit_file", "Replace one exact, unique occurrence of old_string with new_string in a worktree file.",
		obj(map[string]any{"path": str, "old_string": str, "new_string": str}, "path", "old_string", "new_string")),
		Exec: func(a *Agent, _ context.Context, in Args, _ json.RawMessage) (string, error) {
			p, err := a.resolve(in.Str("path"), true)
			if err != nil {
				return "", err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return "", err
			}
			if c := strings.Count(string(b), in.Str("old_string")); c != 1 {
				return "", fmt.Errorf("old_string found %d times; it must match exactly once", c)
			}
			return "edited " + in.Str("path"), writeFilePreserve(p, []byte(strings.Replace(string(b), in.Str("old_string"), in.Str("new_string"), 1)))
		}},

	"list_files": {Def: def("list_files", "List files under a directory of the worktree (recursive, .git skipped, max 400 entries).", obj(map[string]any{"path": str})),
		Exec: func(a *Agent, _ context.Context, in Args, _ json.RawMessage) (string, error) {
			root, err := a.resolve(in.Str("path"), false)
			if err != nil {
				return "", err
			}
			var files []string
			_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
				if err != nil {
					return nil
				}
				if info.IsDir() && info.Name() == ".git" {
					return filepath.SkipDir
				}
				if !info.IsDir() && len(files) < 400 {
					rel, _ := filepath.Rel(a.init.Workdir, p)
					files = append(files, rel)
				}
				return nil
			})
			sort.Strings(files)
			return strings.Join(files, "\n"), nil
		}},

	"grep": {Def: def("grep", "Search file contents with an extended regular expression. Returns file:line:text, max 200 lines.", obj(map[string]any{"pattern": str, "path": str}, "pattern")),
		Exec: func(a *Agent, ctx context.Context, in Args, _ json.RawMessage) (string, error) {
			root, err := a.resolve(in.Str("path"), false)
			if err != nil {
				return "", err
			}
			out, _ := exec.CommandContext(ctx, "grep", "-rnIE", "--exclude-dir=.git", "--", in.Str("pattern"), root).Output()
			lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(string(out), a.init.Workdir+"/", "")), "\n")
			if len(lines) > 200 {
				lines = append(lines[:200], fmt.Sprintf("… %d more", len(lines)-200))
			}
			return strings.Join(lines, "\n"), nil
		}},

	"git_diff": {Def: def("git_diff", "Show the diff of this task's branch against the base branch.", obj(map[string]any{})),
		Exec: func(a *Agent, ctx context.Context, _ Args, _ json.RawMessage) (string, error) {
			out, err := a.git(ctx, "diff", a.init.BaseBranch+"...HEAD")
			if out == "" && err == nil {
				out = "(no changes against " + a.init.BaseBranch + ")"
			}
			return clip(out), err
		}},

	"git_commit": {Def: def("git_commit", "Stage all changes in the worktree and commit them.", obj(map[string]any{"message": str}, "message")),
		Exec: func(a *Agent, ctx context.Context, in Args, _ json.RawMessage) (string, error) {
			if out, err := a.git(ctx, "add", "-A"); err != nil {
				return out, err
			}
			return a.git(ctx, "commit", "-m", in.Str("message"))
		}},

	// core-side
	"run_verify": {Core: true, Def: def("run_verify", "Run the repository's configured verify command (tests/lint) in the worktree and return its output and exit code.", obj(map[string]any{}))},
	"load_skill": {Core: true, Def: def("load_skill", "Load the full instructions of a skill from your catalog by name. Do this before following a skill.", obj(map[string]any{"name": str}, "name"))},
	"ask_human": {Core: true, Def: def("ask_human", "Ask the operator one decision you must not make yourself (irreversible, architecture, external APIs, schema, money). You will be paused until they answer.",
		obj(map[string]any{"question": str, "options": map[string]any{"type": "array", "items": str}, "recommendation": str}, "question", "options"))},
	"request_secret": {Core: true, Def: def("request_secret", "Ask the operator for a credential. You never see the value; afterwards use {{secret:<name>}} inside bash commands.",
		obj(map[string]any{"name": str, "purpose": str}, "name", "purpose"))},
	"finish": {Core: true, Def: def("finish", "Report that the task is done. Include the evidence: commands you ran and their results.",
		obj(map[string]any{"summary": str, "evidence": str}, "summary", "evidence"))},
}

// setupTools builds this session's registry: the role's built-ins, then every tool of every plugin that starts.
func (a *Agent) setupTools(ctx context.Context) {
	a.tools = map[string]Tool{}
	for _, n := range a.init.Tools {
		if t, ok := builtins[n]; ok {
			a.tools[n] = t
			a.defs = append(a.defs, t.Def)
		}
	}
	for _, p := range a.init.Plugins {
		for k, v := range p.Secrets {
			a.secretVals["plugin:"+k] = v
		}
		c, err := mcp.Start(ctx, p.Spec) // a stdio server is our child: it shares the process group the reaper kills
		var tools []mcp.Tool
		if err == nil {
			tools, err = c.Tools(ctx)
		}
		if err != nil {
			a.log("error", fmt.Sprintf("plugin %s unavailable: %v", p.Name, err))
			continue
		}
		a.clients = append(a.clients, c)
		var names []string
		for _, t := range tools {
			if !p.Allowed(t.Name) {
				continue
			}
			name, tool, client := plugins.ToolName(p.Name, t.Name), t.Name, c
			schema := t.InputSchema
			if schema == nil {
				schema = obj(map[string]any{})
			}
			a.tools[name] = Tool{Def: def(name, "["+p.Name+" plugin] "+t.Description, schema),
				Exec: func(a *Agent, ctx context.Context, _ Args, raw json.RawMessage) (string, error) {
					out, err := client.Call(ctx, tool, raw)
					return clip(out), err
				}}
			a.defs = append(a.defs, a.tools[name].Def)
			names = append(names, name)
		}
		a.log("state", fmt.Sprintf("plugin %s: %d tools (%s)", p.Name, len(names), strings.Join(names, ", ")))
	}
}
