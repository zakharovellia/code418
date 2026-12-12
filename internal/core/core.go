// Package core is the deterministic half of the coordinator: the only DB writer at runtime. It runs the queue,
// leases and reaper, spawns agent processes, answers their core-side tool calls, merges verified work and serves
// the HTTP API. The LLM half (brain.go) only acts through the same functions.
package core

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"code418/internal/agent"
	"code418/internal/attachments"
	"code418/internal/config"
	"code418/internal/db"
	"code418/internal/envx"
	"code418/internal/llm"
	"code418/internal/plugins"
	"code418/internal/prompts"
	"code418/internal/skills"
)

type proc struct {
	sess     *db.Session
	taskID   int64
	role     string
	modelRef string
	workdir  string
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	encMu    sync.Mutex
	status   string // set by the agent's exit message or by the reaper
	lastHB   time.Time
	activity string
	waiting  bool
	done     chan struct{}
}

func (p *proc) send(v any) {
	p.encMu.Lock()
	defer p.encMu.Unlock()
	b, _ := json.Marshal(v)
	_, _ = p.stdin.Write(append(b, '\n'))
}

type Core struct {
	cfg     atomic.Pointer[config.Config] // immutable snapshot; writers publish a new one
	cfgMu   sync.Mutex
	DB      *db.DB
	Exe     string     // binary used to start agents (`<exe> agent`)
	mu      sync.Mutex // procs map and task state transitions
	mergeMu sync.Mutex
	procs   map[string]*proc
	hub     *hub
	brain   chan struct{} // signal; events live in brainQ so a wake is never dropped
	brainMu sync.Mutex
	brainQ  []string

	coordID     atomic.Pointer[string] // current coordinator session
	coordMu     sync.Mutex             // serializes a restart with beginCoordTurn; guards coordCancel
	coordCancel context.CancelFunc     // cancels the in-flight coordinator turn, nil when idle

	tok  tokRing
	pool *plugins.Pool // MCP clients for the coordinator; agents start their own

	sidSeq       atomic.Uint64
	lastPruned   time.Time
	lastDayGate  time.Time
	lastCoordErr string // last coordinator failure already written to the session log
	coordActMu   sync.Mutex
	coordAct     string // what the coordinator is doing, shown on the coordinator pane
}

func New(cfg *config.Config, d *db.DB) *Core {
	exe, _ := os.Executable()
	c := &Core{DB: d, Exe: exe, procs: map[string]*proc{}, hub: newHub(), brain: make(chan struct{}, 1), pool: plugins.NewPool("coordinator")}
	if cfg == nil {
		cfg = config.Default()
	}
	c.cfg.Store(cfg)
	return c
}

// Config returns the current immutable snapshot. Callers must not mutate it; use UpdateConfig for writes.
func (c *Core) Config() *config.Config {
	if p := c.cfg.Load(); p != nil {
		return p
	}
	return config.Default()
}

// UpdateConfig applies fn under the config file lock and publishes the new snapshot. Loading and saving
// inside one lock means a concurrent CLI edit is picked up instead of overwritten.
func (c *Core) UpdateConfig(fn func(*config.Config) error) error {
	c.cfgMu.Lock()
	defer c.cfgMu.Unlock()
	next, err := config.Mutate(fn)
	if err != nil {
		return err
	}
	c.cfg.Store(next)
	return nil
}

// ReloadConfig picks up edits made outside this process and republishes the snapshot.
func (c *Core) ReloadConfig() {
	c.cfgMu.Lock()
	defer c.cfgMu.Unlock()
	if fresh, err := config.Load(); err == nil {
		c.cfg.Store(fresh)
	}
}

// Start recovers from a previous run and launches the reaper and the coordinator loop.
func (c *Core) Start() {
	c.recover()
	c.ensureCoordSession()
	go c.reaper()
	go c.brainLoop()
	c.wake("startup")
}

// recover: sessions marked running belong to a dead core. Their tasks go back to the queue without counting an attempt.
func (c *Core) recover() {
	sess, _ := c.DB.Sessions(`where state = 'running' and role != 'coordinator'`)
	for _, s := range sess {
		c.setSession(s.ID, map[string]any{"state": "killed"})
		if s.TaskID != nil {
			if t, err := c.DB.Task(*s.TaskID); err == nil && t.State == "running" {
				c.setTask(t.ID, map[string]any{"state": "queued"})
				c.event(&t.ID, s.ID, "state", "core restarted: back to queue")
			}
		}
	}
}

// event writes to the append-only log and pushes it to live viewers.
func (c *Core) event(taskID *int64, sessionID, kind, text string) {
	e, err := c.DB.AddEvent(taskID, sessionID, kind, text)
	if err == nil {
		c.hub.publish("log", e)
	}
}

func (c *Core) changed() { c.hub.publish("state", map[string]any{}) }

// setTask and setSession write lifecycle state and log a failed write instead of dropping it silently.
func (c *Core) setTask(id int64, cols map[string]any) {
	if err := c.DB.SetTask(id, cols); err != nil {
		c.event(&id, "", "error", "task state write failed: "+err.Error())
	}
}

func (c *Core) setSession(id string, cols map[string]any) {
	if err := c.DB.SetSession(id, cols); err != nil {
		c.event(nil, id, "error", "session state write failed: "+err.Error())
	}
}

// wake queues an event and nudges brainLoop. Events are kept outside the channel, so a burst while the
// coordinator is busy is not dropped; the channel is only a "there is work" signal.
func (c *Core) wake(ev string) {
	c.brainMu.Lock()
	c.brainQ = append(c.brainQ, ev)
	c.brainMu.Unlock()
	select {
	case c.brain <- struct{}{}:
	default:
	}
	c.changed()
}

func (c *Core) drainEvents() []string {
	c.brainMu.Lock()
	defer c.brainMu.Unlock()
	if len(c.brainQ) == 0 {
		return []string{"tick"}
	}
	out := c.brainQ
	c.brainQ = nil
	return out
}

// clipRunes cuts s to at most n bytes without splitting a UTF-8 rune.
func clipRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func (c *Core) setCoordActivity(s string) {
	c.coordActMu.Lock()
	c.coordAct = s
	c.coordActMu.Unlock()
}

func (c *Core) coordActivity() string {
	c.coordActMu.Lock()
	defer c.coordActMu.Unlock()
	return c.coordAct
}

func (c *Core) running() int {
	n := 0
	for _, p := range c.procs {
		if p.status == "" {
			n++
		}
	}
	return n
}

func (c *Core) newSessionID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "s-" + hex.EncodeToString(b)
}

// spawn starts an agent process. With resume, the session continues from its JSONL.
func (c *Core) spawn(t *db.Task, role, modelRef, brief string, resume *db.Session, resumeResult *llm.Block) (*proc, error) {
	if err := spawneableBudget(t); err != nil {
		return nil, err
	}
	spec, model, err := llm.Resolve(c.Config(), c.DB, modelRef)
	if err != nil {
		return nil, err
	}
	repo := c.Config().Repos[t.Repo]
	sid := ""
	if resume != nil {
		sid = resume.ID
	} else {
		sid = c.newSessionID()
	}
	jsonl := filepath.Join(config.DataDir(), "sessions", sid+".jsonl")
	taskBlock := fmt.Sprintf("Task %s in repo %s (base branch %s). Worktree: %s.",
		t.Key, t.Repo, repo.BaseBranch(), deref(t.Worktree))
	system, err := prompts.Render(c.DB, role, map[string]string{"task": taskBlock})
	if err != nil {
		return nil, err
	}
	tools := agent.WorkerTools
	plugs, notes := plugins.ForRole(c.Config(), c.DB, role)
	for _, n := range notes {
		c.event(&t.ID, "", "error", n)
	}
	cfg := c.Config()
	var attachDir string
	if role == "worker" {
		if _, ok := c.repoToken(t.Repo); ok {
			brief += "\n\nRepository credentials: for git fetch/pull that needs authentication, this repo's PAT is available to bash as {{secret:git_token}} (never print it)."
		}
		files, err := attachments.Materialize(c.DB, t.ID, t.Key)
		if err != nil {
			return nil, err
		}
		if len(files) > 0 {
			attachDir = filepath.Dir(files[0].Path)
			// Appended here, not in DefaultBrief: a coordinator-written brief must carry the files too.
			brief += "\nAttached files from the operator (read-only; read_file accepts these absolute paths):"
			for _, f := range files {
				brief += fmt.Sprintf("\n- %s (%d bytes)", f.Path, f.Size)
			}
			brief += "\n"
		}
	}
	readRoots := []string{skills.Root()}
	if attachDir != "" {
		readRoots = append(readRoots, attachDir)
	}
	init := agent.Init{
		SessionID: sid, TaskID: t.ID, Role: role, ModelRef: modelRef, Model: model, Spec: spec, System: system, Brief: brief,
		Resume: resume != nil, ResumeResult: resumeResult, Workdir: deref(t.Worktree), BaseBranch: repo.BaseBranch(),
		ReadRoots: readRoots, Tools: tools, Plugins: plugs, MaxSteps: cfg.MaxSteps,
		Params: cfg.ModelParams[modelRef], Window: cfg.ContextWindows[modelRef], BudgetUSD: t.BudgetUSD - t.SpentUSD, Price: cfg.Prices[modelRef], JSONL: jsonl,
	}
	cmd := exec.Command(c.Exe, "agent")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // own process group: the reaper kills the agent and its children together
	cmd.Dir = init.Workdir
	cmd.Env = envx.Safe() // the agent gets no master key and no provider keys; its provider spec travels over the pipe
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	stderr, _ := cmd.StderrPipe()

	// Reserve the session id before starting: a second spawn for the same session must not truncate the JSONL.
	c.mu.Lock()
	if _, exists := c.procs[sid]; exists {
		c.mu.Unlock()
		return nil, fmt.Errorf("session %s is already running", sid)
	}
	c.mu.Unlock()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &proc{taskID: t.ID, role: role, modelRef: modelRef, workdir: init.Workdir, cmd: cmd, stdin: stdin, lastHB: time.Now(), done: make(chan struct{})}
	pid := int64(cmd.Process.Pid)
	if resume != nil {
		p.sess = resume
		c.setSession(sid, map[string]any{"state": "running", "pid": pid, "heartbeat_at": db.Now()})
	} else {
		tid := t.ID
		p.sess = &db.Session{ID: sid, TaskID: &tid, Role: role, Model: modelRef, JSONLPath: jsonl, State: "running", TTLs: int64(cfg.LeaseTTLSec)}
		if err := c.DB.InsertSession(p.sess); err != nil {
			_ = cmd.Process.Kill()
			return nil, err
		}
		c.setSession(sid, map[string]any{"pid": pid})
	}
	c.mu.Lock()
	c.procs[sid] = p
	c.mu.Unlock()
	p.send(init)
	errDone := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			c.event(&p.taskID, sid, "error", sc.Text())
		}
		close(errDone)
	}()
	go func() {
		c.readAgent(p, stdout) // read to EOF before Wait: Wait closes the pipes
		<-errDone
		_ = cmd.Wait()
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // leftovers of the agent's commands share its process group
		close(p.done)
		c.onExit(p)
	}()
	verb := "started"
	if resume != nil {
		verb = "resumed"
	}
	c.event(&t.ID, sid, "state", fmt.Sprintf("%s %s on %s", role, verb, modelRef))
	return p, nil
}

// spawneableBudget refuses a session whose task has already spent its budget. Passing a negative
// remaining amount to the agent would switch its spend check off.
func spawneableBudget(t *db.Task) error {
	if t.BudgetUSD <= 0 {
		return nil // no cap configured
	}
	if t.SpentUSD >= t.BudgetUSD {
		return fmt.Errorf("budget exhausted ($%.2f of $%.2f): raise the task budget with :budget or POST /api/tasks/<key>/budget before retrying", t.SpentUSD, t.BudgetUSD)
	}
	return nil
}

func (c *Core) readAgent(p *proc, r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var m agent.Out
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		switch m.T {
		case "hb":
			c.mu.Lock()
			p.lastHB = time.Now()
			c.mu.Unlock()
			c.setSession(p.sess.ID, map[string]any{"heartbeat_at": db.Now()})
		case "log":
			if m.Kind == "tool" {
				c.mu.Lock()
				p.activity = m.Text
				c.mu.Unlock()
			}
			c.event(&p.taskID, p.sess.ID, m.Kind, m.Text)
		case "usage":
			c.tok.add(m.OutTok)
			_, _ = c.DB.Exec(`update sessions set tokens_in = tokens_in + ?, tokens_out = tokens_out + ?, cost_usd = cost_usd + ?, heartbeat_at = ? where id = ?`,
				m.In, m.OutTok, m.Cost, db.Now(), p.sess.ID)
			if m.Cost > 0 {
				_ = c.DB.AddUsage(p.sess.ID, m.Cost)
			}
			_, _ = c.DB.Exec(`update tasks set spent_usd = spent_usd + ? where id = ?`, m.Cost, p.taskID)
			c.mu.Lock()
			p.lastHB = time.Now()
			c.mu.Unlock()
		case "call":
			go c.handleCall(p, m)
		case "exit":
			c.mu.Lock()
			if p.status == "" {
				p.status = m.Status
			}
			c.mu.Unlock()
		}
	}
}

func (c *Core) reply(p *proc, id string, result string, err error) {
	c.replyDone(p, id, result, err, false)
}

// replyDone answers a core-side call. done tells the agent that the core accepted its `finish`,
// so completion is a field, not a string prefix match on the reply text.
func (c *Core) replyDone(p *proc, id string, result string, err error, done bool) {
	r := agent.In{T: "reply", ID: id, Result: result, Done: done}
	if err != nil {
		r.Error = err.Error()
	}
	p.send(r)
}

// onExit runs once per process. Status decides what happens to the task.
func (c *Core) onExit(p *proc) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.procs, p.sess.ID)
	status := p.status
	if status == "" {
		status = "crashed"
	}
	switch status {
	case "hibernated":
		c.setSession(p.sess.ID, map[string]any{"state": "hibernated", "pid": nil})
	case "done":
		c.setSession(p.sess.ID, map[string]any{"state": "done", "pid": nil})
	case "aborted":
		c.setSession(p.sess.ID, map[string]any{"state": "killed", "pid": nil})
	default: // failed, crashed, lease_expired
		c.setSession(p.sess.ID, map[string]any{"state": "killed", "pid": nil})
		if t, err := c.DB.Task(p.taskID); err == nil && t.State == "running" {
			c.failAttempt(t, p.sess.ID, fmt.Sprintf("%s %s: %s", p.role, p.sess.ID, status))
		}
	}
	c.event(&p.taskID, p.sess.ID, "state", p.role+" exited: "+status)
	c.wake("agent_settled " + p.sess.ID + " " + status)
}

// failAttempt: a second failure escalates the model; when attempts reach max_attempts (config, default 5)
// the task goes to failed and to the human. Caller holds c.mu.
func (c *Core) failAttempt(t *db.Task, sessionID, reason string) {
	attempts := t.Attempts + 1
	limit := c.Config().MaxAttempts
	if limit < 1 {
		limit = 3
	}
	cols := map[string]any{"attempts": attempts, "last_report": reason, "state": "queued"}
	if attempts >= limit {
		cols["state"] = "failed"
		_, _ = c.DB.InsertQuestion(&db.Question{TaskID: t.ID, SessionID: sessionID, Kind: "failed",
			Text: fmt.Sprintf("%s failed %d times. Last: %s", t.Key, attempts, reason), Options: []string{"retry", "leave failed"}})
		c.notify("failed", t.Key, reason)
	} else if attempts >= 2 && t.ModelTier+1 < len(c.WorkerModels()) {
		cols["model_tier"] = t.ModelTier + 1
	}
	c.setTask(t.ID, cols)
	c.event(&t.ID, sessionID, "state", fmt.Sprintf("attempt %d failed → %s", attempts, cols["state"]))
}

// reaper kills agents whose lease (heartbeat) expired: SIGKILL to the whole process group.
// It also prunes the append-only log once a day, so a long-running instance does not grow without bound.
func (c *Core) reaper() {
	for range time.Tick(2 * time.Second) {
		ttl := time.Duration(c.Config().LeaseTTLSec) * time.Second
		c.mu.Lock()
		for _, p := range c.procs {
			if p.status == "" && time.Since(p.lastHB) > ttl {
				p.status = "lease_expired"
				_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
				c.event(&p.taskID, p.sess.ID, "trigger", "lease_expired: reaper killed pgid "+fmt.Sprint(p.cmd.Process.Pid))
			}
		}
		c.mu.Unlock()
		if time.Since(c.lastPruned) > 6*time.Hour {
			c.lastPruned = time.Now()
			if n, err := c.DB.PruneEvents(30); err == nil && n > 0 {
				c.event(nil, "", "state", fmt.Sprintf("pruned %d old log lines and finished sessions", n))
			}
		}
		if time.Since(c.lastDayGate) > time.Minute {
			c.lastDayGate = time.Now()
			if !c.overDayBudget() {
				c.clearDayBudgetGates()
			}
		}
	}
}

func (c *Core) kill(p *proc) {
	p.send(agent.In{T: "abort"})
	go func() {
		select {
		case <-p.done:
		case <-time.After(3 * time.Second):
			_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		}
	}()
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// tokRing counts output tokens over the last minute for the THROUGHPUT metric.
type tokRing struct {
	mu  sync.Mutex
	buf []struct {
		t time.Time
		n int64
	}
}

func (r *tokRing) add(n int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.buf = append(r.buf, struct {
		t time.Time
		n int64
	}{time.Now(), n})
}

func (r *tokRing) perSec() float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	cut := time.Now().Add(-time.Minute)
	var keep = r.buf[:0]
	var sum int64
	for _, x := range r.buf {
		if x.t.After(cut) {
			keep = append(keep, x)
			sum += x.n
		}
	}
	r.buf = keep
	return float64(sum) / 60
}
