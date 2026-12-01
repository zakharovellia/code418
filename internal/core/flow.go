package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"code418/internal/agent"
	"code418/internal/config"
	"code418/internal/db"
	"code418/internal/gitx"
	"code418/internal/llm"
	"code418/internal/secrets"
	"code418/internal/skills"
)

// ---- core-side tools called by agents

func repoTokenAlias(name string) bool {
	n := strings.ToLower(name)
	n = strings.NewReplacer("_", "", "-", "", ".", "", " ", "").Replace(n)
	switch n {
	case "token", "pat", "github", "gitlab", "gh", "ghe",
		"ghtoken", "ghpat", "gittoken", "gitpat", "repotoken", "repopat",
		"githubtoken", "githubpat", "githubaccesstoken", "githubpersonalaccesstoken",
		"gitlabtoken", "gitlabpat", "gitlabaccesstoken", "personalaccesstoken",
		"accesstoken", "gitcredential", "gitcredentials":
		return true
	}
	return false
}

func (c *Core) repoToken(repo string) (string, bool) {
	v, ok, _ := secrets.Get(c.DB, "token", secrets.RepoScope(repo))
	return v, ok
}

func (c *Core) handleCall(p *proc, m agent.Out) {
	var in map[string]any
	_ = json.Unmarshal(m.Input, &in)
	s := func(k string) string { v, _ := in[k].(string); return v }
	t, err := c.DB.Task(p.taskID)
	if err != nil {
		c.reply(p, m.ID, "", err)
		return
	}
	switch m.Name {
	case "secret_env":
		names, _ := in["names"].([]any)
		env := map[string]string{}
		for _, n := range names {
			name := fmt.Sprint(n)
			if repoTokenAlias(name) {
				if v, ok := c.repoToken(t.Repo); ok {
					env[name] = v
					c.event(&t.ID, p.sess.ID, "secret", "used the repository credential as "+name)
					continue
				}
			}
			v, ok, err := secrets.ForTask(c.DB, name, t.ID)
			if err != nil || !ok {
				c.reply(p, m.ID, "", fmt.Errorf("secret %q is not set for %s: call request_secret first", name, t.Key))
				return
			}
			env[name] = v
			c.event(&t.ID, p.sess.ID, "secret", "used secret "+name)
		}
		p.send(agent.In{T: "reply", ID: m.ID, Env: env})
	case "load_skill":
		body, _, err := skills.Load(c.DB, s("name"), p.role)
		c.reply(p, m.ID, body, err)
	case "ask_human":
		var opts []string
		raw, _ := in["options"].([]any)
		for _, o := range raw {
			opts = append(opts, fmt.Sprint(o))
		}
		c.pause(p, t, m.ID, &db.Question{Kind: "decision", Text: s("question"), Options: opts, Recommendation: strPtr(s("recommendation")), ToolUseID: strPtr(s("_tool_use_id"))})
	case "request_secret":
		name := s("name")
		if repoTokenAlias(name) {
			if _, ok := c.repoToken(t.Repo); ok {
				c.event(&t.ID, p.sess.ID, "secret", "used the repository credential as "+name)
				c.reply(p, m.ID, fmt.Sprintf("Secret %s is available from the repository credential. Use {{secret:%s}} in bash commands.", name, name), nil)
				return
			}
		}
		if _, ok, _ := secrets.ForTask(c.DB, name, t.ID); ok {
			c.reply(p, m.ID, fmt.Sprintf("Secret %s is already available. Use {{secret:%s}} in bash commands.", name, name), nil)
			return
		}
		c.pause(p, t, m.ID, &db.Question{Kind: "secret", Text: fmt.Sprintf("%s needs secret %q: %s", t.Key, name, s("purpose")), SecretName: &name, ToolUseID: strPtr(s("_tool_use_id"))})
	case "budget_exceeded":
		c.pause(p, t, m.ID, &db.Question{Kind: "budget", Text: fmt.Sprintf("%s spent $%.2f of its $%.2f budget. Raise the limit (new amount in $) or stop?", t.Key, t.SpentUSD, t.BudgetUSD), Options: []string{"stop"}, ToolUseID: strPtr(s("_tool_use_id"))})
	case "finish":
		res, err := c.finishWork(p, t, s("summary"), s("evidence"))
		c.replyDone(p, m.ID, res, err, err == nil)
	default:
		c.reply(p, m.ID, "", fmt.Errorf("unknown core tool %q", m.Name))
	}
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// pause creates a question for the human; the agent saves its session and exits, freeing the slot.
func (c *Core) pause(p *proc, t *db.Task, callID string, q *db.Question) {
	q.TaskID, q.SessionID = t.ID, p.sess.ID
	q, err := c.DB.InsertQuestion(q)
	if err != nil {
		c.reply(p, callID, "", err)
		return
	}
	c.mu.Lock()
	p.waiting = true
	c.setTask(t.ID, map[string]any{"state": "gate"})
	c.mu.Unlock()
	p.send(agent.In{T: "reply", ID: callID, Hibernate: true})
	c.event(&t.ID, p.sess.ID, "gate", fmt.Sprintf("%s [%s] %s", q.Key, q.Kind, q.Text))
	c.notify("question", t.Key, q.Text)
}

// finishWork: the worker says done. The core checks that the work is committed; the tests and the
// evidence are the worker's own job, and the coordinator reads them in the report before approving.
func (c *Core) finishWork(p *proc, t *db.Task, summary, evidence string) (string, error) {
	repo := c.Config().Repos[t.Repo]
	n, err := gitx.CommitsAhead(repo, p.workdir)
	if err != nil {
		return "", fmt.Errorf("cannot read the task branch: %w", err)
	}
	if n == 0 {
		return "", fmt.Errorf("no commits on the task branch: commit your work with git_commit before finish")
	}
	c.mu.Lock()
	_, alive := c.procs[p.sess.ID]
	c.mu.Unlock()
	if !alive {
		return "", fmt.Errorf("this session was stopped before finish could be accepted; the task is back in the queue")
	}
	ok, err := c.DB.SetTaskIf(t.ID, map[string]any{"state": "review", "last_report": "Worker report: " + summary + "\nEvidence: " + evidence}, "running")
	if err != nil || !ok {
		return "", fmt.Errorf("the task is no longer running; ask the coordinator for the current state")
	}
	c.event(&t.ID, p.sess.ID, "state", "worker done → review")
	c.wake("task_review " + t.Key)
	return "accepted: the task goes to review", nil
}

// ReviewDiff is what the coordinator reads before deciding: the worker's report with its evidence and the diff.
func (c *Core) ReviewDiff(key string) (string, error) {
	t, err := c.DB.TaskByKey(key)
	if err != nil {
		return "", err
	}
	if t.State != "review" || t.Worktree == nil {
		return "", fmt.Errorf("%s is %s, not review", key, t.State)
	}
	repo := c.Config().Repos[t.Repo]
	diff, err := gitx.Diff(repo, *t.Worktree)
	if err != nil {
		return "", err
	}
	if len(diff) > 60000 {
		diff = clipRunes(diff, 60000) + "\n… [diff truncated]"
	}
	var author string
	_ = c.DB.QueryRow(`select model from sessions where task_id = ? and role = 'worker' order by created_at desc limit 1`, t.ID).Scan(&author)
	return fmt.Sprintf("%s: %s\n\n%s\n\nAuthor model: %s\n\nWorker report and evidence:\n%s\n\nDiff against %s:\n%s",
		t.Key, t.Title, t.Body, author, deref(t.LastReport), repo.BaseBranch(), diff), nil
}

// Decide: approve → merge; changes → back to the queue with the notes for a fresh worker.
func (c *Core) Decide(key string, approve bool, notes string) (string, error) {
	t, err := c.DB.TaskByKey(key)
	if err != nil {
		return "", err
	}
	if t.State != "review" || t.Worktree == nil {
		return "", fmt.Errorf("%s is %s, not review", key, t.State)
	}
	repo := c.Config().Repos[t.Repo]
	dir := *t.Worktree
	c.mergeMu.Lock() // one merge at a time; c.mu stays free so heartbeats and the reaper keep running
	defer c.mergeMu.Unlock()
	requeue := func(report string) {
		// Only move a task that is still in review: an abort or a reaper requeue must not be undone.
		ok, err := c.DB.SetTaskIf(t.ID, map[string]any{"state": "queued", "last_report": report}, "review")
		if err != nil || !ok {
			return
		}
		c.wake("task_requeued " + t.Key)
	}
	if !approve {
		requeue("Review asked for changes: " + notes)
		c.event(&t.ID, c.coordSession(), "review", "changes requested: "+notes)
		return "changes requested: back to the queue", nil
	}
	token, _, _ := secrets.Get(c.DB, "token", secrets.RepoScope(t.Repo))
	sha, msg, err := gitx.Merge(repo, dir, token)
	if err != nil {
		requeue("Approved, but merge failed: " + err.Error())
		c.event(&t.ID, c.coordSession(), "error", "merge failed: "+err.Error())
		return "merge failed: back to a worker to rebase", nil
	}
	merged, err := c.DB.SetTaskIf(t.ID, map[string]any{"state": "merged", "merged_sha": sha, "last_report": "Approved: " + notes}, "review")
	if err != nil || !merged {
		return "", fmt.Errorf("the task left review while merging; its branch was pushed, but the task was not marked merged")
	}
	gitx.RemoveWorktree(repo, dir, deref(t.Branch))
	c.event(&t.ID, c.coordSession(), "merged", msg)
	c.notify("merged", t.Key, msg)
	c.closeParent(t)
	c.changed()
	return msg, nil
}

// closeParent marks a split task merged when all its subtasks are merged.
func (c *Core) closeParent(t *db.Task) {
	if t.ParentID == nil {
		return
	}
	var open int
	_ = c.DB.QueryRow(`select count(*) from tasks where parent_id = ? and state != 'merged'`, *t.ParentID).Scan(&open)
	if open == 0 {
		c.setTask(*t.ParentID, map[string]any{"state": "merged"})
	}
}

// ---- lifecycle actions (used by the brain, the rules and the API)

func (c *Core) freeSlots() int { return c.Config().Slots - c.running() }

// RequestWorker starts a fresh worker on a queued task. Worktree setup and process start run outside c.mu:
// git on a cold repo takes seconds, and the reaper must not wait for it.
func (c *Core) RequestWorker(key, modelRef, brief string) error {
	cfg := c.Config()
	t, err := c.DB.TaskByKey(key)
	if err != nil {
		return err
	}
	if t.State != "queued" {
		return fmt.Errorf("%s is %s, not queued", key, t.State)
	}
	if err := spawneableBudget(t); err != nil {
		_, _ = c.DB.SetTaskIf(t.ID, map[string]any{"state": "failed", "last_report": err.Error()}, "queued")
		c.event(&t.ID, "", "state", err.Error())
		c.notify("failed", t.Key, err.Error())
		return err
	}
	if c.overDayBudget() {
		c.gateDayBudget(t)
		return fmt.Errorf("daily budget reached; the task is waiting for the human")
	}
	c.mu.Lock()
	free := c.freeSlots()
	c.mu.Unlock()
	if free <= 0 {
		return fmt.Errorf("no free slots (%d in use)", cfg.Slots)
	}
	repo, ok := cfg.Repos[t.Repo]
	if !ok {
		return fmt.Errorf("repo %q is not configured", t.Repo)
	}
	ms := c.WorkerModels()
	if len(ms) == 0 {
		return fmt.Errorf("no worker model outside the coordinator's family (%s): the coordinator reviews every diff, so workers must use another family", c.coordFamily())
	}
	if modelRef == "" {
		modelRef = ms[min(t.ModelTier, len(ms)-1)]
	} else if llm.Family(modelRef) == c.coordFamily() {
		return fmt.Errorf("%s is the coordinator's family (%s); the reviewer of a diff must be another family", modelRef, c.coordFamily())
	}
	branch, dir, err := gitx.EnsureWorktree(repo, t.Key)
	if err != nil {
		return err
	}
	claimed, err := c.DB.SetTaskIf(t.ID, map[string]any{"state": "running", "branch": branch, "worktree": dir}, "queued")
	if err != nil {
		return err
	}
	if !claimed {
		return fmt.Errorf("%s is no longer queued", key)
	}
	t.Worktree, t.Branch = &dir, &branch
	if brief == "" {
		brief = DefaultBrief(t)
	}
	if _, err := c.spawn(t, "worker", modelRef, brief, nil, nil); err != nil {
		_, _ = c.DB.SetTaskIf(t.ID, map[string]any{"state": "queued"}, "running")
		return err
	}
	return nil
}

func (c *Core) coordFamily() string { return llm.Family(first(c.Config().Models["coordinator"])) }

func (c *Core) daySpent() float64 {
	y, m, d := time.Now().Date()
	dayStart := time.Date(y, m, d, 0, 0, 0, 0, time.Local).UnixMilli()
	return c.DB.SpentSince(dayStart)
}

func (c *Core) overDayBudget() bool {
	limit := c.Config().Budget.DayUSD
	return limit > 0 && c.daySpent() >= limit
}

const dailyBudgetPrefix = "Daily budget"

func (c *Core) gateDayBudget(t *db.Task) {
	if !c.overDayBudget() {
		return
	}
	var open int
	_ = c.DB.QueryRow(`select count(*) from questions where task_id = ? and kind = 'budget' and state = 'open'`, t.ID).Scan(&open)
	_, _ = c.DB.SetTaskIf(t.ID, map[string]any{"state": "gate"}, "queued")
	if open > 0 {
		return
	}
	_, _ = c.DB.InsertQuestion(&db.Question{TaskID: t.ID, SessionID: c.coordSession(), Kind: "budget",
		Text: dailyBudgetPrefix + " reached. Raise the daily limit in $, or stop.", Options: []string{"stop"}})
	c.notify("budget", t.Key, "daily budget reached")
}

// clearDayBudgetGates frees tasks parked on a daily-budget gate once a raised limit leaves headroom.
func (c *Core) clearDayBudgetGates() {
	if c.overDayBudget() {
		return
	}
	qs, _ := c.DB.Questions(`where kind = 'budget' and state = 'open' and text like ?`, dailyBudgetPrefix+"%")
	closed := false
	for _, q := range qs {
		r, err := c.DB.Exec(`update questions set state = 'answered', answer = 'daily limit raised', answered_at = ? where id = ? and state = 'open'`, db.Now(), q.ID)
		if err != nil {
			continue
		}
		if n, _ := r.RowsAffected(); n == 0 {
			continue
		}
		_, _ = c.DB.SetTaskIf(q.TaskID, map[string]any{"state": "queued"}, "gate")
		c.event(&q.TaskID, q.SessionID, "gate", q.Key+": daily limit raised")
		closed = true
	}
	if closed {
		c.wake("budget_raised")
		c.changed()
	}
}

// WorkerModels is the escalation ladder without models from the coordinator's family.
func (c *Core) WorkerModels() []string {
	var out []string
	for _, m := range c.Config().Models["worker"] {
		if llm.Family(m) != c.coordFamily() {
			out = append(out, m)
		}
	}
	return out
}

func DefaultBrief(t *db.Task) string {
	b := fmt.Sprintf("Task %s: %s\n\n%s", t.Key, t.Title, t.Body)
	if t.LastReport != nil && *t.LastReport != "" {
		b += "\n\nPrevious attempt / review:\n" + *t.LastReport + "\n\nThe branch already has the previous worker's commits. Continue from them."
	}
	return b + "\n\nWhen done: commit, run the checks, call finish with the evidence."
}

func (c *Core) SplitTask(key string, subs []db.NewTask) ([]*db.Task, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, err := c.DB.TaskByKey(key)
	if err != nil {
		return nil, err
	}
	if t.State != "queued" {
		return nil, fmt.Errorf("only queued tasks can be split")
	}
	var out []*db.Task
	for _, s := range subs {
		s.Repo, s.ParentID, s.Source = t.Repo, &t.ID, t.Source
		if s.BudgetUSD == 0 {
			s.BudgetUSD = t.BudgetUSD / float64(len(subs))
		}
		nt, _, err := c.DB.InsertTask(s)
		if err != nil {
			return out, err
		}
		out = append(out, nt)
	}
	c.setTask(t.ID, map[string]any{"state": "split"})
	c.event(&t.ID, "", "state", fmt.Sprintf("split into %d subtasks", len(out)))
	c.wake("task_split " + key)
	return out, nil
}

func (c *Core) Steer(sessionID, text string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.procs[sessionID]
	if !ok || p.status != "" {
		return fmt.Errorf("session %s is not running", sessionID)
	}
	p.send(agent.In{T: "steer", Text: text})
	return nil
}

func (c *Core) Abort(key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, err := c.DB.TaskByKey(key)
	if err != nil {
		return err
	}
	for _, p := range c.procs {
		if p.taskID == t.ID {
			p.status = "aborted"
			c.kill(p)
		}
	}
	_, _ = c.DB.Exec(`update questions set state = 'answered', answer = 'aborted', answered_at = ? where task_id = ? and state = 'open'`, db.Now(), t.ID)
	_, _ = c.DB.Exec(`update sessions set state = 'killed', updated_at = ? where task_id = ? and state = 'hibernated'`, db.Now(), t.ID)
	c.setTask(t.ID, map[string]any{"state": "aborted"})
	if t.Worktree != nil {
		repo := c.Config().Repos[t.Repo]
		go gitx.RemoveWorktree(repo, *t.Worktree, deref(t.Branch))
	}
	c.event(&t.ID, "", "state", "aborted by operator")
	c.wake("task_aborted " + key)
	return nil
}

func (c *Core) Retry(key string) error {
	t, err := c.DB.TaskByKey(key)
	if err != nil {
		return err
	}
	if t.State != "failed" && t.State != "aborted" {
		return fmt.Errorf("%s is %s", key, t.State)
	}
	if t.BudgetUSD > 0 && t.SpentUSD >= t.BudgetUSD {
		return fmt.Errorf("%s has no budget left ($%.2f of $%.2f): raise the task budget first", key, t.SpentUSD, t.BudgetUSD)
	}
	_, _ = c.DB.Exec(`update questions set state = 'answered', answer = 'retried', answered_at = ? where task_id = ? and kind = 'failed' and state = 'open'`, db.Now(), t.ID)
	c.setTask(t.ID, map[string]any{"state": "queued", "attempts": 0})
	c.wake("task_retry " + key)
	return nil
}

// SetTaskBudget changes a task's spend cap. A task that stopped on its budget can run again.
func (c *Core) SetTaskBudget(key string, usd float64) (*db.Task, error) {
	if !(usd > 0) || math.IsInf(usd, 0) {
		return nil, fmt.Errorf("budget must be greater than 0")
	}
	t, err := c.DB.TaskByKey(key)
	if err != nil {
		return nil, fmt.Errorf("task %s not found", key)
	}
	if t.State == "merged" || t.State == "split" {
		return nil, fmt.Errorf("%s is %s; its budget no longer matters", key, t.State)
	}
	if t.SpentUSD > 0 && usd <= t.SpentUSD {
		return nil, fmt.Errorf("budget must be above the $%.2f already spent", t.SpentUSD)
	}
	// The open gate owns the resume: answering it unpauses the worker, a plain write would strand it.
	qs, _ := c.DB.Questions(`where task_id = ? and kind = 'budget' and state in ('open','answering') and text not like ? limit 1`, t.ID, dailyBudgetPrefix+"%")
	if len(qs) > 0 {
		if qs[0].State == "answering" {
			return nil, fmt.Errorf("the budget question for %s is already being answered", key)
		}
		if err := c.Answer(qs[0].Key, strconv.FormatFloat(usd, 'f', -1, 64)); err != nil {
			return nil, err
		}
		return c.DB.Task(t.ID)
	}
	if err := c.DB.SetTask(t.ID, map[string]any{"budget_usd": usd}); err != nil {
		return nil, err
	}
	c.event(&t.ID, "", "budget", fmt.Sprintf("budget set to $%.2f by the operator (spent $%.2f)", usd, t.SpentUSD))
	if t.State == "queued" {
		c.wake("task_budget " + key)
	} else {
		c.changed()
	}
	return c.DB.Task(t.ID)
}

// Answer closes a question and resumes whoever asked. The open-to-answering transition is a conditional
// update, so two concurrent answers cannot both resume the same session.
func (c *Core) Answer(key, answer string) error {
	q, err := c.DB.QuestionByKey(key)
	if err != nil {
		return err
	}
	if q.State != "open" {
		return fmt.Errorf("%s is already answered", key)
	}
	claimed, err := c.DB.ClaimQuestion(q.ID)
	if err != nil {
		return err
	}
	if !claimed {
		return fmt.Errorf("%s is already being answered", key)
	}
	t, err := c.DB.Task(q.TaskID)
	if err != nil {
		_ = c.DB.ReopenQuestion(q.ID)
		return err
	}
	stored := answer
	var result *llm.Block
	toolID := deref(q.ToolUseID)
	switch q.Kind {
	case "secret":
		if answer == "" {
			_ = c.DB.ReopenQuestion(q.ID)
			return fmt.Errorf("empty secret")
		}
		if err := secrets.Put(c.DB, deref(q.SecretName), secrets.TaskScope(t.ID), answer, 24*3600); err != nil {
			_ = c.DB.ReopenQuestion(q.ID)
			return err
		}
		stored = "[secret stored]"
		name := deref(q.SecretName)
		result = &llm.Block{Type: "tool_result", ToolUseID: toolID, Content: fmt.Sprintf("Secret %s stored (encrypted, scoped to %s, 24h). Use {{secret:%s}} in bash commands; you never see the value.", name, t.Key, name)}
	case "decision":
		if n, err := strconv.Atoi(strings.TrimSpace(answer)); err == nil && n >= 1 && n <= len(q.Options) {
			answer = q.Options[n-1]
			stored = answer
		}
		result = &llm.Block{Type: "tool_result", ToolUseID: toolID, Content: "Operator answered: " + answer}
	case "budget":
		if strings.EqualFold(strings.TrimSpace(answer), "stop") {
			_, _ = c.DB.Exec(`update questions set state = 'answered', answer = ?, answered_at = ? where id = ?`, stored, db.Now(), q.ID)
			c.setTask(t.ID, map[string]any{"state": "failed", "last_report": "stopped by operator: budget"})
			c.wake("question_answered " + key)
			return nil
		}
		v, err := strconv.ParseFloat(strings.TrimPrefix(strings.TrimSpace(answer), "$"), 64)
		if strings.HasPrefix(q.Text, dailyBudgetPrefix) {
			if err != nil || v <= c.daySpent() {
				_ = c.DB.ReopenQuestion(q.ID)
				return fmt.Errorf("answer with a daily limit above the $%.2f already spent today, or \"stop\"", c.daySpent())
			}
			if err := c.UpdateConfig(func(cfg *config.Config) error { cfg.Budget.DayUSD = v; return nil }); err != nil {
				_ = c.DB.ReopenQuestion(q.ID)
				return err
			}
			_, _ = c.DB.Exec(`update questions set state = 'answered', answer = ?, answered_at = ? where id = ?`, stored, db.Now(), q.ID)
			_, _ = c.DB.SetTaskIf(t.ID, map[string]any{"state": "queued"}, "gate")
			c.clearDayBudgetGates()
			c.wake("budget_raised " + key)
			return nil
		}
		if err != nil || v <= t.SpentUSD {
			_ = c.DB.ReopenQuestion(q.ID)
			return fmt.Errorf("answer with a new limit in $ above %.2f, or \"stop\"", t.SpentUSD)
		}
		c.setTask(t.ID, map[string]any{"budget_usd": v})
	case "failed":
		retry := strings.HasPrefix(strings.ToLower(answer), "retry") || answer == "1"
		if retry {
			if err := c.Retry(t.Key); err != nil {
				_ = c.DB.ReopenQuestion(q.ID)
				return err
			}
		}
		_, _ = c.DB.Exec(`update questions set state = 'answered', answer = ?, answered_at = ? where id = ?`, stored, db.Now(), q.ID)
		// The operator leaves the task failed: drop its worktree and branch so the disk does not grow forever.
		if !retry && t.Worktree != nil {
			repo := c.Config().Repos[t.Repo]
			go gitx.RemoveWorktree(repo, *t.Worktree, deref(t.Branch))
		}
		return nil
	}
	_, _ = c.DB.Exec(`update questions set state = 'answered', answer = ?, answered_at = ? where id = ?`, stored, db.Now(), q.ID)
	c.event(&t.ID, q.SessionID, "gate", fmt.Sprintf("%s answered: %s", key, stored))
	if s, err := c.DB.Session(q.SessionID); err == nil && s.Role == "coordinator" {
		c.wake("question_answered " + key + ": " + stored)
		return nil
	}
	// Resume the paused agent from its JSONL. Paused agents come back even when slots are full: they were already admitted.
	sess, err := c.DB.Session(q.SessionID)
	if err != nil {
		_ = c.DB.ReopenQuestion(q.ID)
		return err
	}
	t, _ = c.DB.Task(t.ID)
	if _, err := c.spawn(t, sess.Role, sess.Model, "", sess, result); err != nil {
		if cur, err := c.DB.Task(t.ID); err == nil && cur.State == "gate" {
			_ = c.DB.ReopenQuestion(q.ID)
			c.setTask(t.ID, map[string]any{"state": "gate"})
		}
		return err
	}
	_, _ = c.DB.SetTaskIf(t.ID, map[string]any{"state": "running"}, "gate")
	c.changed()
	return nil
}

// ---- notifications: only questions, merges and failures reach the human

func (c *Core) notify(kind, taskKey, text string) {
	c.event(nil, "", "notify", fmt.Sprintf("%s %s: %s", kind, taskKey, text))
	if c.Config().Notify.Webhook == "" {
		return
	}
	b, _ := json.Marshal(map[string]string{"kind": kind, "task": taskKey, "text": text})
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, "POST", c.Config().Notify.Webhook, bytes.NewReader(b))
		req.Header.Set("content-type", "application/json")
		if res, err := http.DefaultClient.Do(req); err == nil {
			res.Body.Close()
		}
	}()
}
