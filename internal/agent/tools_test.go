package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// toolAgent builds a minimal agent for tool tests: bash needs only Workdir and secretVals.
func toolAgent(t *testing.T) *Agent {
	t.Helper()
	a := &Agent{secretVals: map[string]string{}}
	a.init = Init{Workdir: t.TempDir()}
	return a
}

// waitPidGone waits until the process recorded in pidFile has been killed and reaped.
func waitPidGone(t *testing.T, pidFile string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var pid int
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(pidFile); err == nil {
			if p, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && p > 0 {
				pid = p
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatalf("no pid recorded in %s", pidFile)
	}
	for time.Now().Before(deadline) {
		if _, err := os.Stat(fmt.Sprintf("/proc/%d", pid)); os.IsNotExist(err) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("process %d survived the call", pid)
}

// A background process holding the output pipe must not keep the call from returning.
func TestBashReturnsWhenBackgroundProcessHoldsPipe(t *testing.T) {
	a := toolAgent(t)
	pidFile := filepath.Join(a.init.Workdir, "pid")
	start := time.Now()
	out, err := a.bash(context.Background(), fmt.Sprintf("sleep 30 & echo $! > %s; echo done", pidFile), 60)
	el := time.Since(start)
	if err != nil {
		t.Fatalf("bash returned error: %v (out=%q)", err, out)
	}
	if !strings.Contains(out, "done") || !strings.Contains(out, "[exit 0]") {
		t.Fatalf("unexpected output: %q", out)
	}
	if el > 20*time.Second {
		t.Fatalf("call took %v: it waited for the background process", el)
	}
	waitPidGone(t, pidFile)
}

// On timeout the whole process group must die, not just the shell.
func TestBashTimeoutKillsProcessGroup(t *testing.T) {
	a := toolAgent(t)
	pidFile := filepath.Join(a.init.Workdir, "pid")
	start := time.Now()
	out, err := a.bash(context.Background(), fmt.Sprintf("sleep 30 & echo $! > %s; wait", pidFile), 1)
	el := time.Since(start)
	if err != nil {
		t.Fatalf("bash returned error: %v (out=%q)", err, out)
	}
	if el > 10*time.Second {
		t.Fatalf("timeout was not enforced: call took %v", el)
	}
	if !strings.Contains(out, "[exit -1]") || !strings.Contains(out, "timed out") {
		t.Fatalf("expected a kill notice, got %q", out)
	}
	waitPidGone(t, pidFile)
}

// A command that exits on its own still has its leftovers swept before the call returns.
func TestBashSweepsLeftoversAfterReturn(t *testing.T) {
	a := toolAgent(t)
	pidFile := filepath.Join(a.init.Workdir, "pid")
	start := time.Now()
	out, err := a.bash(context.Background(), fmt.Sprintf("sleep 30 >/dev/null 2>&1 & echo $! > %s; echo ok", pidFile), 10)
	el := time.Since(start)
	if err != nil || !strings.Contains(out, "ok") {
		t.Fatalf("err=%v out=%q", err, out)
	}
	if el > 8*time.Second {
		t.Fatalf("call took %v, expected a fast return", el)
	}
	waitPidGone(t, pidFile)
}

// The normal path is unchanged: output plus exit code.
func TestBashNormalCommand(t *testing.T) {
	a := toolAgent(t)
	out, err := a.bash(context.Background(), "echo hi", 10)
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if out != "hi\n\n[exit 0]" {
		t.Fatalf("out=%q", out)
	}
}
