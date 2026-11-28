package llm

import (
	"fmt"
	"os"
	"sort"

	"code418/internal/config"
	"code418/internal/db"
	"code418/internal/secrets"
)

// Presets work without any config entry: `openrouter/<model>` just needs OPENROUTER_API_KEY or a stored key.
var Presets = map[string]config.Provider{
	"anthropic":  {Kind: "anthropic", APIKeyEnv: "ANTHROPIC_API_KEY"},
	"openai":     {Kind: "openai", BaseURL: "https://api.openai.com/v1", APIKeyEnv: "OPENAI_API_KEY"},
	"openrouter": {Kind: "openai", BaseURL: "https://openrouter.ai/api/v1", APIKeyEnv: "OPENROUTER_API_KEY"},
	"deepseek":   {Kind: "openai", BaseURL: "https://api.deepseek.com/v1", APIKeyEnv: "DEEPSEEK_API_KEY"},
	"gemini":     {Kind: "openai", BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai", APIKeyEnv: "GEMINI_API_KEY"},
	"mistral":    {Kind: "openai", BaseURL: "https://api.mistral.ai/v1", APIKeyEnv: "MISTRAL_API_KEY"},
	"xai":        {Kind: "openai", BaseURL: "https://api.x.ai/v1", APIKeyEnv: "XAI_API_KEY"},
	"groq":       {Kind: "openai", BaseURL: "https://api.groq.com/openai/v1", APIKeyEnv: "GROQ_API_KEY"},
	"ollama":     {Kind: "openai", BaseURL: "http://localhost:11434/v1"},
	"vllm":       {Kind: "openai", BaseURL: "http://localhost:8000/v1"},
	"lmstudio":   {Kind: "openai", BaseURL: "http://localhost:1234/v1"},
	"mock":       {Kind: "mock"},
}

func Lookup(cfg *config.Config, name string) (config.Provider, bool, bool) {
	if p, ok := cfg.Providers[name]; ok {
		return p, true, false
	}
	p, ok := Presets[name]
	return p, ok, ok
}

// APIKey: stored (encrypted) key first, then the env var.
func APIKey(d *db.DB, name string, p config.Provider) (string, error) {
	v, ok, err := secrets.Get(d, "api_key", "provider:"+name)
	if err != nil || ok {
		return v, err
	}
	if p.APIKeyEnv != "" {
		return os.Getenv(p.APIKeyEnv), nil
	}
	return "", nil
}

// Resolve turns a model ref into a provider spec (with key) and the model id.
func Resolve(cfg *config.Config, d *db.DB, ref string) (Spec, string, error) {
	name, model, err := SplitRef(ref)
	if err != nil {
		return Spec{}, "", err
	}
	p, ok, _ := Lookup(cfg, name)
	if !ok {
		return Spec{}, "", fmt.Errorf("unknown provider %q: add it on the PROVIDERS tab or with `code418 provider add %s --url ...`", name, name)
	}
	key, err := APIKey(d, name, p)
	if err != nil {
		return Spec{}, "", err
	}
	return Spec{Kind: p.Kind, BaseURL: p.BaseURL, APIKey: key, Extra: p.Extra}, model, nil
}

type Info struct {
	Name      string         `json:"name"`
	Kind      string         `json:"kind"`
	BaseURL   *string        `json:"base_url"`
	APIKeyEnv *string        `json:"api_key_env"`
	HasKey    bool           `json:"has_key"`
	Preset    bool           `json:"preset"`
	Extra     map[string]any `json:"extra"`
}

func List(cfg *config.Config, d *db.DB) []Info {
	names := map[string]bool{}
	for n := range cfg.Providers {
		names[n] = true
	}
	for n := range Presets {
		names[n] = true
	}
	var out []Info
	for n := range names {
		p, _, preset := Lookup(cfg, n)
		key, _ := APIKey(d, n, p)
		i := Info{Name: n, Kind: p.Kind, HasKey: key != "", Preset: preset, Extra: p.Extra}
		if p.BaseURL != "" {
			i.BaseURL = &p.BaseURL
		}
		if p.APIKeyEnv != "" {
			i.APIKeyEnv = &p.APIKeyEnv
		}
		out = append(out, i)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

func Cost(cfg *config.Config, ref string, in, out int64) float64 {
	p, ok := cfg.Prices[ref]
	if !ok {
		return 0
	}
	return (float64(in)*p[0] + float64(out)*p[1]) / 1e6
}
