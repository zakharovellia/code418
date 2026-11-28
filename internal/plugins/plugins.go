// Package plugins turns configured MCP servers into tool sources: secret substitution, tool naming,
// and a pool of live clients for the coordinator (agents start their own clients inside their process group).
package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"sync"
	"time"

	"code418/internal/config"
	"code418/internal/db"
	"code418/internal/mcp"
	"code418/internal/secrets"
)

// Separator between plugin and tool in the name the model sees: "<plugin>__<tool>".
const Sep = "__"

var badChars = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// ToolName truncates at 64 characters with a hash suffix, so two long names cannot collide silently.
func ToolName(plugin, tool string) string {
	n := badChars.ReplaceAllString(plugin, "_") + Sep + badChars.ReplaceAllString(tool, "_")
	if len(n) > 64 {
		sum := sha256.Sum256([]byte(plugin + "\x00" + tool))
		n = n[:47] + "_" + hex.EncodeToString(sum[:8])
	}
	return n
}

// Resolved is a plugin ready to start, plus the secret values it carries (the agent redacts them from output).
type Resolved struct {
	Name    string            `json:"name"`
	Spec    mcp.Spec          `json:"spec"`
	Allow   []string          `json:"allow,omitempty"`
	Secrets map[string]string `json:"secrets,omitempty"`
}

// Resolve substitutes {{secret:x}} in env and headers: scope "plugin:<name>" first, then global.
func Resolve(d *db.DB, name string, p config.Plugin) (*Resolved, error) {
	r := &Resolved{Name: name, Allow: p.Allow, Secrets: map[string]string{},
		Spec: mcp.Spec{Command: p.Command, Args: p.Args, URL: p.URL, Env: map[string]string{}, Headers: map[string]string{}}}
	var firstErr error
	sub := func(s string) string {
		return secrets.HandleRE.ReplaceAllStringFunc(s, func(h string) string {
			key := secrets.HandleRE.FindStringSubmatch(h)[1]
			v, ok, err := secrets.Get(d, key, "plugin:"+name)
			if err == nil && !ok {
				v, ok, err = secrets.Get(d, key, "global")
			}
			if err != nil || !ok {
				if firstErr == nil {
					firstErr = fmt.Errorf("plugin %s: secret %q is not set (code418 secret set %s)", name, key, key)
				}
				return ""
			}
			r.Secrets[key] = v
			return v
		})
	}
	for k, v := range p.Env {
		r.Spec.Env[k] = sub(v)
	}
	for k, v := range p.Headers {
		r.Spec.Headers[k] = sub(v)
	}
	return r, firstErr
}

func has(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// ForRole resolves every enabled plugin of a role. A plugin with a missing secret is skipped with an error note.
func ForRole(cfg *config.Config, d *db.DB, role string) ([]*Resolved, []string) {
	var out []*Resolved
	var notes []string
	names := make([]string, 0, len(cfg.Plugins))
	for n := range cfg.Plugins {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		p := cfg.Plugins[n]
		if p.Disabled || !has(p.Roles, role) {
			continue
		}
		r, err := Resolve(d, n, p)
		if err != nil {
			notes = append(notes, err.Error())
			continue
		}
		out = append(out, r)
	}
	return out, notes
}

// Allowed applies the plugin's allow-list.
func (r *Resolved) Allowed(tool string) bool { return len(r.Allow) == 0 || has(r.Allow, tool) }

// Probe starts a plugin, lists all its tools (allow-list not applied) and stops it. Used by `plugin test` and the PLUGINS tab.
func Probe(cfg *config.Config, d *db.DB, name string) ([]mcp.Tool, error) {
	p, ok := cfg.Plugins[name]
	if !ok {
		return nil, fmt.Errorf("unknown plugin %q", name)
	}
	r, err := Resolve(d, name, p)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	c, err := mcp.Start(ctx, r.Spec)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	return c.Tools(ctx)
}

// ---- pool for the coordinator, which runs inside the core process

type entry struct {
	client *mcp.Client
	res    *Resolved
	tools  []mcp.Tool
	sig    string // spec + secrets; a change restarts the client so edits take effect without a core restart
}

// specSig fingerprints everything that decides how a plugin is started.
func specSig(r *Resolved) string {
	b, _ := json.Marshal(r)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

// Pool holds the live clients of one role (the coordinator's: it runs inside the core process).
type toolRef struct {
	plugin string
	tool   string
}

type Pool struct {
	role    string
	mu      sync.Mutex
	entries map[string]*entry
	names   map[string]toolRef // model-facing tool name -> plugin + tool
}

func NewPool(role string) *Pool {
	return &Pool{role: role, entries: map[string]*entry{}, names: map[string]toolRef{}}
}

// Tools starts missing clients and returns tools keyed by the model-facing name, plus notes about failures.
func (p *Pool) Tools(cfg *config.Config, d *db.DB) (map[string]mcp.Tool, []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	res, notes := ForRole(cfg, d, p.role)
	out := map[string]mcp.Tool{}
	want := map[string]bool{}
	for _, r := range res {
		want[r.Name] = true
		sig := specSig(r)
		e := p.entries[r.Name]
		if e != nil && e.sig != sig { // URL, args or secrets changed: drop the old process
			e.client.Close()
			delete(p.entries, r.Name)
			for n, ref := range p.names {
				if ref.plugin == r.Name {
					delete(p.names, n)
				}
			}
			e = nil
		}
		if e == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			c, err := mcp.Start(ctx, r.Spec)
			var tools []mcp.Tool
			if err == nil {
				tools, err = c.Tools(ctx)
			}
			cancel()
			if err != nil {
				notes = append(notes, fmt.Sprintf("plugin %s: %v", r.Name, err))
				if c != nil {
					c.Close()
				}
				continue
			}
			e = &entry{client: c, res: r, tools: tools, sig: sig}
			p.entries[r.Name] = e
		}
		for _, t := range e.tools {
			if r.Allowed(t.Name) {
				name := ToolName(r.Name, t.Name)
				out[name] = t
				p.names[name] = toolRef{plugin: r.Name, tool: t.Name}
			}
		}
	}
	for n, e := range p.entries { // plugins removed or disabled since the last turn
		if !want[n] {
			e.client.Close()
			delete(p.entries, n)
		}
	}
	for name, ref := range p.names {
		if !want[ref.plugin] {
			delete(p.names, name)
		}
	}
	return out, notes
}

// Call routes "<plugin>__<tool>" to its client. A failed call drops the client so the next turn restarts it.
func (p *Pool) Call(ctx context.Context, name string, args []byte) (string, error) {
	p.mu.Lock()
	ref, ok := p.names[name]
	e := p.entries[ref.plugin]
	p.mu.Unlock()
	if !ok || e == nil {
		return "", fmt.Errorf("plugin tool %s is not available", name)
	}
	out, err := e.client.Call(ctx, ref.tool, args)
	if err != nil {
		p.mu.Lock()
		if p.entries[ref.plugin] == e { // evict only the instance that failed
			e.client.Close()
			delete(p.entries, ref.plugin)
			for n, r := range p.names {
				if r.plugin == ref.plugin {
					delete(p.names, n)
				}
			}
		}
		p.mu.Unlock()
	}
	return secrets.Redact(out, e.res.Secrets), err
}

func (p *Pool) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for n, e := range p.entries {
		e.client.Close()
		delete(p.entries, n)
	}
	p.names = map[string]toolRef{}
}
