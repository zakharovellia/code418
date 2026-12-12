package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// Mock is a scripted provider for tests and dry runs. Behaviour depends on the "ROLE:" line in the system prompt.
// Brief markers: "[ask]" makes the worker ask the human first; "[secret]" makes it request and use a secret;
// "[search]" calls a plugin tool named *__search; "[fail]" makes the worker finish without committing anything, so verification fails; "[slow]" runs a long command;
// "[git]" makes it request the repository credential; "[flaky]" interleaves empty responses with reading the worktree; "[stall]" returns empty responses forever;
// "[attach]" makes the worker read the first attached file from the brief and commit an ATTACHED.md that says it did.
type Mock struct{}

var roleRE = regexp.MustCompile(`ROLE: (\w+)`)

func (Mock) Chat(_ context.Context, r Request) (*Response, error) {
	role := "worker"
	if m := roleRE.FindStringSubmatch(r.System); m != nil {
		role = m[1]
	}
	brief := ""
	if len(r.Messages) > 0 {
		for _, b := range r.Messages[0].Content {
			brief += b.Text
		}
	}
	done := map[string]bool{}
	for _, m := range r.Messages {
		for _, b := range m.Content {
			if b.Type == "tool_use" {
				done[b.Name] = true
			}
		}
	}
	call := func(name string, in any) (*Response, error) {
		b, _ := json.Marshal(in)
		return &Response{Content: []Block{
			{Type: "text", Text: "mock " + role + " → " + name},
			{Type: "tool_use", ID: fmt.Sprintf("mock_%d", len(r.Messages)), Name: name, Input: b},
		}, In: 100, Out: 20, Stop: "tool_use"}, nil
	}
	if role == "coordinator" {
		return mockCoordinator(r, call)
	}
	if strings.Contains(brief, "[attach]") && !done["read_file"] && !done["write_file"] {
		if p := attachedPath(brief); p != "" {
			return call("read_file", map[string]any{"path": p})
		}
	}
	switch {
	case strings.Contains(brief, "[ask]") && !done["ask_human"]:
		return call("ask_human", map[string]any{"question": "Which variant?", "options": []string{"A", "B"}, "recommendation": "A"})
	case strings.Contains(brief, "[secret]") && !done["request_secret"]:
		return call("request_secret", map[string]any{"name": "demo_key", "purpose": "mock integration test"})
	case strings.Contains(brief, "[secret]") && !done["bash"]:
		return call("bash", map[string]any{"command": `echo "key is {{secret:demo_key}}"`})
	case strings.Contains(brief, "[git]") && !done["request_secret"]:
		return call("request_secret", map[string]any{"name": "github_token", "purpose": "mock git fetch"})
	case strings.Contains(brief, "[git]") && !done["bash"]:
		return call("bash", map[string]any{"command": `printf '%s' {{secret:github_token}} | wc -c`})
	case strings.Contains(brief, "[search]") && !usedSuffix(done, "__search"):
		for _, t := range r.Tools {
			if strings.HasSuffix(t.Name, "__search") {
				return call(t.Name, map[string]any{"query": "golang mcp"})
			}
		}
		return call("finish", map[string]any{"summary": "no search tool available", "evidence": "none"})
	case strings.Contains(brief, "[slow]") && !done["bash"]:
		return call("bash", map[string]any{"command": "sleep 120"})
	case strings.Contains(brief, "[stall]"):
		return &Response{In: 100, Stop: "stop"}, nil
	case strings.Contains(brief, "[flaky]"):
		turns := 0
		for _, m := range r.Messages {
			if m.Role == "assistant" {
				turns++
			}
		}
		if turns >= 9 {
			return call("finish", map[string]any{"summary": "flaky run done", "evidence": "mock"})
		}
		if turns%2 == 1 {
			return &Response{In: 100, Stop: "stop"}, nil
		}
		return call("list_files", map[string]any{"path": "."})
	case strings.Contains(brief, "[fail]"):
		return call("finish", map[string]any{"summary": "gave up", "evidence": "none"})
	case !done["write_file"]:
		path, content := "MOCK.md", "mock change\n"
		if strings.Contains(brief, "[attach]") {
			path, content = "ATTACHED.md", "mock read the attached file\n"
		}
		return call("write_file", map[string]any{"path": path, "content": content})
	case !done["git_commit"]:
		return call("git_commit", map[string]any{"message": "feat: mock change"})
	}
	return call("finish", map[string]any{"summary": "Added MOCK.md", "evidence": "mock run"})
}

var stateLine = regexp.MustCompile(`(?m)^- (T-\d+) \[(\w+)\] P\d+ repo=\S+ attempts=\d+ tier=\d+: (.*)$`)
var freeRE = regexp.MustCompile(`Slots: (\d+) free`)

// attachedPath returns the first materialized attachment path from the brief's "Attached files" section.
var attachedRE = regexp.MustCompile(`(?m)^- (\S+) \(\d+ bytes\)$`)

func attachedPath(brief string) string {
	if m := attachedRE.FindStringSubmatch(brief); m != nil {
		return m[1]
	}
	return ""
}

// mockCoordinator reviews tasks in review (get_diff → approve) and starts workers on queued tasks, one call per step.
func mockCoordinator(r Request, call func(string, any) (*Response, error)) (*Response, error) {
	did := map[string]bool{}
	for _, m := range r.Messages {
		for _, b := range m.Content {
			if b.Type == "tool_use" {
				var in map[string]any
				_ = json.Unmarshal(b.Input, &in)
				did[b.Name+" "+fmt.Sprint(in["task_key"])] = true
			}
		}
	}
	free := 0
	if m := freeRE.FindStringSubmatch(r.System); m != nil {
		fmt.Sscan(m[1], &free)
	}
	for _, m := range stateLine.FindAllStringSubmatch(r.System, -1) {
		key, state, title := m[1], m[2], m[3]
		switch {
		case state == "review" && !did["get_diff "+key]:
			return call("get_diff", map[string]any{"task_key": key})
		case state == "review" && !did["review_task "+key]:
			return call("review_task", map[string]any{"task_key": key, "verdict": "approve", "notes": "mock coordinator: diff and report look fine"})
		case state == "queued" && !did["request_worker "+key] && free > 0:
			free--
			return call("request_worker", map[string]any{"task_key": key, "brief": title})
		}
	}
	return call("finish_turn", map[string]any{"note": "mock coordinator done"})
}

func usedSuffix(done map[string]bool, suffix string) bool {
	for n := range done {
		if strings.HasSuffix(n, suffix) {
			return true
		}
	}
	return false
}
