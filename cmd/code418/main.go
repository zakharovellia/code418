// code418: agent coordinator. `code418 serve` runs the core, HTTP API and web UI; the rest are admin commands.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"code418/internal/agent"
	"code418/internal/attachments"
	"code418/internal/config"
	"code418/internal/core"
	"code418/internal/db"
	"code418/internal/llm"
	"code418/internal/plugins"
	"code418/internal/prompts"
	"code418/internal/secrets"
	"code418/internal/skills"
)

const usage = `code418 — agent coordinator

  serve [--web DIR] [--addr HOST:PORT]      run the core, HTTP API and web UI (CODE418_ADDR also sets the address)
  coordinator restart                       restart the coordinator with a clean session (workers keep running)
  task add <repo> <title> [--body B] [--priority N] [--budget USD] [--attach FILE]...
  task list | budget <T-key> <USD>
  repo add <name> <path> [--base main] [--remote URL] [--token] | list | rm <name>
                                            missing path is cloned from --remote or git-initialized
  provider add <name> [--kind openai|anthropic] [--url URL] [--key] [--key-env VAR] [--extra JSON]
  provider list | test <name> <model> | models <name> | rm <name>
  models show | set <role> <ref,ref,...>    refs look like <provider>/<model>, weakest first
  skills install <git-url|dir> [--path SUBDIR] [--name SOURCE] | list | show <name>
  skills roles <name> <role,role> | auto <name> on|off | rm <source>
  prompt show <role> | edit <role> | reset <role>      roles: coordinator, worker
  plugin add <name> (--command "npx -y srv" | --url URL) [--env K=V]... [--header K=V]... [--roles worker,coordinator] [--allow a,b]
  plugin list | test <name> | enable <name> | disable <name> | rm <name>
                                            values may use {{secret:name}}; tools appear as <plugin>__<tool>
  secret set <name> [--task T-1 | --plugin P] | list | rm <name> [--task T-1 | --plugin P]
  token create <name> | list | rm <name>

Config: ` + "~/.config/code418/config.json" + `   Data: ` + "~/.local/share/code418" + ` (CODE418_HOME overrides both)
`

func main() {
	if len(os.Args) < 2 {
		fmt.Print(usage)
		os.Exit(2)
	}
	if os.Args[1] == "agent" { // internal: started by the core, speaks JSON lines on stdin/stdout
		os.Exit(agent.Main(os.Stdin, os.Stdout))
	}
	cfg, err := config.Load()
	check(err)
	d, err := db.Open()
	check(err)
	args := os.Args[2:]
	switch os.Args[1] {
	case "serve":
		serve(cfg, d, args)
	case "coordinator":
		coordinatorCmd(cfg, args)
	case "task":
		taskCmd(cfg, d, args)
	case "repo":
		repoCmd(cfg, d, args)
	case "provider":
		providerCmd(cfg, d, args)
	case "models":
		modelsCmd(cfg, args)
	case "skills":
		skillsCmd(d, args)
	case "prompt":
		promptCmd(d, args)
	case "plugin":
		pluginCmd(cfg, d, args)
	case "secret":
		secretCmd(d, args)
	case "token":
		tokenCmd(d, args)
	default:
		fmt.Print(usage)
		os.Exit(2)
	}
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func need(args []string, n int, what string) {
	if len(args) < n {
		fmt.Fprintln(os.Stderr, "usage: code418 "+what)
		os.Exit(2)
	}
}

// flags splits positional args from --flags (flags may come after positionals).
func flags(args []string, fs *flag.FlagSet) []string {
	var pos []string
	for len(args) > 0 {
		if strings.HasPrefix(args[0], "--") {
			check(fs.Parse(args))
			args = fs.Args()
			continue
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
	return pos
}

func serve(cfg *config.Config, d *db.DB, args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	web := fs.String("web", "", "directory of the built web UI (default: web/dist next to the binary or in the cwd)")
	addrFlag := fs.String("addr", os.Getenv("CODE418_ADDR"), "listen address, overrides http.host/port from the config (e.g. 0.0.0.0:4180 in a container)")
	flags(args, fs)
	if *web == "" {
		exe, _ := os.Executable()
		for _, cand := range []string{filepath.Join(filepath.Dir(exe), "..", "web", "dist"), filepath.Join(filepath.Dir(exe), "web", "dist"), "web/dist"} {
			if _, err := os.Stat(filepath.Join(cand, "index.html")); err == nil {
				*web, _ = filepath.Abs(cand)
				break
			}
		}
	}
	tok, err := core.EnsureAdminToken(d)
	check(err)
	c := core.New(cfg, d)
	c.Start()
	addr := fmt.Sprintf("%s:%d", cfg.HTTP.Host, cfg.HTTP.Port)
	if *addrFlag != "" {
		addr = *addrFlag
	}
	// Record the effective address so CLI commands reach this server when --addr or CODE418_ADDR is used.
	check(config.SaveAddr(addr))
	fmt.Printf("code418 serving on http://%s/#token=%s\n", addr, tok)
	if *web == "" {
		fmt.Println("web UI not found: build it with `cd web && npm install && npm run build`")
	}
	check(http.ListenAndServe(addr, c.Handler(*web)))
}

// api calls the running server with the admin token.
func api(cfg *config.Config, method, path string, body any) ([]byte, error) {
	tok, err := os.ReadFile(filepath.Join(config.ConfigDir(), "admin.token"))
	if err != nil {
		return nil, fmt.Errorf("no admin token: start `code418 serve` first")
	}
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, "http://"+config.ClientAddr(cfg)+path, r)
	req.Header.Set("authorization", "Bearer "+strings.TrimSpace(string(tok)))
	req.Header.Set("content-type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("server not reachable (is `code418 serve` running?): %w", err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d: %s", res.StatusCode, b)
	}
	return b, nil
}

func coordinatorCmd(cfg *config.Config, args []string) {
	need(args, 1, "coordinator restart")
	switch args[0] {
	case "restart":
		b, err := api(cfg, "POST", "/api/coordinator/restart", nil)
		check(err)
		var r struct {
			SessionID string `json:"session_id"`
		}
		check(json.Unmarshal(b, &r))
		fmt.Println("coordinator restarted: session", r.SessionID)
	default:
		fmt.Fprintln(os.Stderr, "usage: code418 coordinator restart")
		os.Exit(2)
	}
}

func taskCmd(cfg *config.Config, d *db.DB, args []string) {
	need(args, 1, "task add|list|budget")
	switch args[0] {
	case "add":
		fs := flag.NewFlagSet("task", flag.ExitOnError)
		body := fs.String("body", "", "")
		prio := fs.Int("priority", 2, "")
		budget := fs.Float64("budget", 0, "")
		var attach []string
		fs.Func("attach", "", func(v string) error { attach = append(attach, v); return nil })
		pos := flags(args[1:], fs)
		need(pos, 2, "task add <repo> <title...>")
		var ids []int64
		for _, p := range attach {
			data, err := os.ReadFile(p)
			check(err)
			a, err := attachments.Save(d, filepath.Base(p), "", data)
			check(err)
			ids = append(ids, a.ID)
		}
		payload := map[string]any{"repo": pos[0], "title": strings.Join(pos[1:], " "), "body": *body, "priority": *prio, "budget_usd": *budget}
		if len(ids) > 0 {
			payload["attachment_ids"] = ids
		}
		b, err := api(cfg, "POST", "/api/tasks", payload)
		check(err)
		var t db.Task
		_ = json.Unmarshal(b, &t)
		fmt.Println(t.Key, t.State)
	case "list":
		ts, err := d.Tasks(`order by id desc limit 50`)
		check(err)
		for _, t := range ts {
			fmt.Printf("%-6s %-8s P%d %-16s %s\n", t.Key, t.State, t.Priority, t.Repo, t.Title)
		}
	case "budget":
		fs := flag.NewFlagSet("task", flag.ExitOnError)
		pos := flags(args[1:], fs)
		need(pos, 2, "task budget <T-key> <USD>")
		usd, err := strconv.ParseFloat(strings.TrimPrefix(pos[1], "$"), 64)
		check(err)
		if !(usd > 0) || math.IsInf(usd, 0) {
			fmt.Fprintln(os.Stderr, "usage: code418 task budget <T-key> <USD>")
			os.Exit(2)
		}
		b, err := api(cfg, "POST", "/api/tasks/"+url.PathEscape(pos[0])+"/budget", map[string]any{"budget_usd": usd})
		check(err)
		fmt.Println(string(b))
	}
}

func repoCmd(cfg *config.Config, d *db.DB, args []string) {
	need(args, 1, "repo add|list|rm")
	switch args[0] {
	case "add":
		fs := flag.NewFlagSet("repo", flag.ExitOnError)
		base := fs.String("base", "main", "")
		remote := fs.String("remote", "", "")
		token := fs.Bool("token", false, "prompt for a GitHub/GitLab PAT (stored encrypted)")
		pos := flags(args[1:], fs)
		need(pos, 2, "repo add <name> <path>")
		tok := ""
		if *token {
			tok = readSecret("PAT for " + pos[0] + ": ")
		}
		repo, _, err := core.New(cfg, d).PutRepo(pos[0], core.RepoInput{Path: pos[1], Base: *base, Remote: *remote, Token: tok})
		check(err)
		fmt.Println("added", pos[0], "→", repo.Path, "(restart serve to pick it up)")
	case "list":
		for n, r := range cfg.Repos {
			fmt.Printf("%-16s %s  base=%s remote=%s\n", n, r.Path, r.BaseBranch(), orDash(r.Remote))
		}
	case "rm":
		need(args, 2, "repo rm <name>")
		_, err := config.Mutate(func(c *config.Config) error {
			delete(c.Repos, args[1])
			return nil
		})
		check(err)
		_ = secrets.Delete(d, "token", secrets.RepoScope(args[1]))
	}
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// readSecret reads a line without echo when stdin is a terminal (stty), or plainly from a pipe.
// Echo is restored on Ctrl+C too, so the terminal is not left in a broken state.
func readSecret(prompt string) string {
	fmt.Fprint(os.Stderr, prompt)
	tty := exec.Command("stty", "-echo")
	tty.Stdin = os.Stdin
	echoOff := tty.Run() == nil
	restore := func() {
		on := exec.Command("stty", "echo")
		on.Stdin = os.Stdin
		_ = on.Run()
	}
	if echoOff {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		done := make(chan struct{})
		go func() {
			select {
			case <-sig:
				restore()
				fmt.Fprintln(os.Stderr)
				os.Exit(1)
			case <-done:
			}
		}()
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		close(done)
		signal.Stop(sig)
		restore()
		fmt.Fprintln(os.Stderr)
		return strings.TrimSpace(line)
	}
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	return strings.TrimSpace(line)
}

func providerCmd(cfg *config.Config, d *db.DB, args []string) {
	need(args, 1, "provider add|list|test|models|rm")
	switch args[0] {
	case "add":
		fs := flag.NewFlagSet("provider", flag.ExitOnError)
		kind := fs.String("kind", "", "")
		url := fs.String("url", "", "")
		key := fs.Bool("key", false, "prompt for an API key (stored encrypted)")
		keyEnv := fs.String("key-env", "", "")
		extra := fs.String("extra", "", "")
		pos := flags(args[1:], fs)
		need(pos, 1, "provider add <name> [--url URL] [--kind openai|anthropic] [--key]")
		p := llm.Presets[pos[0]]
		if *kind != "" {
			p.Kind = *kind
		}
		if p.Kind == "" {
			p.Kind = "openai"
		}
		if *url != "" {
			p.BaseURL = *url
		}
		if *keyEnv != "" {
			p.APIKeyEnv = *keyEnv
		}
		if *extra != "" {
			check(json.Unmarshal([]byte(*extra), &p.Extra))
		}
		k := ""
		if *key {
			k = readSecret("API key for " + pos[0] + ": ")
		}
		c := core.New(cfg, d)
		check(c.PutProvider(pos[0], p, k))
		fmt.Println("saved provider", pos[0])
	case "list":
		for _, i := range llm.List(cfg, d) {
			url := ""
			if i.BaseURL != nil {
				url = *i.BaseURL
			}
			fmt.Printf("%-12s %-9s key=%-5v preset=%-5v %s\n", i.Name, i.Kind, i.HasKey, i.Preset, url)
		}
	case "test":
		need(args, 3, "provider test <name> <model>")
		b, _ := json.MarshalIndent(core.TestProvider(cfg, d, args[1], args[2]), "", "  ")
		fmt.Println(string(b))
	case "models":
		need(args, 2, "provider models <name>")
		spec, _, err := llm.Resolve(cfg, d, args[1]+"/x")
		check(err)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		ids, err := llm.ListModels(ctx, spec)
		cancel()
		check(err)
		fmt.Println(strings.Join(ids, "\n"))
	case "rm":
		need(args, 2, "provider rm <name>")
		_, err := config.Mutate(func(c *config.Config) error {
			delete(c.Providers, args[1])
			return nil
		})
		check(err)
		_ = secrets.Delete(d, "api_key", "provider:"+args[1])
	}
}

func modelsCmd(cfg *config.Config, args []string) {
	if len(args) == 0 || args[0] == "show" {
		for _, r := range config.Roles {
			fmt.Printf("%-12s %s\n", r, strings.Join(cfg.Models[r], ", "))
		}
		return
	}
	need(args, 3, "models set <role> <ref,ref,...>")
	refs := strings.Split(args[2], ",")
	for _, r := range refs {
		_, _, err := llm.SplitRef(r)
		check(err)
	}
	_, err := config.Mutate(func(c *config.Config) error {
		c.Models[args[1]] = refs
		return nil
	})
	check(err)
}

func skillsCmd(d *db.DB, args []string) {
	need(args, 1, "skills install|list|show|roles|auto|rm")
	switch args[0] {
	case "install":
		fs := flag.NewFlagSet("skills", flag.ExitOnError)
		path := fs.String("path", "", "")
		name := fs.String("name", "", "")
		pos := flags(args[1:], fs)
		need(pos, 1, "skills install <git-url|dir> [--path SUBDIR] [--name SOURCE]")
		s, err := skills.Install(d, pos[0], *path, *name)
		check(err)
		fmt.Printf("installed %d skills\n", len(s))
		for _, x := range s {
			fmt.Printf("  %-28s auto=%-5v %s\n", x.Name, x.ModelInvocable, trim(x.Description, 90))
		}
	case "list":
		s, err := skills.List(d)
		check(err)
		for _, x := range s {
			fmt.Printf("%-12s %-28s auto=%-5v roles=%s\n", x.Source, x.Name, x.ModelInvocable, strings.Join(x.Roles, ","))
		}
	case "show":
		need(args, 2, "skills show <name>")
		body, _, err := skills.Load(d, args[1], "worker")
		check(err)
		fmt.Println(body)
	case "roles":
		need(args, 3, "skills roles <name> <role,role>")
		_, err := skills.Update(d, args[1], strings.Split(args[2], ","), nil)
		check(err)
	case "auto":
		need(args, 3, "skills auto <name> on|off")
		on := args[2] == "on"
		_, err := skills.Update(d, args[1], nil, &on)
		check(err)
	case "rm":
		need(args, 2, "skills rm <source>")
		check(skills.RemoveSource(d, args[1]))
	}
}

func promptCmd(d *db.DB, args []string) {
	need(args, 2, "prompt show|edit|reset <role>")
	role := args[1]
	switch args[0] {
	case "show":
		s, err := prompts.Render(d, role, map[string]string{"task": "(task brief)", "state": "(state)", "events": "(events)"})
		check(err)
		fmt.Println(s)
	case "edit":
		if !prompts.Overridden(role) {
			def, err := prompts.Default(role)
			check(err)
			check(prompts.Save(role, def))
		}
		ed := os.Getenv("VISUAL")
		if ed == "" {
			ed = os.Getenv("EDITOR")
		}
		if ed == "" {
			ed = "nano"
		}
		parts := strings.Fields(ed)
		if len(parts) == 0 {
			parts = []string{"nano"}
		}
		cmd := exec.Command(parts[0], append(parts[1:], prompts.OverridePath(role))...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		check(cmd.Run())
	case "reset":
		check(prompts.Reset(role))
	}
}

func secretCmd(d *db.DB, args []string) {
	need(args, 1, "secret set|list|rm")
	fs := flag.NewFlagSet("secret", flag.ExitOnError)
	task := fs.String("task", "", "")
	plugin := fs.String("plugin", "", "")
	pos := flags(args[1:], fs)
	scope := "global"
	if *plugin != "" {
		scope = "plugin:" + *plugin
	}
	if *task != "" {
		id, err := db.ParseKey(*task, "T")
		check(err)
		scope = secrets.TaskScope(id)
	}
	switch args[0] {
	case "set":
		need(pos, 1, "secret set <name> [--task T-1]")
		check(secrets.Put(d, pos[0], scope, readSecret("value for "+pos[0]+": "), 0))
		fmt.Println("stored", pos[0], "in", scope)
	case "list":
		l, err := secrets.List(d)
		check(err)
		for _, s := range l {
			fmt.Printf("%-24s %s\n", s.Name, s.Scope)
		}
	case "rm":
		need(pos, 1, "secret rm <name>")
		check(secrets.Delete(d, pos[0], scope))
	}
}

func tokenCmd(d *db.DB, args []string) {
	need(args, 1, "token create|list|rm")
	switch args[0] {
	case "create":
		need(args, 2, "token create <name>")
		t := secrets.NewToken()
		_, err := d.Exec(`insert into tokens (name, hash, admin, created_at) values (?, ?, 0, ?)`, args[1], secrets.HashToken(t), db.Now())
		check(err)
		fmt.Println(t)
		fmt.Fprintln(os.Stderr, "store it now: only its hash is kept. It may call POST/GET /api/tasks.")
	case "list":
		rows, err := d.Query(`select name, admin from tokens order by name`)
		check(err)
		for rows.Next() {
			var n string
			var a bool
			_ = rows.Scan(&n, &a)
			fmt.Printf("%-20s admin=%v\n", n, a)
		}
	case "rm":
		need(args, 2, "token rm <name>")
		_, err := d.Exec(`delete from tokens where name = ? and admin = 0`, args[1])
		check(err)
	}
}

func trim(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func kv(list []string) map[string]string {
	out := map[string]string{}
	for _, x := range list {
		k, v, ok := strings.Cut(x, "=")
		if !ok {
			check(fmt.Errorf("expected KEY=VALUE, got %q", x))
		}
		out[k] = v
	}
	return out
}

func pluginCmd(cfg *config.Config, d *db.DB, args []string) {
	need(args, 1, "plugin add|list|test|enable|disable|rm")
	c := core.New(cfg, d)
	switch args[0] {
	case "add":
		fs := flag.NewFlagSet("plugin", flag.ExitOnError)
		command := fs.String("command", "", "")
		url := fs.String("url", "", "")
		roles := fs.String("roles", "worker", "")
		allow := fs.String("allow", "", "")
		var env, headers multi
		fs.Var(&env, "env", "")
		fs.Var(&headers, "header", "")
		pos := flags(args[1:], fs)
		need(pos, 1, "plugin add <name> --command CMD | --url URL")
		p := config.Plugin{URL: *url, Env: kv(env), Headers: kv(headers), Roles: strings.Split(*roles, ",")}
		if *command != "" {
			parts := strings.Fields(*command)
			p.Command, p.Args = parts[0], parts[1:]
		}
		if *allow != "" {
			p.Allow = strings.Split(*allow, ",")
		}
		check(c.PutPlugin(pos[0], p))
		fmt.Println("saved plugin", pos[0], "(restart serve to pick it up)")
	case "list":
		for n, p := range cfg.Plugins {
			where := p.URL
			if p.Command != "" {
				where = p.Command + " " + strings.Join(p.Args, " ")
			}
			fmt.Printf("%-14s roles=%-20s disabled=%-5v %s\n", n, strings.Join(p.Roles, ","), p.Disabled, where)
		}
	case "test":
		need(args, 2, "plugin test <name>")
		tools, err := plugins.Probe(cfg, d, args[1])
		check(err)
		p := cfg.Plugins[args[1]]
		r := plugins.Resolved{Allow: p.Allow}
		for _, t := range tools {
			mark := ""
			if !r.Allowed(t.Name) {
				mark = " (not in allow-list)"
			}
			fmt.Printf("  %-36s %s%s\n", plugins.ToolName(args[1], t.Name), trim(t.Description, 80), mark)
		}
	case "enable", "disable":
		need(args, 2, "plugin enable|disable <name>")
		p, ok := cfg.Plugins[args[1]]
		if !ok {
			check(fmt.Errorf("unknown plugin %q", args[1]))
		}
		p.Disabled = args[0] == "disable"
		_, err := config.Mutate(func(c *config.Config) error {
			c.Plugins[args[1]] = p
			return nil
		})
		check(err)
	case "rm":
		need(args, 2, "plugin rm <name>")
		_, err := config.Mutate(func(c *config.Config) error {
			delete(c.Plugins, args[1])
			return nil
		})
		check(err)
	}
}
