// Package prompts holds per-role system prompt templates: defaults are embedded, overrides live in the config dir.
package prompts

import (
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"code418/internal/config"
	"code418/internal/db"
	"code418/internal/skills"
)

//go:embed defaults/*.md
var defaults embed.FS

func overridePath(role string) string {
	return filepath.Join(config.ConfigDir(), "prompts", role+".md")
}

func valid(role string) error {
	for _, r := range config.Roles {
		if r == role {
			return nil
		}
	}
	return fmt.Errorf("unknown role %q", role)
}

func Default(role string) (string, error) {
	if err := valid(role); err != nil {
		return "", err
	}
	b, err := defaults.ReadFile("defaults/" + role + ".md")
	return string(b), err
}

func Overridden(role string) bool { _, err := os.Stat(overridePath(role)); return err == nil }

func Template(role string) (string, error) {
	if b, err := os.ReadFile(overridePath(role)); err == nil {
		return string(b), nil
	}
	return Default(role)
}

func Save(role, tpl string) error {
	if err := valid(role); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(overridePath(role)), 0o700); err != nil {
		return err
	}
	return os.WriteFile(overridePath(role), []byte(tpl), 0o600)
}

func Reset(role string) error {
	err := os.Remove(overridePath(role))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// OverridePath is exposed for `code418 prompt edit`, which opens it in $EDITOR.
func OverridePath(role string) string { return overridePath(role) }

var varRE = regexp.MustCompile(`\{\{(\w+)\}\}`)

// Render fills {{role}}, {{skills}} and the given vars. Unknown placeholders stay as they are
// (so `{{secret:name}}` handles in the text are untouched: they contain a colon and never match).
func Render(d *db.DB, role string, vars map[string]string) (string, error) {
	tpl, err := Template(role)
	if err != nil {
		return "", err
	}
	all := map[string]string{"role": role, "skills": skills.Catalog(d, role)}
	for k, v := range vars {
		all[k] = v
	}
	return varRE.ReplaceAllStringFunc(tpl, func(m string) string {
		if v, ok := all[m[2:len(m)-2]]; ok {
			return v
		}
		return m
	}), nil
}

type Info struct {
	Role       string `json:"role"`
	Overridden bool   `json:"overridden"`
	Template   string `json:"template"`
	Rendered   string `json:"rendered"`
}

func Describe(d *db.DB, role string) (*Info, error) {
	tpl, err := Template(role)
	if err != nil {
		return nil, err
	}
	r, _ := Render(d, role, map[string]string{"task": "(task brief goes here)", "state": "(state snapshot)", "events": "(new events)"})
	return &Info{Role: role, Overridden: Overridden(role), Template: tpl, Rendered: r}, nil
}
