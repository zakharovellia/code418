package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"code418/internal/attachments"
	"code418/internal/config"
	"code418/internal/db"
	"code418/internal/llm"
	"code418/internal/plugins"
	"code418/internal/prompts"
	"code418/internal/secrets"
	"code418/internal/skills"
)

// ---- SSE hub

type hub struct {
	mu   sync.Mutex
	subs map[chan []byte]bool
}

func newHub() *hub { return &hub{subs: map[chan []byte]bool{}} }

func (h *hub) publish(event string, v any) {
	b, _ := json.Marshal(v)
	msg := []byte(fmt.Sprintf("event: %s\ndata: %s\n\n", event, b))
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- msg:
		default: // slow client: drop, it refetches /api/state anyway
		}
	}
}

// ---- auth

type ctxKey struct{}

type caller struct {
	name  string
	admin bool
}

// EnsureAdminToken returns the admin token, creating it (and its 0600 file) on first run.
func EnsureAdminToken(d *db.DB) (string, error) {
	p := filepath.Join(config.ConfigDir(), "admin.token")
	if b, err := os.ReadFile(p); err == nil {
		return strings.TrimSpace(string(b)), nil
	}
	t := secrets.NewToken()
	if _, err := d.Exec(`insert into tokens (name, hash, admin, created_at) values ('admin', ?, 1, ?) on conflict(name) do update set hash = excluded.hash`, secrets.HashToken(t), db.Now()); err != nil {
		return "", err
	}
	return t, os.WriteFile(p, []byte(t), 0o600)
}

func (c *Core) auth(r *http.Request) (*caller, bool) {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if tok == "" && r.URL.Path == "/api/stream" {
		// EventSource cannot set headers, so the SSE route carries the token in the query.
		// Every other route takes the token only from the Authorization header.
		tok = r.URL.Query().Get("token")
	}
	if tok == "" {
		return nil, false
	}
	var name string
	var admin bool
	if err := c.DB.QueryRow(`select name, admin from tokens where hash = ?`, secrets.HashToken(tok)).Scan(&name, &admin); err != nil {
		return nil, false
	}
	return &caller{name, admin}, true
}

// ---- handlers

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("content-type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

func decode(r *http.Request, v any) error {
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(v); err != nil {
		return fmt.Errorf("bad JSON: %w", err)
	}
	return nil
}

// Handler serves /api and the built web UI from webDir.
func (c *Core) Handler(webDir string) http.Handler {
	mux := http.NewServeMux()
	api := func(pattern string, adminOnly bool, h func(w http.ResponseWriter, r *http.Request, who *caller)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			who, ok := c.auth(r)
			if !ok {
				fail(w, 401, errors.New("unauthorized"))
				return
			}
			if adminOnly && !who.admin {
				fail(w, 403, errors.New("this token may only use /api/tasks"))
				return
			}
			h(w, r, who)
		})
	}
	ok := func(w http.ResponseWriter, err error) {
		if err != nil {
			fail(w, 400, err)
			return
		}
		writeJSON(w, 200, map[string]any{})
	}

	api("GET /api/state", true, func(w http.ResponseWriter, r *http.Request, _ *caller) { writeJSON(w, 200, c.State()) })
	api("GET /api/stream", true, c.stream)
	api("GET /api/log", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 || limit > 2000 {
			limit = 200
		}
		session := r.URL.Query().Get("session")
		after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		var ev []*db.Event
		var err error
		if after > 0 {
			ev, err = c.DB.EventsAfter(session, after, limit)
		} else {
			ev, err = c.DB.Events(session, limit)
		}
		if err != nil {
			fail(w, 500, err)
			return
		}
		if ev == nil {
			ev = []*db.Event{}
		}
		writeJSON(w, 200, ev)
	})

	api("POST /api/attachments", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		a, err := c.uploadAttachment(w, r)
		if err != nil {
			fail(w, 400, err)
			return
		}
		writeJSON(w, 201, a)
	})
	api("POST /api/tasks", false, func(w http.ResponseWriter, r *http.Request, who *caller) {
		var n db.NewTask
		if err := decode(r, &n); err != nil {
			fail(w, 400, err)
			return
		}
		if len(n.AttachmentIDs) > 0 && !who.admin {
			fail(w, 400, errors.New("attachment_ids are available only to the admin token"))
			return
		}
		cfg := c.Config()
		if n.Repo == "" || n.Title == "" {
			fail(w, 400, errors.New("repo and title are required"))
			return
		}
		if _, ok := cfg.Repos[n.Repo]; !ok {
			fail(w, 400, fmt.Errorf("unknown repo %q", n.Repo))
			return
		}
		if n.BudgetUSD < 0 {
			fail(w, 400, errors.New("budget_usd must be 0 or more"))
			return
		}
		n.Source = who.name
		if who.admin {
			n.Source = "ui"
		}
		if n.BudgetUSD == 0 {
			n.BudgetUSD = cfg.Budget.TaskUSD
		}
		// A non-admin token must not buy unbounded spend: cap a task at the day budget.
		if !who.admin && cfg.Budget.DayUSD > 0 && (n.BudgetUSD <= 0 || n.BudgetUSD > cfg.Budget.DayUSD) {
			n.BudgetUSD = cfg.Budget.DayUSD
		}
		t, created, err := c.DB.InsertTaskWith(n, n.AttachmentIDs)
		if err != nil {
			fail(w, 400, err)
			return
		}
		code := 200
		if created {
			code = 201
			c.event(&t.ID, "", "trigger", fmt.Sprintf("task_created %s (%s): %s", t.Key, t.Source, t.Title))
			c.wake("task_created " + t.Key)
		}
		writeJSON(w, code, t)
	})
	api("GET /api/tasks/{key}", false, func(w http.ResponseWriter, r *http.Request, who *caller) {
		t, err := c.DB.TaskByKey(r.PathValue("key"))
		if err != nil {
			fail(w, 404, errors.New("task not found"))
			return
		}
		// External tokens see the tasks they created; only the admin token sees every source.
		if !who.admin && t.Source != who.name {
			fail(w, 404, errors.New("task not found"))
			return
		}
		writeJSON(w, 200, t)
	})
	api("POST /api/tasks/{key}/cancel", true, func(w http.ResponseWriter, r *http.Request, _ *caller) { ok(w, c.Abort(r.PathValue("key"))) })
	api("POST /api/tasks/{key}/retry", true, func(w http.ResponseWriter, r *http.Request, _ *caller) { ok(w, c.Retry(r.PathValue("key"))) })
	api("POST /api/tasks/{key}/budget", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		var b struct {
			BudgetUSD *float64 `json:"budget_usd"`
		}
		if err := decode(r, &b); err != nil {
			fail(w, 400, err)
			return
		}
		if b.BudgetUSD == nil {
			fail(w, 400, errors.New("budget_usd is required"))
			return
		}
		t, err := c.SetTaskBudget(r.PathValue("key"), *b.BudgetUSD)
		if err != nil {
			fail(w, 400, err)
			return
		}
		writeJSON(w, 200, t)
	})
	api("POST /api/questions/{key}/answer", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		var b struct {
			Answer string `json:"answer"`
		}
		if err := decode(r, &b); err != nil {
			fail(w, 400, err)
			return
		}
		ok(w, c.Answer(r.PathValue("key"), b.Answer))
	})
	api("POST /api/sessions/{id}/steer", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		var b struct {
			Text string `json:"text"`
		}
		if err := decode(r, &b); err != nil {
			fail(w, 400, err)
			return
		}
		ok(w, c.Steer(r.PathValue("id"), b.Text))
	})
	api("POST /api/coordinator/restart", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		sid, err := c.RestartCoordinator()
		if err != nil {
			fail(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]string{"session_id": sid})
	})

	// skills
	api("GET /api/skills", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		s, err := skills.List(c.DB)
		if err != nil {
			fail(w, 500, err)
			return
		}
		writeJSON(w, 200, s)
	})
	api("POST /api/skills/install", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		var b struct{ Source, Path, Name string }
		if err := decode(r, &b); err != nil {
			fail(w, 400, err)
			return
		}
		s, err := skills.Install(c.DB, b.Source, b.Path, b.Name)
		if err != nil {
			fail(w, 400, err)
			return
		}
		writeJSON(w, 200, s)
	})
	api("PATCH /api/skills/{name}", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		var b struct {
			Roles          []string `json:"roles"`
			ModelInvocable *bool    `json:"model_invocable"`
		}
		if err := decode(r, &b); err != nil {
			fail(w, 400, err)
			return
		}
		s, err := skills.Update(c.DB, r.PathValue("name"), b.Roles, b.ModelInvocable)
		if err != nil {
			fail(w, 400, err)
			return
		}
		writeJSON(w, 200, s)
	})
	api("DELETE /api/skills/source/{source}", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		ok(w, skills.RemoveSource(c.DB, r.PathValue("source")))
	})

	// prompts
	api("GET /api/prompts", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		var out []*prompts.Info
		for _, role := range config.Roles {
			i, err := prompts.Describe(c.DB, role)
			if err != nil {
				fail(w, 500, err)
				return
			}
			out = append(out, i)
		}
		writeJSON(w, 200, out)
	})
	api("PUT /api/prompts/{role}", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		var b struct {
			Template string `json:"template"`
		}
		if err := decode(r, &b); err != nil {
			fail(w, 400, err)
			return
		}
		if err := prompts.Save(r.PathValue("role"), b.Template); err != nil {
			fail(w, 400, err)
			return
		}
		i, _ := prompts.Describe(c.DB, r.PathValue("role"))
		writeJSON(w, 200, i)
	})
	api("DELETE /api/prompts/{role}", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		if err := prompts.Reset(r.PathValue("role")); err != nil {
			fail(w, 400, err)
			return
		}
		i, err := prompts.Describe(c.DB, r.PathValue("role"))
		if err != nil {
			fail(w, 400, err)
			return
		}
		writeJSON(w, 200, i)
	})

	// providers, models, repos (config edits are saved to config.json)
	api("GET /api/providers", true, func(w http.ResponseWriter, r *http.Request, _ *caller) { writeJSON(w, 200, llm.List(c.Config(), c.DB)) })
	api("PUT /api/providers/{name}", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		var b struct {
			Kind      string         `json:"kind"`
			BaseURL   string         `json:"base_url"`
			APIKey    string         `json:"api_key"`
			APIKeyEnv string         `json:"api_key_env"`
			Extra     map[string]any `json:"extra"`
		}
		if err := decode(r, &b); err != nil {
			fail(w, 400, err)
			return
		}
		name := r.PathValue("name")
		if err := c.PutProvider(name, config.Provider{Kind: b.Kind, BaseURL: b.BaseURL, APIKeyEnv: b.APIKeyEnv, Extra: b.Extra}, b.APIKey); err != nil {
			fail(w, 400, err)
			return
		}
		for _, i := range llm.List(c.Config(), c.DB) {
			if i.Name == name {
				writeJSON(w, 200, i)
				return
			}
		}
	})
	api("DELETE /api/providers/{name}", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		name := r.PathValue("name")
		err := c.UpdateConfig(func(cfg *config.Config) error {
			delete(cfg.Providers, name)
			return nil
		})
		_ = secrets.Delete(c.DB, "api_key", "provider:"+name)
		ok(w, err)
	})
	api("POST /api/providers/{name}/test", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		var b struct {
			Model string `json:"model"`
		}
		_ = decode(r, &b)
		writeJSON(w, 200, TestProvider(c.Config(), c.DB, r.PathValue("name"), b.Model))
	})
	api("GET /api/providers/{name}/models", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		spec, _, err := llm.Resolve(c.Config(), c.DB, r.PathValue("name")+"/x")
		if err != nil {
			fail(w, 400, err)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		ids, err := llm.ListModels(ctx, spec)
		if err != nil {
			fail(w, 400, err)
			return
		}
		sort.Strings(ids)
		writeJSON(w, 200, ids)
	})
	api("GET /api/models", true, func(w http.ResponseWriter, r *http.Request, _ *caller) { writeJSON(w, 200, c.Config().Models) })
	api("PUT /api/models", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		var m map[string][]string
		if err := decode(r, &m); err != nil {
			fail(w, 400, err)
			return
		}
		for role, refs := range m {
			for _, ref := range refs {
				if _, _, err := llm.SplitRef(ref); err != nil {
					fail(w, 400, fmt.Errorf("%s: %w", role, err))
					return
				}
			}
		}
		if err := c.UpdateConfig(func(cfg *config.Config) error { cfg.Models = m; return nil }); err != nil {
			fail(w, 500, err)
			return
		}
		writeJSON(w, 200, c.Config().Models)
	})
	api("GET /api/model-params", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		writeJSON(w, 200, c.Config().ModelParams)
	})
	api("PUT /api/model-params", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		var m map[string]map[string]any
		if err := decode(r, &m); err != nil {
			fail(w, 400, err)
			return
		}
		for ref, params := range m {
			if _, _, err := llm.SplitRef(ref); err != nil {
				fail(w, 400, fmt.Errorf("model_params: %w", err))
				return
			}
			if params == nil {
				m[ref] = map[string]any{}
			}
		}
		if err := c.UpdateConfig(func(cfg *config.Config) error { cfg.ModelParams = m; return nil }); err != nil {
			fail(w, 500, err)
			return
		}
		writeJSON(w, 200, c.Config().ModelParams)
	})
	// runtime limits of agent sessions; a change applies to sessions spawned after the save
	api("GET /api/limits", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		writeJSON(w, 200, limitsOf(c.Config()))
	})
	api("PUT /api/limits", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		var b struct {
			MaxSteps      *int     `json:"max_steps"`
			MaxAttempts   *int     `json:"max_attempts"`
			BudgetDayUSD  *float64 `json:"budget_day_usd"`
			BudgetTaskUSD *float64 `json:"budget_task_usd"`
		}
		if err := decode(r, &b); err != nil {
			fail(w, 400, err)
			return
		}
		if b.MaxSteps == nil && b.MaxAttempts == nil && b.BudgetDayUSD == nil && b.BudgetTaskUSD == nil {
			fail(w, 400, errors.New("max_steps or max_attempts or budget_day_usd or budget_task_usd is required"))
			return
		}
		err := c.UpdateConfig(func(cfg *config.Config) error {
			if b.MaxSteps != nil {
				if *b.MaxSteps < 1 || *b.MaxSteps > 10000 {
					return fmt.Errorf("max_steps must be between 1 and 10000")
				}
				cfg.MaxSteps = *b.MaxSteps
			}
			if b.MaxAttempts != nil {
				if *b.MaxAttempts < 1 || *b.MaxAttempts > 100 {
					return fmt.Errorf("max_attempts must be between 1 and 100")
				}
				cfg.MaxAttempts = *b.MaxAttempts
			}
			if b.BudgetDayUSD != nil {
				if *b.BudgetDayUSD < 0 {
					return fmt.Errorf("budget_day_usd must be 0 or more")
				}
				cfg.Budget.DayUSD = *b.BudgetDayUSD
			}
			if b.BudgetTaskUSD != nil {
				if *b.BudgetTaskUSD < 0 {
					return fmt.Errorf("budget_task_usd must be 0 or more")
				}
				cfg.Budget.TaskUSD = *b.BudgetTaskUSD
			}
			return nil
		})
		if err != nil {
			fail(w, 400, err)
			return
		}
		if b.BudgetDayUSD != nil && !c.overDayBudget() {
			c.clearDayBudgetGates()
		}
		writeJSON(w, 200, limitsOf(c.Config()))
	})
	api("GET /api/repos", true, func(w http.ResponseWriter, r *http.Request, _ *caller) { writeJSON(w, 200, c.repoList()) })
	api("PUT /api/repos/{name}", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		var b RepoInput
		if err := decode(r, &b); err != nil {
			fail(w, 400, err)
			return
		}
		name := r.PathValue("name")
		repo, hasToken, err := c.PutRepo(name, b)
		if err != nil {
			fail(w, 400, err)
			return
		}
		writeJSON(w, 200, repoInfo{name, repo.Path, repo.BaseBranch(), repo.Remote, hasToken})
	})
	api("DELETE /api/repos/{name}", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		name := r.PathValue("name")
		err := c.UpdateConfig(func(cfg *config.Config) error {
			delete(cfg.Repos, name)
			return nil
		})
		if err == nil {
			_ = secrets.Delete(c.DB, "token", secrets.RepoScope(name))
		}
		ok(w, err)
	})

	// plugins (MCP servers) and the secrets they reference
	api("GET /api/plugins", true, func(w http.ResponseWriter, r *http.Request, _ *caller) { writeJSON(w, 200, c.pluginList()) })
	api("PUT /api/plugins/{name}", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		var p config.Plugin
		if err := decode(r, &p); err != nil {
			fail(w, 400, err)
			return
		}
		if err := c.PutPlugin(r.PathValue("name"), p); err != nil {
			fail(w, 400, err)
			return
		}
		writeJSON(w, 200, c.pluginList())
	})
	api("DELETE /api/plugins/{name}", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		name := r.PathValue("name")
		ok(w, c.UpdateConfig(func(cfg *config.Config) error {
			delete(cfg.Plugins, name)
			return nil
		}))
	})
	api("POST /api/plugins/{name}/test", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		start := time.Now()
		tools, err := plugins.Probe(c.Config(), c.DB, r.PathValue("name"))
		out := map[string]any{"ok": err == nil, "ms": time.Since(start).Milliseconds(), "tools": []map[string]string{}}
		var list []map[string]string
		for _, t := range tools {
			list = append(list, map[string]string{"name": t.Name, "description": t.Description})
		}
		if list != nil {
			out["tools"] = list
		}
		if err != nil {
			out["error"] = err.Error()
		}
		writeJSON(w, 200, out)
	})
	api("GET /api/secrets", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		l, err := secrets.List(c.DB)
		if err != nil {
			fail(w, 500, err)
			return
		}
		out := []secrets.Info{}
		for _, s := range l {
			// Provider keys and repo PATs are managed by their own forms, not on the secrets tab.
			if !strings.HasPrefix(s.Scope, "provider:") && !strings.HasPrefix(s.Scope, "repo:") {
				out = append(out, s)
			}
		}
		writeJSON(w, 200, out)
	})
	api("PUT /api/secrets/{name}", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		var b struct {
			Scope string `json:"scope"`
			Value string `json:"value"`
		}
		if err := decode(r, &b); err != nil {
			fail(w, 400, err)
			return
		}
		if b.Scope == "" {
			b.Scope = "global"
		}
		if b.Scope != "global" && !strings.HasPrefix(b.Scope, "plugin:") && !strings.HasPrefix(b.Scope, "task:") {
			fail(w, 400, fmt.Errorf("scope must be global, plugin:<name> or task:<id>"))
			return
		}
		if b.Value == "" {
			fail(w, 400, fmt.Errorf("empty value"))
			return
		}
		ok(w, secrets.Put(c.DB, r.PathValue("name"), b.Scope, b.Value, 0))
	})
	api("DELETE /api/secrets/{name}", true, func(w http.ResponseWriter, r *http.Request, _ *caller) {
		scope := r.URL.Query().Get("scope")
		if scope == "" {
			scope = "global"
		}
		ok(w, secrets.Delete(c.DB, r.PathValue("name"), scope))
	})

	// web UI: static files with SPA fallback. An unknown /api path is a 404 in JSON, not the SPA shell,
	// so a typo in a client call cannot look like a success.
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			fail(w, 404, fmt.Errorf("no such API route: %s", r.URL.Path))
			return
		}
		if webDir == "" {
			http.Error(w, "web UI not built: run `npm run build` in web/", 404)
			return
		}
		p := filepath.Join(webDir, filepath.Clean("/"+r.URL.Path))
		if st, err := os.Stat(p); err != nil || st.IsDir() {
			p = filepath.Join(webDir, "index.html")
		}
		http.ServeFile(w, r, p)
	})
	return mux
}

// uploadAttachment parses a multipart upload: exactly one file in the field "file", at most 20 MiB.
// The stored name is the base name without control characters, capped at 200 runes.
func (c *Core) uploadAttachment(w http.ResponseWriter, r *http.Request) (*db.Attachment, error) {
	r.Body = http.MaxBytesReader(w, r.Body, 20<<20)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) || strings.Contains(err.Error(), "request body too large") {
			return nil, errors.New("file larger than 20 MiB")
		}
		return nil, err
	}
	if r.MultipartForm == nil || len(r.MultipartForm.File["file"]) != 1 {
		return nil, errors.New("exactly one file in the multipart field \"file\" is required")
	}
	fh := r.MultipartForm.File["file"][0]
	name := sanitizeName(fh.Filename)
	if name == "" {
		return nil, errors.New("file name is required")
	}
	f, err := fh.Open()
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, errors.New("empty file")
	}
	mime := fh.Header.Get("Content-Type")
	if mime == "" {
		mime = "application/octet-stream"
	}
	return attachments.Save(c.DB, name, mime, data)
}

// sanitizeName reduces an uploaded file name to a safe base name; "" when nothing is left.
func sanitizeName(s string) string {
	s = filepath.Base(strings.ReplaceAll(s, "\\", "/"))
	if s == "." || s == ".." {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		if r >= 0x20 && r != 0x7f {
			b.WriteRune(r)
		}
	}
	out := []rune(b.String())
	if len(out) > 200 {
		out = out[:200]
	}
	return string(out)
}

func (c *Core) stream(w http.ResponseWriter, r *http.Request, _ *caller) {
	fl, ok := w.(http.Flusher)
	if !ok {
		fail(w, 500, errors.New("streaming unsupported"))
		return
	}
	w.Header().Set("content-type", "text/event-stream")
	w.Header().Set("cache-control", "no-cache")
	ch := make(chan []byte, 256)
	c.hub.mu.Lock()
	c.hub.subs[ch] = true
	c.hub.mu.Unlock()
	defer func() {
		c.hub.mu.Lock()
		delete(c.hub.subs, ch)
		c.hub.mu.Unlock()
	}()
	_, _ = w.Write([]byte("event: state\ndata: {}\n\n"))
	fl.Flush()
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case m := <-ch:
			_, _ = w.Write(m)
			fl.Flush()
		case <-ping.C:
			_, _ = w.Write([]byte(": ping\n\n"))
			fl.Flush()
		}
	}
}

// PutProvider saves a provider entry; a given key is stored encrypted, never in config.json.
func (c *Core) PutProvider(name string, p config.Provider, apiKey string) error {
	if p.Kind != "anthropic" && p.Kind != "openai" && p.Kind != "mock" {
		return fmt.Errorf("kind must be anthropic, openai or mock")
	}
	if p.Kind == "openai" && p.BaseURL == "" {
		return fmt.Errorf("base_url is required for openai-compatible providers")
	}
	if apiKey != "" {
		if err := secrets.Put(c.DB, "api_key", "provider:"+name, apiKey, 0); err != nil {
			return err
		}
	}
	return c.UpdateConfig(func(cfg *config.Config) error {
		cfg.Providers[name] = p
		return nil
	})
}

func TestProvider(cfg *config.Config, d *db.DB, name, model string) map[string]any {
	start := time.Now()
	out := map[string]any{"ok": false}
	spec, m, err := llm.Resolve(cfg, d, name+"/"+model)
	if err == nil {
		var p llm.Provider
		if p, err = llm.New(spec); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			var resp *llm.Response
			resp, err = p.Chat(ctx, llm.Request{Model: m, System: "Reply with one short word.", MaxTokens: 32,
				Params:   cfg.ModelParams[name+"/"+model],
				Messages: []llm.Msg{{Role: "user", Content: []llm.Block{{Type: "text", Text: "ping"}}}}})
			if err == nil {
				for _, b := range resp.Content {
					if b.Type == "text" {
						out["reply"] = b.Text
					}
				}
				out["ok"] = true
			}
		}
	}
	if err != nil {
		out["error"] = err.Error()
	}
	out["ms"] = time.Since(start).Milliseconds()
	return out
}

type repoInfo struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	Base     string `json:"base"`
	Remote   string `json:"remote"`
	HasToken bool   `json:"has_token"`
}

func (c *Core) repoList() []repoInfo {
	out := []repoInfo{}
	for n, r := range c.Config().Repos {
		hasToken, _ := secrets.Exists(c.DB, "token", secrets.RepoScope(n))
		out = append(out, repoInfo{n, r.Path, r.BaseBranch(), r.Remote, hasToken})
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

type limitsInfo struct {
	MaxSteps      int     `json:"max_steps"`
	MaxAttempts   int     `json:"max_attempts"`
	BudgetDayUSD  float64 `json:"budget_day_usd"`
	BudgetTaskUSD float64 `json:"budget_task_usd"`
}

func limitsOf(cfg *config.Config) limitsInfo {
	return limitsInfo{MaxSteps: cfg.MaxSteps, MaxAttempts: cfg.MaxAttempts, BudgetDayUSD: cfg.Budget.DayUSD, BudgetTaskUSD: cfg.Budget.TaskUSD}
}

// ---- /api/state

type agentView struct {
	SessionID    string  `json:"session_id"`
	TaskKey      *string `json:"task_key"`
	Role         string  `json:"role"`
	Model        string  `json:"model"`
	State        string  `json:"state"`
	PID          *int64  `json:"pid"`
	TTLLeft      *int64  `json:"ttl_left_s"`
	CostUSD      float64 `json:"cost_usd"`
	TokensIn     int64   `json:"tokens_in"`
	TokensOut    int64   `json:"tokens_out"`
	Activity     string  `json:"activity"`
	WaitingHuman bool    `json:"waiting_human"`
	StartedAt    int64   `json:"started_at"`
}

func (c *Core) State() map[string]any {
	tasks, _ := c.DB.Tasks(`where state not in ('merged','aborted','failed') or state = 'failed' or id in (select id from tasks where state in ('merged','aborted') order by updated_at desc limit 50) order by priority, id`)
	if tasks == nil {
		tasks = []*db.Task{}
	}
	qs, _ := c.DB.Questions(`where state = 'open' order by id`)
	if qs == nil {
		qs = []*db.Question{}
	}
	waiting := map[string]bool{}
	for _, q := range qs {
		waiting[q.SessionID] = true
	}
	// Sessions still own an open question even after the retry ladder killed them; include those rows
	// so the question has a pane to appear in.
	sess, _ := c.DB.Sessions(`where state in ('running','hibernated') or id in (select session_id from questions where state = 'open') order by created_at`)
	var agents []agentView
	c.mu.Lock()
	for _, s := range sess {
		a := agentView{SessionID: s.ID, Role: s.Role, Model: s.Model, State: s.State, CostUSD: s.CostUSD, TokensIn: s.TokensIn, TokensOut: s.TokensOut, WaitingHuman: waiting[s.ID], StartedAt: s.CreatedAt}
		if s.TaskID != nil {
			k := db.TaskKey(*s.TaskID)
			a.TaskKey = &k
		}
		if s.ID == c.coordSession() {
			a.Activity = c.coordActivity()
		} else if p, ok := c.procs[s.ID]; ok {
			pid := int64(p.cmd.Process.Pid)
			left := int64(c.Config().LeaseTTLSec) - int64(time.Since(p.lastHB).Seconds())
			a.PID, a.TTLLeft, a.Activity = &pid, &left, p.activity
		} else if s.State == "hibernated" {
			a.Activity = "paused: waiting for the human"
		} else if waiting[s.ID] {
			// A session killed by the retry ladder can still own an open question; show its pane.
			a.State = "hibernated"
			a.Activity = "stopped: waiting for the human"
		} else {
			continue // stale row of a dead process
		}
		agents = append(agents, a)
	}
	used := c.running()
	c.mu.Unlock()
	if agents == nil {
		agents = []agentView{}
	}
	y, m, d := time.Now().Date()
	dayStart := time.Date(y, m, d, 0, 0, 0, 0, time.Local).UnixMilli()
	spent := c.DB.SpentSince(dayStart)
	counts := map[string]int{}
	for _, t := range tasks {
		counts[t.State]++
	}
	var repos []string
	for n := range c.Config().Repos {
		repos = append(repos, n)
	}
	sort.Strings(repos)
	if repos == nil {
		repos = []string{}
	}
	return map[string]any{
		"tasks": tasks, "agents": agents, "questions": qs,
		"slots":        map[string]int{"used": used, "total": c.Config().Slots},
		"budget":       map[string]float64{"day_usd": c.Config().Budget.DayUSD, "spent_today_usd": spent},
		"queue":        map[string]int{"queued": counts["queued"], "leased": counts["running"] + counts["review"], "gate": counts["gate"]},
		"tokens_per_s": c.tok.perSec(),
		"repos":        repos,
	}
}

type pluginInfo struct {
	Name string `json:"name"`
	config.Plugin
}

// pluginList shows env and header values only when they are secret handles; literal values are masked.
func (c *Core) pluginList() []pluginInfo {
	mask := func(m map[string]string) map[string]string {
		out := map[string]string{}
		for k, v := range m {
			if secrets.HandleRE.ReplaceAllString(v, "") == "" || !looksSecret(k) {
				out[k] = v
			} else {
				out[k] = "••••"
			}
		}
		return out
	}
	out := []pluginInfo{}
	for n, p := range c.Config().Plugins {
		p.Env, p.Headers = mask(p.Env), mask(p.Headers)
		if p.Roles == nil {
			p.Roles = []string{}
		}
		out = append(out, pluginInfo{n, p})
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

var pluginName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)

func looksSecret(k string) bool {
	k = strings.ToLower(k)
	for _, w := range []string{"key", "token", "secret", "password", "auth"} {
		if strings.Contains(k, w) {
			return true
		}
	}
	return false
}

// PutPlugin validates and saves a plugin. A masked value ("••••") from the UI keeps the stored one.
func (c *Core) PutPlugin(name string, p config.Plugin) error {
	if !pluginName.MatchString(name) || strings.Contains(name, plugins.Sep) {
		return fmt.Errorf("plugin name must match [A-Za-z0-9_-]+ and must not contain %q", plugins.Sep)
	}
	if (p.Command == "") == (p.URL == "") {
		return fmt.Errorf("set exactly one of command (stdio) or url (HTTP)")
	}
	for _, r := range p.Roles {
		if r != "coordinator" && r != "worker" {
			return fmt.Errorf("unknown role %q", r)
		}
	}
	return c.UpdateConfig(func(cfg *config.Config) error {
		old := cfg.Plugins[name]
		keep := func(nw, od map[string]string) {
			for k, v := range nw {
				if v == "••••" {
					nw[k] = od[k]
				}
			}
		}
		keep(p.Env, old.Env)
		keep(p.Headers, old.Headers)
		cfg.Plugins[name] = p
		return nil
	})
}
