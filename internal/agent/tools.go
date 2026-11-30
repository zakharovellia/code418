package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"code418/internal/envx"
	"code418/internal/secrets"
)

// expandHandles rewrites {{secret:name}} into ${ENV} expansion. Inside single quotes the handle becomes
// '"${ENV}"', which closes and reopens the quote so bash still expands it.
func expandHandles(cmd string, varOf func(string) string) string {
	var b strings.Builder
	single, double, escaped := false, false, false
	for i := 0; i < len(cmd); {
		if !escaped && cmd[i] == '\\' && !single {
			escaped = true
			b.WriteByte(cmd[i])
			i++
			continue
		}
		if escaped {
			escaped = false
			b.WriteByte(cmd[i])
			i++
			continue
		}
		switch cmd[i] {
		case '\'':
			if !double {
				single = !single
			}
			b.WriteByte(cmd[i])
			i++
			continue
		case '"':
			if !single {
				double = !double
			}
			b.WriteByte(cmd[i])
			i++
			continue
		}
		if strings.HasPrefix(cmd[i:], "{{secret:") {
			if loc := secrets.HandleRE.FindStringIndex(cmd[i:]); loc != nil && loc[0] == 0 {
				h := cmd[i : i+loc[1]]
				name := secrets.HandleRE.FindStringSubmatch(h)[1]
				ref := "${" + varOf(name) + "}"
				if single {
					b.WriteString(`'"` + ref + `"'`)
				} else {
					b.WriteString(ref)
				}
				i += loc[1]
				continue
			}
		}
		b.WriteByte(cmd[i])
		i++
	}
	return b.String()
}

func obj(props map[string]any, required ...string) map[string]any {
	return map[string]any{"type": "object", "properties": props, "required": required}
}

var str = map[string]any{"type": "string"}
var integer = map[string]any{"type": "integer"}

const maxOut = 20000

func clip(s string) string {
	if len(s) <= maxOut {
		return s
	}
	h := maxOut / 2
	for h > 0 && !utf8.RuneStart(s[h]) {
		h--
	}
	tail := len(s) - h
	for tail < len(s) && !utf8.RuneStart(s[tail]) {
		tail++
	}
	return s[:h] + fmt.Sprintf("\n… [%d bytes cut] …\n", len(s)-maxOut) + s[tail:]
}

// inside reports whether p is inside one of roots (after resolving).
func inside(p string, roots ...string) bool {
	for _, r := range roots {
		if rel, err := filepath.Rel(r, p); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
			return true
		}
	}
	return false
}

// evalPath resolves symlinks in the longest existing prefix of p. A lexical check alone lets a worker
// create a symlink inside the worktree and read or write its target; resolving closes that hole.
func evalPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
		return filepath.Join(dir, filepath.Base(p))
	}
	return p
}

func (a *Agent) resolve(p string, write bool) (string, error) {
	if !filepath.IsAbs(p) {
		p = filepath.Join(a.init.Workdir, p)
	}
	p = evalPath(filepath.Clean(p))
	roots := []string{evalPath(a.init.Workdir)}
	if !write {
		for _, r := range a.init.ReadRoots {
			roots = append(roots, evalPath(r))
		}
	}
	if write {
		if !inside(p, roots...) {
			return "", fmt.Errorf("writes are allowed only inside the worktree")
		}
	} else if !inside(p, roots...) {
		return "", fmt.Errorf("path is outside the worktree and skill directories")
	}
	return p, nil
}

func (a *Agent) git(ctx context.Context, args ...string) (string, error) {
	c := exec.CommandContext(ctx, "git", args...)
	c.Dir = a.init.Workdir
	out, err := c.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s", strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

// bash swaps {{secret:x}} handles for env vars. Values come from the core, live only in this process,
// and are redacted from the output before it reaches the model or the log.
func (a *Agent) bash(ctx context.Context, command string, timeoutS int) (string, error) {
	env := envx.Safe()
	if names := secrets.HandleRE.FindAllStringSubmatch(command, -1); len(names) > 0 {
		var list []string
		for _, m := range names {
			list = append(list, m[1])
		}
		vals, err := a.secretEnv(list)
		if err != nil {
			return "", err
		}
		for name, v := range vals {
			a.secretVals[name] = v
			env = append(env, secrets.EnvName(name)+"="+v)
		}
		// Handles become ${ENV} expansions, so the value never appears in the command text or the log.
		command = expandHandles(command, secrets.EnvName)
	}
	if timeoutS <= 0 || timeoutS > 3600 {
		timeoutS = 600
	}
	cctx, cancel := context.WithTimeout(ctx, time.Duration(timeoutS)*time.Second)
	defer cancel()
	c := exec.CommandContext(cctx, "bash", "-lc", command)
	c.Dir = a.init.Workdir
	c.Env = env
	// The command runs in its own process group: commands here routinely leave background servers
	// and forked subshells behind, and such a leftover inherits the output pipe. Once the shell
	// itself exits, the default context kill hits a dead pid and Wait blocks on the pipe forever.
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error {
		if c.Process != nil {
			_ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	// If the shell exits while a spawned process keeps the output pipe open, do not wait on it
	// forever: close the pipes after a short grace period and return what was captured.
	c.WaitDelay = 5 * time.Second
	var buf bytes.Buffer
	c.Stdout, c.Stderr = &buf, &buf
	err := c.Run()
	if c.Process != nil {
		// Sweep the group: kill whatever the command left running (servers, orphaned subshells).
		_ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
	}
	out := secrets.Redact(buf.String(), a.secretVals)
	code := 0
	var ee *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		code = ee.ExitCode()
	case errors.Is(err, exec.ErrWaitDelay):
		// The command itself finished; only a leftover held the output pipe past the grace period.
		if c.ProcessState != nil {
			code = c.ProcessState.ExitCode()
		}
	default:
		return clip(out), err
	}
	msg := fmt.Sprintf("%s\n[exit %d]", out, code)
	if cctx.Err() == context.DeadlineExceeded {
		msg += fmt.Sprintf("\n[timed out after %ds: the command and its process group were killed]", timeoutS)
	}
	return clip(msg), nil
}
