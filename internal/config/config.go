// Package config holds paths and the JSON config file. Keys never live here: they go to the encrypted secrets table.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

type Provider struct {
	Kind      string         `json:"kind"` // anthropic | openai | mock
	BaseURL   string         `json:"base_url,omitempty"`
	APIKeyEnv string         `json:"api_key_env,omitempty"`
	Extra     map[string]any `json:"extra,omitempty"` // merged into every request body
}

type Repo struct {
	Path   string `json:"path"`
	Base   string `json:"base,omitempty"`
	Remote string `json:"remote,omitempty"` // clone/push URL; a PAT for it lives encrypted in secrets
}

func (r Repo) BaseBranch() string {
	if r.Base == "" {
		return "main"
	}
	return r.Base
}

var Roles = []string{"coordinator", "worker"}

// Plugin is an MCP server whose tools are given to agents of the listed roles.
// Env values and headers may contain {{secret:name}}; the core substitutes them from the encrypted store.
type Plugin struct {
	Command  string            `json:"command,omitempty"` // stdio transport
	Args     []string          `json:"args,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
	URL      string            `json:"url,omitempty"` // Streamable HTTP transport
	Headers  map[string]string `json:"headers,omitempty"`
	Roles    []string          `json:"roles"`
	Allow    []string          `json:"allow,omitempty"` // only these tools; empty = all
	Disabled bool              `json:"disabled,omitempty"`
}

type Config struct {
	HTTP struct {
		Host string `json:"host"`
		Port int    `json:"port"`
	} `json:"http"`
	Slots       int `json:"slots"`
	LeaseTTLSec int `json:"lease_ttl_sec"`
	// MaxSteps is the step budget of one worker attempt; MaxAttempts is how many failed attempts
	// a task gets before it goes to failed and asks the human. Both are editable in the UI.
	MaxSteps    int `json:"max_steps"`
	MaxAttempts int `json:"max_attempts"`
	Budget      struct {
		TaskUSD float64 `json:"task_usd"`
		DayUSD  float64 `json:"day_usd"`
	} `json:"budget"`
	Coordinator struct {
		Mode string `json:"mode"` // llm | rules
	} `json:"coordinator"`
	Providers map[string]Provider `json:"providers"`
	Models    map[string][]string `json:"models"` // role -> refs "<provider>/<model>", weakest first
	// ModelParams holds request body fields per model ref, merged after the provider's Extra.
	// It carries things like {"reasoning": {"effort": "low"}} or a larger max_tokens.
	ModelParams map[string]map[string]any `json:"model_params,omitempty"`
	// ContextWindows maps a model ref to its context window in tokens. When set, the request's
	// max_tokens is clamped so the estimated input plus the output still fit the window;
	// an absent entry turns the clamp off for that model.
	ContextWindows map[string]int        `json:"context_windows,omitempty"`
	Prices         map[string][2]float64 `json:"prices"` // ref -> USD per 1M tokens [in, out]
	Repos          map[string]Repo       `json:"repos"`
	Plugins        map[string]Plugin     `json:"plugins"`
	Notify         struct {
		Webhook string `json:"webhook,omitempty"`
	} `json:"notify"`
}

func Default() *Config {
	c := &Config{}
	c.HTTP.Host, c.HTTP.Port = "127.0.0.1", 4180
	c.Slots, c.LeaseTTLSec, c.MaxSteps, c.MaxAttempts = 4, 30, 250, 5
	c.Budget.TaskUSD, c.Budget.DayUSD = 2, 25
	c.Coordinator.Mode = "llm"
	c.Providers = map[string]Provider{}
	c.Models = map[string][]string{
		// The coordinator reviews every diff, so workers never run on the coordinator's model family.
		"coordinator": {"anthropic/claude-opus-5-5"},
		"worker":      {"openrouter/z-ai/glm-4.6", "openrouter/deepseek/deepseek-chat", "openrouter/google/gemini-2.5-pro"},
	}
	c.ModelParams = map[string]map[string]any{}
	c.ContextWindows = map[string]int{}
	c.Prices = map[string][2]float64{}
	c.Repos = map[string]Repo{}
	c.Plugins = map[string]Plugin{}
	return c
}

// Home is CODE418_HOME when set (tests, several instances), otherwise XDG-style dirs.
func ConfigDir() string {
	if h := os.Getenv("CODE418_HOME"); h != "" {
		return filepath.Join(h, "config")
	}
	d, _ := os.UserHomeDir()
	return filepath.Join(d, ".config", "code418")
}

func DataDir() string {
	if h := os.Getenv("CODE418_HOME"); h != "" {
		return filepath.Join(h, "data")
	}
	d, _ := os.UserHomeDir()
	return filepath.Join(d, ".local", "share", "code418")
}

func Path() string { return filepath.Join(ConfigDir(), "config.json") }

// AddrPath is where `serve` records the address it actually listens on, so CLI commands can reach it
// when --addr or CODE418_ADDR overrides http.host/port from the config.
func AddrPath() string { return filepath.Join(ConfigDir(), "serve.addr") }

// Clone deep-copies the config so a running server can publish a new snapshot without mutating the old one.
func (c *Config) Clone() *Config {
	if c == nil {
		return Default()
	}
	n := *c
	n.Providers = cloneMap(c.Providers)
	n.Repos = cloneMap(c.Repos)
	n.Plugins = cloneMap(c.Plugins)
	n.Prices = cloneMap(c.Prices)
	n.Models = make(map[string][]string, len(c.Models))
	for k, v := range c.Models {
		n.Models[k] = append([]string(nil), v...)
	}
	n.ModelParams = make(map[string]map[string]any, len(c.ModelParams))
	for ref, params := range c.ModelParams {
		n.ModelParams[ref] = cloneMap(params)
	}
	n.ContextWindows = cloneMap(c.ContextWindows)
	for k, p := range n.Plugins {
		p.Args = append([]string(nil), p.Args...)
		p.Roles = append([]string(nil), p.Roles...)
		p.Allow = append([]string(nil), p.Allow...)
		p.Env = cloneMap(p.Env)
		p.Headers = cloneMap(p.Headers)
		n.Plugins[k] = p
	}
	return &n
}

func cloneMap[V any](m map[string]V) map[string]V {
	if m == nil {
		return nil
	}
	out := make(map[string]V, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func EnsureDirs() error {
	for _, d := range []string{ConfigDir(), DataDir(), filepath.Join(DataDir(), "sessions"), filepath.Join(DataDir(), "worktrees"), filepath.Join(DataDir(), "skills")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	return nil
}

func Load() (*Config, error) {
	if err := EnsureDirs(); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(Path())
	if errors.Is(err, os.ErrNotExist) {
		c := Default()
		return c, Save(c)
	}
	if err != nil {
		return nil, err
	}
	c := Default()
	if err := json.Unmarshal(b, c); err != nil {
		return nil, err
	}
	for name, r := range c.Repos {
		r.Path = ExpandHome(r.Path)
		c.Repos[name] = r
	}
	return c, nil
}

var saveMu sync.Mutex // serializes saves inside one process; the lock file covers separate processes

// lockConfig takes the cross-process file lock that guards read-modify-write cycles on config.json.
func lockConfig() (*os.File, error) {
	lock, err := os.OpenFile(Path()+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		_ = lock.Close()
		return nil, err
	}
	return lock, nil
}

func unlockConfig(lock *os.File) {
	_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	_ = lock.Close()
}

func writeConfig(c *Config) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := Path() + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, Path())
}

// Save validates and writes the config atomically.
func Save(c *Config) error {
	saveMu.Lock()
	defer saveMu.Unlock()
	if err := EnsureDirs(); err != nil {
		return err
	}
	if err := c.Validate(); err != nil {
		return err
	}
	lock, err := lockConfig()
	if err != nil {
		return err
	}
	defer unlockConfig(lock)
	return writeConfig(c)
}

// Mutate loads the config while holding the file lock, applies fn and writes the result. The CLI and a
// running server both go through it, so neither can overwrite the other's edit with a stale copy.
func Mutate(fn func(*Config) error) (*Config, error) {
	saveMu.Lock()
	defer saveMu.Unlock()
	if err := EnsureDirs(); err != nil {
		return nil, err
	}
	lock, err := lockConfig()
	if err != nil {
		return nil, err
	}
	defer unlockConfig(lock)
	c := Default()
	if b, err := os.ReadFile(Path()); err == nil {
		if err := json.Unmarshal(b, c); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for name, r := range c.Repos {
		r.Path = ExpandHome(r.Path)
		c.Repos[name] = r
	}
	if err := fn(c); err != nil {
		return nil, err
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	if err := writeConfig(c); err != nil {
		return nil, err
	}
	return c, nil
}

// Validate rejects model refs that would panic the router or leave an empty model name.
func (c *Config) Validate() error {
	for role, refs := range c.Models {
		for _, ref := range refs {
			if _, _, err := SplitRef(ref); err != nil {
				return fmt.Errorf("models.%s: %w", role, err)
			}
		}
	}
	for ref := range c.ModelParams {
		if _, _, err := SplitRef(ref); err != nil {
			return fmt.Errorf("model_params: %w", err)
		}
	}
	for ref, w := range c.ContextWindows {
		if _, _, err := SplitRef(ref); err != nil {
			return fmt.Errorf("context_windows: %w", err)
		}
		if w <= 0 {
			return fmt.Errorf("context_windows.%s: window must be positive", ref)
		}
	}
	if c.MaxSteps < 1 {
		return fmt.Errorf("max_steps must be at least 1")
	}
	if c.MaxAttempts < 1 {
		return fmt.Errorf("max_attempts must be at least 1")
	}
	if c.Budget.TaskUSD < 0 {
		return fmt.Errorf("budget.task_usd must be 0 or more")
	}
	if c.Budget.DayUSD < 0 {
		return fmt.Errorf("budget.day_usd must be 0 or more")
	}
	return nil
}

// SplitRef mirrors llm.SplitRef without importing llm (which imports config).
func SplitRef(ref string) (provider, model string, err error) {
	i := strings.Index(ref, "/")
	if i <= 0 || i == len(ref)-1 {
		return "", "", fmt.Errorf("model ref %q must look like <provider>/<model>", ref)
	}
	model = ref[i+1:]
	if strings.Trim(model, "/:-") == "" {
		return "", "", fmt.Errorf("model ref %q has an empty model name", ref)
	}
	return ref[:i], model, nil
}

func ExpandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		h, _ := os.UserHomeDir()
		return filepath.Join(h, p[2:])
	}
	return p
}

// SaveAddr records the effective listen address for the CLI client.
func SaveAddr(addr string) error {
	if err := EnsureDirs(); err != nil {
		return err
	}
	return os.WriteFile(AddrPath(), []byte(addr), 0o600)
}

// ClientAddr is the address the CLI should call: the recorded serve address, then CODE418_ADDR, then the config.
// A wildcard listen address becomes loopback because the CLI runs on the same host.
func ClientAddr(c *Config) string {
	addr := ""
	if b, err := os.ReadFile(AddrPath()); err == nil {
		addr = strings.TrimSpace(string(b))
	}
	if addr == "" {
		addr = os.Getenv("CODE418_ADDR")
	}
	if addr == "" {
		addr = fmt.Sprintf("%s:%d", c.HTTP.Host, c.HTTP.Port)
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port)
}
