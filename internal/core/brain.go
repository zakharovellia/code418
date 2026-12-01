package core

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"code418/internal/db"
	"code418/internal/llm"
	"code418/internal/plugins"
	"code418/internal/prompts"
	"code418/internal/skills"
)

// coordSession returns the current coordinator session id (empty only before Start/ensureCoordSession).
func (c *Core) coordSession() string {
	if p := c.coordID.Load(); p != nil {
		return *p
	}
	return ""
}

func (c *Core) setCoordSession(id string) { c.coordID.Store(&id) }

// ensureCoordSession adopts the newest running coordinator session (it survives a core restart) or creates one.
func (c *Core) ensureCoordSession() {
	if c.coordSession() != "" {
		return
	}
	// The newest running row wins; any earlier ones are leftovers of a crash mid-restart and get closed.
	if sess, _ := c.DB.Sessions(`where role = 'coordinator' and state = 'running' order by created_at desc, id desc`); len(sess) > 0 {
		c.setCoordSession(sess[0].ID)
		for _, s := range sess[1:] {
			c.setSession(s.ID, map[string]any{"state": "done"})
		}
		return
	}
	sid, err := c.createCoordSession()
	if err != nil {
		c.event(nil, "", "error", "cannot create the coordinator session: "+err.Error())
		return
	}
	c.setCoordSession(sid)
}

func (c *Core) createCoordSession() (string, error) {
	sid := c.newSessionID()
	err := c.DB.InsertSession(&db.Session{ID: sid, Role: "coordinator", Model: first(c.Config().Models["coordinator"]), JSONLPath: "", State: "running", TTLs: 0})
	if err != nil {
		return "", err
	}
	return sid, nil
}

// beginCoordTurn registers a cancelable context for a new turn and returns the session it belongs to.
// The session is read under coordMu, so a concurrent restart either cancels this turn or lands first.
func (c *Core) beginCoordTurn() (context.Context, context.CancelFunc, string) {
	ctx, cancel := context.WithCancel(context.Background())
	c.coordMu.Lock()
	c.coordCancel = cancel
	sid := c.coordSession()
	c.coordMu.Unlock()
	return ctx, cancel, sid
}

func (c *Core) endCoordTurn(cancel context.CancelFunc) {
	cancel()
	c.coordMu.Lock()
	c.coordCancel = nil
	c.coordMu.Unlock()
}

// RestartCoordinator closes the current coordinator session and opens a fresh one. Workers keep running.
// Pending events stay queued; the fresh turn handles them together with the restart wake.
func (c *Core) RestartCoordinator() (string, error) {
	sid, err := c.createCoordSession()
	if err != nil {
		return "", err
	}
	c.coordMu.Lock()
	old := c.coordSession()
	cancel := c.coordCancel
	c.coordCancel = nil
	c.setCoordSession(sid)
	if old != "" {
		c.setSession(old, map[string]any{"state": "done", "pid": nil})
		if _, err := c.DB.Exec(`update questions set session_id = ? where session_id = ? and state = 'open'`, sid, old); err != nil {
			c.event(nil, sid, "error", "moving open questions to the fresh session: "+err.Error())
		}
	}
	c.coordMu.Unlock()
	if cancel != nil {
		cancel() // stop the in-flight turn; brainLoop drops it on ctx.Err()
	}
	c.mu.Lock()
	c.lastCoordErr = ""
	c.mu.Unlock()
	c.setCoordActivity("restarted · clean session")
	c.event(nil, sid, "state", "coordinator restarted: clean session "+sid)
	c.wake("restart")
	return sid, nil
}

// brainLoop wakes on events, batches them for a moment and runs one coordinator turn.
// Mode "rules" is deterministic; mode "llm" asks the model and falls back to rules when the model is unavailable.
func (c *Core) brainLoop() {
	for range c.brain {
		events := c.drainEvents()
		c.ReloadConfig() // pick up CLI edits without a restart
		c.setCoordActivity("turn: " + strings.Join(events, "; "))
		ctx, cancel, sid := c.beginCoordTurn()
		var err error
		if c.Config().Coordinator.Mode == "llm" {
			err = c.llmTurnAny(ctx, sid, events)
		} else {
			c.rulesTurn(ctx)
		}
		cancelled := ctx.Err() != nil
		c.endCoordTurn(cancel)
		if cur := c.coordSession(); cur != "" && cur != sid {
			// A restart landed mid-turn; re-home a question this turn inserted after the restart moved them.
			if _, err := c.DB.Exec(`update questions set session_id = ? where session_id = ? and state = 'open'`, cur, sid); err != nil {
				c.event(nil, cur, "error", "moving open questions to the fresh session: "+err.Error())
			}
		}
		if cancelled {
			// A restart cancelled this turn; the restart already queued its own wake and the events stay queued.
			continue
		}
		if err != nil {
			c.coordError(err)
			c.rulesTurn(ctx)
		}
		c.setCoordActivity("idle · waiting for events")
		c.changed()
	}
}

// llmTurnAny walks the coordinator ladder (config models.coordinator, weakest/cheapest first).
// Only when every ref failed does the turn degrade to rules.
func (c *Core) llmTurnAny(ctx context.Context, sid string, events []string) error {
	refs := c.Config().Models["coordinator"]
	if len(refs) == 0 {
		return fmt.Errorf("no coordinator model configured")
	}
	errs := make([]string, 0, len(refs))
	for _, ref := range refs {
		if ctx.Err() != nil {
			return ctx.Err() // a restart cancelled the turn; do not walk the rest of the ladder
		}
		err := c.llmTurn(ctx, sid, ref, events)
		if err == nil {
			return nil
		}
		errs = append(errs, ref+": "+err.Error())
	}
	return fmt.Errorf("all coordinator models failed: %s", strings.Join(errs, "; "))
}

// coordError logs a coordinator failure once per distinct message: a broken provider fires on every
// event, and repeating the same line buries the rest of the session log.
func (c *Core) coordError(err error) {
	msg := "coordinator model unavailable, using rules: " + err.Error()
	c.mu.Lock()
	same := msg == c.lastCoordErr
	c.lastCoordErr = msg
	c.mu.Unlock()
	if same {
		return
	}
	c.event(nil, c.coordSession(), "error", msg)
}

func first(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}

// rulesTurn has no model to read diffs: work the worker finished (commits on the branch) is merged,
// then free slots are filled from the queue by priority.
func (c *Core) rulesTurn(ctx context.Context) {
	review, _ := c.DB.Tasks(`where state = 'review' order by priority, id`)
	for _, t := range review {
		if ctx.Err() != nil {
			return
		}
		msg, err := c.Decide(t.Key, true, "rules mode: merged without a model review")
		if err != nil {
			c.event(&t.ID, c.coordSession(), "error", "review: "+err.Error())
		} else {
			c.event(&t.ID, c.coordSession(), "tool", "review_task "+t.Key+" approve → "+msg)
		}
	}
	queued, _ := c.DB.Tasks(`where state = 'queued' order by priority, id`)
	for _, t := range queued {
		if ctx.Err() != nil {
			return
		}
		if c.freeSlotsLocked() <= 0 {
			return
		}
		if err := c.RequestWorker(t.Key, "", ""); err != nil {
			c.event(&t.ID, c.coordSession(), "error", "request_worker: "+err.Error())
		} else {
			c.event(&t.ID, c.coordSession(), "tool", "request_worker "+t.Key)
		}
	}
}

func (c *Core) freeSlotsLocked() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.freeSlots()
}

func (c *Core) stateSnapshot() string {
	var b strings.Builder
	tasks, _ := c.DB.Tasks(`where state not in ('merged','aborted') order by priority, id`)
	fmt.Fprintf(&b, "Slots: %d free of %d.\n", c.freeSlotsLocked(), c.Config().Slots)
	fmt.Fprintf(&b, "Worker models (weakest first, never your own family): %s\n", strings.Join(c.WorkerModels(), ", "))
	if qs, err := c.DB.Questions(`where state = 'open' order by id`); err == nil && len(qs) > 0 {
		b.WriteString("Open questions waiting for the human:\n")
		for _, q := range qs {
			fmt.Fprintf(&b, "- %s [%s] task=%s: %s\n", q.Key, q.Kind, q.TaskKey, q.Text)
		}
	}
	if len(tasks) == 0 {
		b.WriteString("No open tasks.\n")
	}
	for _, t := range tasks {
		fmt.Fprintf(&b, "- %s [%s] P%d repo=%s attempts=%d tier=%d: %s\n", t.Key, t.State, t.Priority, t.Repo, t.Attempts, t.ModelTier, t.Title)
	}
	c.mu.Lock()
	for _, p := range c.procs {
		fmt.Fprintf(&b, "- agent %s %s on %s (%s): %s\n", p.sess.ID, p.role, db.TaskKey(p.taskID), p.modelRef, p.activity)
	}
	c.mu.Unlock()
	return b.String()
}

var coordTools = []llm.Tool{
	{Name: "list_queue", Description: "Queued tasks and free slots.", InputSchema: obj(nil)},
	{Name: "get_task_context", Description: "Full text of a task, its state, attempts and the last worker/review report.", InputSchema: obj(map[string]any{"task_key": str}, "task_key")},
	{Name: "request_worker", Description: "Start a fresh worker on a queued task. brief must stand alone: goal, scope, how to verify, what to report. model is optional (<provider>/<model>); default follows the task's tier.",
		InputSchema: obj(map[string]any{"task_key": str, "brief": str, "model": str}, "task_key", "brief")},
	{Name: "get_diff", Description: "For a task in review: the worker's report with its evidence and the full diff against the base branch.", InputSchema: obj(map[string]any{"task_key": str}, "task_key")},
	{Name: "review_task", Description: "Decide on a task in review. approve → the core verifies again and merges; changes → back to the queue with your notes for a fresh worker. Request changes only for problems you can show (a failing command, a concrete bug in the diff), not for style.",
		InputSchema: obj(map[string]any{"task_key": str, "verdict": map[string]any{"type": "string", "enum": []string{"approve", "changes"}}, "notes": str}, "task_key", "verdict", "notes")},
	{Name: "split_task", Description: "Split a queued task into independent subtasks.",
		InputSchema: obj(map[string]any{"task_key": str, "subtasks": map[string]any{"type": "array", "items": obj(map[string]any{"title": str, "body": str}, "title")}}, "task_key", "subtasks")},
	{Name: "steer", Description: "Send a message to a running agent.", InputSchema: obj(map[string]any{"session_id": str, "text": str}, "session_id", "text")},
	{Name: "escalate", Description: "Ask the human a decision agents must not make.", InputSchema: obj(map[string]any{"task_key": str, "question": str, "options": map[string]any{"type": "array", "items": str}}, "task_key", "question", "options")},
	{Name: "abort", Description: "Stop a task's agents and mark it aborted.", InputSchema: obj(map[string]any{"task_key": str}, "task_key")},
	{Name: "load_skill", Description: "Load a skill from your catalog by name.", InputSchema: obj(map[string]any{"name": str}, "name")},
	{Name: "read_file", Description: "Read a file inside a skill directory (absolute path from load_skill).", InputSchema: obj(map[string]any{"path": str}, "path")},
	{Name: "finish_turn", Description: "End this turn.", InputSchema: obj(map[string]any{"note": str})},
}

var str = map[string]any{"type": "string"}

func obj(props map[string]any, req ...string) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	return map[string]any{"type": "object", "properties": props, "required": req}
}

func (c *Core) llmTurn(ctx context.Context, sid, ref string, events []string) error {
	spec, model, err := llm.Resolve(c.Config(), c.DB, ref)
	if err != nil {
		return err
	}
	prov, err := llm.New(spec)
	if err != nil {
		return err
	}
	system, err := prompts.Render(c.DB, "coordinator", map[string]string{"state": c.stateSnapshot(), "events": "- " + strings.Join(events, "\n- ")})
	if err != nil {
		return err
	}
	tools := append([]llm.Tool{}, coordTools...)
	ptools, notes := c.pool.Tools(c.Config(), c.DB)
	for _, n := range notes {
		c.event(nil, sid, "error", n)
	}
	pnames := make([]string, 0, len(ptools))
	for n := range ptools {
		pnames = append(pnames, n)
	}
	sort.Strings(pnames) // stable tool order keeps the prompt cacheable
	for _, name := range pnames {
		t := ptools[name]
		schema := t.InputSchema
		if schema == nil {
			schema = obj(nil)
		}
		tools = append(tools, llm.Tool{Name: name, Description: "[plugin] " + t.Description, InputSchema: schema})
	}
	msgs := []llm.Msg{{Role: "user", Content: []llm.Block{{Type: "text", Text: "Handle the new events."}}}}
	for step := 0; step < 12; step++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		tctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		resp, err := prov.Chat(tctx, llm.Request{Model: model, System: system, Messages: msgs, Tools: tools, Params: c.Config().ModelParams[ref], Window: c.Config().ContextWindows[ref]})
		cancel()
		if err != nil {
			return err
		}
		cost := llm.Cost(c.Config(), ref, resp.In, resp.Out)
		c.tok.add(resp.Out)
		_, _ = c.DB.Exec(`update sessions set tokens_in = tokens_in + ?, tokens_out = tokens_out + ?, cost_usd = cost_usd + ?, model = ? where id = ?`, resp.In, resp.Out, cost, ref, sid)
		msgs = append(msgs, llm.Msg{Role: "assistant", Content: resp.Content})
		var results []llm.Block
		end := true
		for _, b := range resp.Content {
			if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
				c.event(nil, sid, "text", b.Text)
			}
			if b.Type != "tool_use" {
				continue
			}
			if b.Name == "finish_turn" {
				c.event(nil, sid, "state", "agent_settled")
				return nil
			}
			end = false
			if ctx.Err() != nil {
				return ctx.Err() // a restart cancelled the turn; run no further tool calls
			}
			c.event(nil, sid, "tool", b.Name+" "+string(b.Input))
			out, err := c.coordTool(ctx, sid, b.Name, b.Input)
			res := llm.Block{Type: "tool_result", ToolUseID: b.ID, Content: out}
			if err != nil {
				res.Content, res.IsError = "error: "+err.Error(), true
			}
			c.event(nil, sid, "result", res.Content)
			results = append(results, res)
		}
		if end {
			return nil
		}
		msgs = append(msgs, llm.Msg{Role: "user", Content: results})
	}
	return nil
}

func (c *Core) coordTool(ctx context.Context, sid, name string, raw json.RawMessage) (string, error) {
	var in map[string]any
	_ = json.Unmarshal(raw, &in)
	s := func(k string) string { v, _ := in[k].(string); return v }
	switch name {
	case "list_queue":
		return c.stateSnapshot(), nil
	case "get_task_context":
		t, err := c.DB.TaskByKey(s("task_key"))
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s [%s] repo=%s attempts=%d tier=%d budget=$%.2f spent=$%.2f\nTitle: %s\n\n%s\n\nLast report:\n%s",
			t.Key, t.State, t.Repo, t.Attempts, t.ModelTier, t.BudgetUSD, t.SpentUSD, t.Title, t.Body, deref(t.LastReport)), nil
	case "request_worker":
		return "started", c.RequestWorker(s("task_key"), s("model"), s("brief"))
	case "get_diff":
		return c.ReviewDiff(s("task_key"))
	case "review_task":
		return c.Decide(s("task_key"), s("verdict") == "approve", s("notes"))
	case "split_task":
		var subs []db.NewTask
		raw, _ := in["subtasks"].([]any)
		for _, x := range raw {
			m, _ := x.(map[string]any)
			title, _ := m["title"].(string)
			if strings.TrimSpace(title) == "" {
				continue
			}
			body, _ := m["body"].(string)
			subs = append(subs, db.NewTask{Title: title, Body: body})
		}
		if len(subs) == 0 {
			return "", fmt.Errorf("subtasks must each have a non-empty title")
		}
		ts, err := c.SplitTask(s("task_key"), subs)
		var keys []string
		for _, t := range ts {
			keys = append(keys, t.Key)
		}
		return "created " + strings.Join(keys, ", "), err
	case "steer":
		return "sent", c.Steer(s("session_id"), s("text"))
	case "escalate":
		t, err := c.DB.TaskByKey(s("task_key"))
		if err != nil {
			return "", err
		}
		var opts []string
		raw, _ := in["options"].([]any)
		for _, o := range raw {
			opts = append(opts, fmt.Sprint(o))
		}
		q, err := c.DB.InsertQuestion(&db.Question{TaskID: t.ID, SessionID: sid, Kind: "decision", Text: s("question"), Options: opts})
		if err != nil {
			return "", err
		}
		_, _ = c.DB.SetTaskIf(t.ID, map[string]any{"state": "gate"}, "queued")
		c.event(&t.ID, sid, "gate", fmt.Sprintf("%s [decision] %s", q.Key, q.Text))
		c.notify("question", t.Key, q.Text)
		return "asked " + q.Key, nil
	case "abort":
		return "aborted", c.Abort(s("task_key"))
	case "load_skill":
		body, _, err := skills.Load(c.DB, s("name"), "coordinator")
		return body, err
	case "read_file":
		p, err := filepath.Abs(s("path"))
		if err != nil {
			return "", err
		}
		rel, err := filepath.Rel(skills.Root(), p)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("path is outside the skills directory")
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return "", err
		}
		text := string(b)
		if len(text) > 40000 {
			text = clipRunes(text, 40000) + "\n… [truncated]"
		}
		return text, nil
	}
	if strings.Contains(name, plugins.Sep) {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		return c.pool.Call(pctx, name, raw)
	}
	return "", fmt.Errorf("unknown tool %s", name)
}
