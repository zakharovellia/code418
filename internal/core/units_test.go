package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"code418/internal/config"
	"code418/internal/db"
	"code418/internal/gitx"
	"code418/internal/llm"
	"code418/internal/plugins"
	"code418/internal/secrets"
	"code418/internal/skills"
)

func testDB(t *testing.T) *db.DB {
	t.Helper()
	t.Setenv("CODE418_HOME", t.TempDir())
	d, err := db.Open()
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestFrontmatter(t *testing.T) {
	fm := skills.ParseFrontmatter("---\nname: swarm\ndescription: \"Fan out N \\\"workers\\\".\"\ndisable-model-invocation: true\nlong: >\n  one\n  two\n---\nbody")
	if fm["name"] != "swarm" || fm["description"] != `Fan out N "workers".` || fm["disable-model-invocation"] != "true" || fm["long"] != "one two" {
		t.Fatalf("got %#v", fm)
	}
}

func TestCatalogSplitsAutoAndExplicit(t *testing.T) {
	d := testDB(t)
	dir := t.TempDir()
	for name, auto := range map[string]bool{"alpha": true, "beta": false} {
		p := filepath.Join(dir, name)
		_ = os.MkdirAll(p, 0o700)
		extra := ""
		if !auto {
			extra = "disable-model-invocation: true\n"
		}
		_ = os.WriteFile(filepath.Join(p, "SKILL.md"), []byte("---\nname: "+name+"\ndescription: use for "+name+"\n"+extra+"---\n# "+name), 0o600)
	}
	if _, err := skills.Register(d, "src", dir); err != nil {
		t.Fatal(err)
	}
	cat := skills.Catalog(d, "worker")
	if !strings.Contains(cat, "- alpha: use for alpha") || strings.Contains(cat, "- beta") || !strings.Contains(cat, "names them: beta") {
		t.Fatalf("catalog:\n%s", cat)
	}
	if _, err := skills.Update(d, "alpha", []string{"reviewer"}, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(skills.Catalog(d, "worker"), "alpha") {
		t.Fatal("alpha must be hidden from worker after roles change")
	}
	if _, _, err := skills.Load(d, "alpha", "worker"); err == nil {
		t.Fatal("load must respect roles")
	}
}

func TestSecretsRoundTripAndScope(t *testing.T) {
	d := testDB(t)
	if err := secrets.Put(d, "k", secrets.TaskScope(7), "v4lue", 0); err != nil {
		t.Fatal(err)
	}
	if v, ok, _ := secrets.ForTask(d, "k", 7); !ok || v != "v4lue" {
		t.Fatalf("got %q %v", v, ok)
	}
	if _, ok, _ := secrets.ForTask(d, "k", 8); ok {
		t.Fatal("other task must not see the secret")
	}
	var ct []byte
	_ = d.QueryRow(`select ct from secrets`).Scan(&ct)
	if strings.Contains(string(ct), "v4lue") {
		t.Fatal("stored in plain text")
	}
	if got := secrets.Redact("x v4lue y", map[string]string{"k": "v4lue"}); got != "x [secret:k] y" {
		t.Fatal(got)
	}
}

func TestToOpenAIOrdersToolResultsFirst(t *testing.T) {
	msgs := []llm.Msg{
		{Role: "user", Content: []llm.Block{{Type: "text", Text: "hi"}}},
		{Role: "assistant", Content: []llm.Block{{Type: "text", Text: "ok"}, {Type: "tool_use", ID: "c1", Name: "bash", Input: []byte(`{"command":"ls"}`)}}},
		{Role: "user", Content: []llm.Block{{Type: "tool_result", ToolUseID: "c1", Content: "a.go"}, {Type: "text", Text: "[operator] stop"}}},
	}
	out := llm.ToOpenAI("sys", msgs)
	roles := []string{}
	for _, m := range out {
		roles = append(roles, m["role"].(string))
	}
	if strings.Join(roles, ",") != "system,user,assistant,tool,user" {
		t.Fatalf("roles %v", roles)
	}
}

func TestFamily(t *testing.T) {
	cases := map[string]string{
		"openrouter/z-ai/glm-4.6": "zhipu", "openrouter/google/gemini-2.5-pro": "google", "anthropic/claude-sonnet-5-5": "anthropic",
		"ollama/qwen3:32b": "qwen", "vllm/deepseek-ai/DeepSeek-V3": "deepseek", "mock/alpha": "mock:alpha",
	}
	for ref, want := range cases {
		if got := llm.Family(ref); got != want {
			t.Errorf("%s: got %s want %s", ref, got, want)
		}
	}
}

func TestInsertTaskIdempotent(t *testing.T) {
	d := testDB(t)
	a, created, _ := d.InsertTask(db.NewTask{Repo: "r", Title: "x", ExternalID: "e1", Source: "jira"})
	b, created2, _ := d.InsertTask(db.NewTask{Repo: "r", Title: "x", ExternalID: "e1", Source: "jira"})
	c, created3, _ := d.InsertTask(db.NewTask{Repo: "r", Title: "x", ExternalID: "e1", Source: "github"})
	if !created || created2 || !created3 || a.ID != b.ID || c.ID == a.ID {
		t.Fatalf("ids %d %d %d created %v %v %v", a.ID, b.ID, c.ID, created, created2, created3)
	}
}

func TestCoordinatorPluginPool(t *testing.T) {
	d := testDB(t)
	cfg := config.Default()
	stub, _ := filepath.Abs("../../scripts/mcp_search_stub.py")
	cfg.Plugins["web"] = config.Plugin{Command: "python3", Args: []string{stub}, Env: map[string]string{"STUB_KEY": "{{secret:k}}"}, Roles: []string{"coordinator"}}
	pool := plugins.NewPool("coordinator")
	defer pool.Close()

	if _, notes := pool.Tools(cfg, d); len(notes) == 0 || !strings.Contains(notes[0], `secret "k" is not set`) {
		t.Fatalf("missing secret must be reported, got %v", notes)
	}
	if err := secrets.Put(d, "k", "plugin:web", "s3cr3t-value", 0); err != nil {
		t.Fatal(err)
	}
	tools, notes := pool.Tools(cfg, d)
	if len(notes) > 0 || tools["web__search"].Name != "search" {
		t.Fatalf("tools %v notes %v", tools, notes)
	}
	if w, _ := plugins.ForRole(cfg, d, "worker"); len(w) != 0 {
		t.Fatal("worker must not see a coordinator-only plugin")
	}
	out, err := pool.Call(context.Background(), "web__search", []byte(`{"query":"x"}`))
	if err != nil || !strings.Contains(out, "results for x") || strings.Contains(out, "s3cr3t-value") {
		t.Fatalf("out %q err %v", out, err)
	}
}

func TestPutRepoCreatesAndStoresToken(t *testing.T) {
	d := testDB(t)
	c := New(config.Default(), d)
	path := filepath.Join(t.TempDir(), "fresh")
	repo, hasToken, err := c.PutRepo("fresh", RepoInput{Path: path, Base: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if hasToken || repo.Path != path || repo.BaseBranch() != "main" {
		t.Fatalf("repo %+v hasToken %v", repo, hasToken)
	}
	if _, err := os.Stat(filepath.Join(path, ".git")); err != nil {
		t.Fatalf("git init did not create a repository: %v", err)
	}
	if _, err := gitx.Git(path, "rev-parse", "--verify", "main"); err != nil {
		t.Fatalf("base branch missing: %v", err)
	}

	remote := "https://github.com/acme/fresh.git"
	repo, hasToken, err = c.PutRepo("fresh", RepoInput{Path: path, Base: "main", Remote: remote, Token: "pat-value"})
	if err != nil {
		t.Fatal(err)
	}
	if !hasToken || repo.Remote != remote {
		t.Fatalf("repo %+v hasToken %v", repo, hasToken)
	}
	if got, ok, err := secrets.Get(d, "token", secrets.RepoScope("fresh")); err != nil || !ok || got != "pat-value" {
		t.Fatalf("stored token %q ok %v err %v", got, ok, err)
	}
	if origin, err := gitx.Git(path, "remote", "get-url", "origin"); err != nil || origin != remote {
		t.Fatalf("origin %q err %v", origin, err)
	}

	busy := filepath.Join(t.TempDir(), "busy")
	_ = os.MkdirAll(busy, 0o700)
	_ = os.WriteFile(filepath.Join(busy, "keep.txt"), []byte("x"), 0o600)
	if _, _, err := c.PutRepo("busy", RepoInput{Path: busy}); err == nil {
		t.Fatal("a non-empty non-git directory must be rejected")
	}
}

func TestRepoTokenAlias(t *testing.T) {
	yes := []string{"github_token", "GITHUB_TOKEN", "gh_token", "github_pat", "gitlab_pat", "git_token", "repo_token", "personal_access_token", "token", "pat", "github", "gitlab"}
	no := []string{"demo_key", "alt_github_token", "telegram_bot_token", "openai_api_key", "api_token", "hello"}
	for _, name := range yes {
		if !repoTokenAlias(name) {
			t.Errorf("repoTokenAlias(%q) = false, want true", name)
		}
	}
	for _, name := range no {
		if repoTokenAlias(name) {
			t.Errorf("repoTokenAlias(%q) = true, want false", name)
		}
	}
}

func TestSplitRefRejectsEmptyModel(t *testing.T) {
	for _, ref := range []string{"", "foo", "/bar", "foo/", "foo//"} {
		if _, _, err := llm.SplitRef(ref); err == nil {
			t.Errorf("SplitRef(%q) accepted an empty or missing part", ref)
		}
	}
	for _, ref := range []string{"foo/", "foo/---", "foo//"} {
		if got := llm.Family(ref); got == "" {
			t.Errorf("Family(%q) returned an empty family", ref)
		}
	}
}

func TestSecretEnvNameIsCollisionFree(t *testing.T) {
	if secrets.EnvName("api-key") == secrets.EnvName("api.key") {
		t.Fatal("api-key and api.key map to the same environment variable")
	}
}

func TestRedactLongestFirst(t *testing.T) {
	values := map[string]string{"short": "abcd", "long": "abcdef"}
	got := secrets.Redact("value=abcdef", values)
	if got != "value=[secret:long]" {
		t.Fatalf("got %q", got)
	}
}

func TestFailAttemptUsesConfigLimit(t *testing.T) {
	d := testDB(t)
	cfg := config.Default()
	cfg.MaxAttempts = 2
	c := New(cfg, d)
	nt, _, err := d.InsertTask(db.NewTask{Repo: "r", Title: "x", ExternalID: "t-1", Source: "test"})
	if err != nil {
		t.Fatal(err)
	}
	c.failAttempt(nt, "s-test", "boom") // attempt 1 of 2: back to the queue
	got, err := d.Task(nt.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "queued" || got.Attempts != 1 {
		t.Fatalf("attempt 1: state=%s attempts=%d", got.State, got.Attempts)
	}
	c.failAttempt(got, "s-test", "boom") // attempt 2 of 2: the limit → failed + question
	got, err = d.Task(nt.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "failed" {
		t.Fatalf("attempt 2: state=%s", got.State)
	}
	qs, err := d.Questions("where task_id = ? and state = 'open'", nt.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(qs) != 1 || !strings.Contains(qs[0].Text, "failed 2 times") {
		t.Fatalf("question: %+v", qs)
	}
}

// The UI treats split as a finished container (FINISHED_STATES in web/src/ui.tsx); the snapshot must too,
// or the coordinator re-reads the parent's RFC and probes its closed subtasks on every restart.
func TestStateSnapshotSkipsSplitParentsAndClosedTasks(t *testing.T) {
	d := testDB(t)
	c := New(config.Default(), d)
	parent, _, err := d.InsertTask(db.NewTask{Repo: "r", Title: "RFC with steps"})
	if err != nil {
		t.Fatal(err)
	}
	kids, err := c.SplitTask(parent.Key, []db.NewTask{{Title: "step one"}, {Title: "step two"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range kids {
		if err := c.Abort(k.Key); err != nil {
			t.Fatal(err)
		}
	}
	open, _, err := d.InsertTask(db.NewTask{Repo: "r", Title: "still open"})
	if err != nil {
		t.Fatal(err)
	}
	snap := c.stateSnapshot()
	for _, bad := range []string{"- " + parent.Key + " [split]", "- " + kids[0].Key + " [aborted]"} {
		if strings.Contains(snap, bad) {
			t.Fatalf("snapshot lists finished work %q:\n%s", bad, snap)
		}
	}
	if !strings.Contains(snap, "- "+open.Key+" [queued]") {
		t.Fatalf("snapshot hides the open task:\n%s", snap)
	}
}

func TestRestartCoordinatorRotatesSession(t *testing.T) {
	d := testDB(t)
	c := New(config.Default(), d)
	c.ensureCoordSession()
	old := c.coordSession()
	if old == "" {
		t.Fatal("no coordinator session")
	}
	q, err := d.InsertQuestion(&db.Question{TaskID: 1, SessionID: old, Kind: "decision", Text: "pick", Options: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	c.wake("pending_event")
	sid, err := c.RestartCoordinator()
	if err != nil {
		t.Fatal(err)
	}
	if sid == "" || sid == old {
		t.Fatalf("session did not rotate: %q -> %q", old, sid)
	}
	if s, err := d.Session(old); err != nil || s.State != "done" {
		t.Fatalf("old session = %+v, %v", s, err)
	}
	if s, err := d.Session(sid); err != nil || s.Role != "coordinator" || s.State != "running" {
		t.Fatalf("new session = %+v, %v", s, err)
	}
	if got, err := d.QuestionByKey(q.Key); err != nil || got.SessionID != sid {
		t.Fatalf("open question stayed on the old session: %+v, %v", got, err)
	}
	if evs := c.drainEvents(); len(evs) != 2 || evs[0] != "pending_event" || evs[1] != "restart" {
		t.Fatalf("queued events must survive the restart and gain the restart wake: %v", evs)
	}
	agents := c.State()["agents"].([]agentView)
	coords := 0
	for _, a := range agents {
		if a.Role == "coordinator" {
			coords++
			if a.SessionID != sid {
				t.Fatalf("state shows stale coordinator %s", a.SessionID)
			}
		}
	}
	if coords != 1 {
		t.Fatalf("want exactly one coordinator in state, got %d", coords)
	}
}

func TestRestartCoordinatorTwiceKeepsOneRunning(t *testing.T) {
	d := testDB(t)
	c := New(config.Default(), d)
	c.ensureCoordSession()
	first, err := c.RestartCoordinator()
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.RestartCoordinator()
	if err != nil {
		t.Fatal(err)
	}
	if second == first || c.coordSession() != second {
		t.Fatalf("current = %q, want %q (first was %q)", c.coordSession(), second, first)
	}
	rows, err := d.Sessions(`where role = 'coordinator' and state = 'running'`)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != second {
		t.Fatalf("want exactly one running coordinator (%s), got %+v", second, rows)
	}
}

func TestEnsureCoordSessionAdoptsNewestAndClosesOrphans(t *testing.T) {
	d := testDB(t)
	c := New(config.Default(), d)
	first, err := c.createCoordSession()
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.createCoordSession()
	if err != nil {
		t.Fatal(err)
	}
	q, err := d.InsertQuestion(&db.Question{TaskID: 1, SessionID: first, Kind: "decision", Text: "pick"})
	if err != nil {
		t.Fatal(err)
	}
	c.ensureCoordSession()
	if c.coordSession() != second {
		t.Fatalf("adopted %q, want the newest %q", c.coordSession(), second)
	}
	if s, err := d.Session(first); err != nil || s.State != "done" {
		t.Fatalf("orphan %s = %+v, %v", first, s, err)
	}
	if got, err := d.QuestionByKey(q.Key); err != nil || got.SessionID != second {
		t.Fatalf("orphan question = %+v, %v", got, err)
	}
}

func TestBeginCoordTurnIsCancelledByRestart(t *testing.T) {
	d := testDB(t)
	c := New(config.Default(), d)
	c.ensureCoordSession()
	ctx, cancel, sid := c.beginCoordTurn()
	if sid != c.coordSession() {
		t.Fatalf("turn sid = %q, current = %q", sid, c.coordSession())
	}
	next, err := c.RestartCoordinator()
	if err != nil {
		t.Fatal(err)
	}
	if ctx.Err() == nil {
		t.Fatal("a restart must cancel the registered turn")
	}
	if c.coordSession() != next {
		t.Fatalf("current = %q, want %q", c.coordSession(), next)
	}
	c.endCoordTurn(cancel)
}

func TestRestartBeforeBeginTurnStartsOnTheFreshSession(t *testing.T) {
	d := testDB(t)
	c := New(config.Default(), d)
	c.ensureCoordSession()
	next, err := c.RestartCoordinator()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel, sid := c.beginCoordTurn()
	defer c.endCoordTurn(cancel)
	if sid != next {
		t.Fatalf("turn sid = %q, want the fresh %q", sid, next)
	}
	if ctx.Err() != nil {
		t.Fatal("a turn registered after the restart must not be cancelled")
	}
}

func TestConcurrentRestartsKeepOneRunning(t *testing.T) {
	d := testDB(t)
	c := New(config.Default(), d)
	c.ensureCoordSession()
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.RestartCoordinator(); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	rows, err := d.Sessions(`where role = 'coordinator' and state = 'running'`)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != c.coordSession() {
		t.Fatalf("want exactly one running coordinator (%s), got %+v", c.coordSession(), rows)
	}
}

func TestRehomeOpenQuestions(t *testing.T) {
	d := testDB(t)
	c := New(config.Default(), d)
	q, err := d.InsertQuestion(&db.Question{TaskID: 1, SessionID: "s-old", Kind: "decision", Text: "pick"})
	if err != nil {
		t.Fatal(err)
	}
	c.rehomeOpenQuestions("s-old", "s-new")
	if got, err := d.QuestionByKey(q.Key); err != nil || got.SessionID != "s-new" {
		t.Fatalf("question = %+v, %v", got, err)
	}
	c.rehomeOpenQuestions("s-new", "s-new")
	if got, _ := d.QuestionByKey(q.Key); got.SessionID != "s-new" {
		t.Fatalf("no-op changed the question: %+v", got)
	}
}

func TestSetTaskBudget(t *testing.T) {
	d := testDB(t)
	c := New(config.Default(), d)
	ts, _, err := d.InsertTask(db.NewTask{Repo: "r", Title: "t", BudgetUSD: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.SetTaskIf(ts.ID, map[string]any{"spent_usd": 1.0}, ""); err != nil {
		t.Fatal(err)
	}
	if err := spawneableBudget(mustTask(t, d, ts.ID)); err == nil {
		t.Fatal("an exhausted task must not spawn")
	}
	if _, err := c.SetTaskBudget(ts.Key, 0); err == nil {
		t.Fatal("zero budget accepted")
	}
	if _, err := c.SetTaskBudget(ts.Key, 0.5); err == nil {
		t.Fatal("budget below the spent amount accepted")
	}
	got, err := c.SetTaskBudget(ts.Key, 4)
	if err != nil || got.BudgetUSD != 4 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if err := spawneableBudget(mustTask(t, d, ts.ID)); err != nil {
		t.Fatalf("budget should allow a spawn: %v", err)
	}
}

func mustTask(t *testing.T, d *db.DB, id int64) *db.Task {
	t.Helper()
	x, err := d.Task(id)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func TestUsageLog(t *testing.T) {
	d := testDB(t)
	if err := d.AddUsage("s-1", 0.5); err != nil {
		t.Fatal(err)
	}
	if err := d.AddUsage("s-2", 0.25); err != nil {
		t.Fatal(err)
	}
	if got := d.SpentSince(0); got != 0.75 {
		t.Fatalf("SpentSince(0) = %v", got)
	}
	if got := d.SpentSince(time.Now().UnixMilli() + 60000); got != 0 {
		t.Fatalf("SpentSince(future) = %v", got)
	}
}

func TestClearDayBudgetGates(t *testing.T) {
	d := testDB(t)
	c := New(config.Default(), d)
	ts, _, err := d.InsertTask(db.NewTask{Repo: "r", Title: "t", BudgetUSD: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.SetTaskIf(ts.ID, map[string]any{"state": "gate"}, ""); err != nil {
		t.Fatal(err)
	}
	q, err := d.InsertQuestion(&db.Question{TaskID: ts.ID, SessionID: "s-coord-x", Kind: "budget",
		Text: dailyBudgetPrefix + " reached. Raise the daily limit in $, or stop.", Options: []string{"stop"}})
	if err != nil {
		t.Fatal(err)
	}
	c.clearDayBudgetGates()
	if got, _ := d.QuestionByKey(q.Key); got.State != "answered" {
		t.Fatalf("question state = %s, want answered", got.State)
	}
	if got, _ := d.Task(ts.ID); got.State != "queued" {
		t.Fatalf("task state = %s, want queued", got.State)
	}
}
