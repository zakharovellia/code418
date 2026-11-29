package agent

import (
	"bufio"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"code418/internal/llm"
)

// runMockAgent drives agent.Main over pipes the way the core does: one Init line in, JSON lines out,
// and a reply to every core-side call. It returns the exit status and the raw output.
func runMockAgent(t *testing.T, brief string) (string, []string) {
	t.Helper()
	work := t.TempDir()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	rc := make(chan int, 1)
	go func() {
		rc <- Main(inR, outW)
		_ = outW.Close()
	}()
	init := Init{
		SessionID: "s-test", Role: "worker", ModelRef: "mock/test", Model: "test",
		Spec: llm.Spec{Kind: "mock"}, System: "ROLE: worker", Brief: brief,
		Workdir: work, Tools: []string{"list_files", "finish"}, MaxSteps: 30,
		JSONL: filepath.Join(work, "session.jsonl"),
	}
	if err := json.NewEncoder(inW).Encode(init); err != nil {
		t.Fatal(err)
	}
	var lines []string
	var status string
	sc := bufio.NewScanner(outR)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		lines = append(lines, line)
		var m Out
		if json.Unmarshal([]byte(line), &m) != nil {
			continue
		}
		switch m.T {
		case "call":
			reply := In{T: "reply", ID: m.ID}
			if m.Name == "finish" {
				reply.Result, reply.Done = "accepted: the task goes to review", true
			} else {
				reply.Error = "not available in this test"
			}
			b, _ := json.Marshal(reply)
			if _, err := inW.Write(append(b, '\n')); err != nil {
				t.Fatalf("write reply: %v", err)
			}
		case "exit":
			status = m.Status
		}
	}
	<-rc
	return status, lines
}

func containsLine(lines []string, substr string) bool {
	for _, l := range lines {
		if strings.Contains(l, substr) {
			return true
		}
	}
	return false
}

// The mock returns an empty response every other turn, so four empties land across one session
// without ever coming back to back. The guard must count a run, not the session total, or a long
// but healthy session dies.
func TestAgentSurvivesScatteredEmptyResponses(t *testing.T) {
	status, lines := runMockAgent(t, "[flaky] keep working")
	if status != "done" {
		t.Fatalf("status=%q, want done; output:\n%s", status, strings.Join(lines, "\n"))
	}
	if containsLine(lines, "model stopped calling tools") {
		t.Fatalf("scattered empty responses must not stop the session")
	}
}

// A real streak still stops the session, so the guard keeps its purpose.
func TestAgentStopsAfterConsecutiveEmptyResponses(t *testing.T) {
	status, lines := runMockAgent(t, "[stall] never calls a tool")
	if status != "failed" {
		t.Fatalf("status=%q, want failed", status)
	}
	if !containsLine(lines, "model stopped calling tools") {
		t.Fatalf("expected the consecutive-empty guard to fire; output:\n%s", strings.Join(lines, "\n"))
	}
}
