// Package skills installs SKILL.md bundles and builds the per-role catalog.
//
// How a model picks a skill: the system prompt carries one line per skill (name + description), never the full text.
// When the task matches a description, the model calls load_skill(name) and gets the full SKILL.md plus the list of
// reference files. Skills with `disable-model-invocation: true` stay out of the catalog and load only when a brief
// or the operator names them explicitly.
package skills

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"code418/internal/config"
	"code418/internal/db"
)

type Skill struct {
	Name           string   `json:"name"`
	Source         string   `json:"source"`
	Dir            string   `json:"dir"`
	Description    string   `json:"description"`
	ModelInvocable bool     `json:"model_invocable"`
	Roles          []string `json:"roles"`
}

func Root() string { return filepath.Join(config.DataDir(), "skills") }

var kvRE = regexp.MustCompile(`^([A-Za-z0-9_-]+):\s*(.*)$`)

// ParseFrontmatter reads `key: value` lines, quoted values and `>`/`|` blocks of indented lines.
func ParseFrontmatter(md string) map[string]string {
	out := map[string]string{}
	md = strings.ReplaceAll(md, "\r\n", "\n")
	if !strings.HasPrefix(md, "---\n") {
		return out
	}
	end := strings.Index(md[4:], "\n---")
	if end < 0 {
		return out
	}
	lines := strings.Split(md[4:4+end], "\n")
	for i := 0; i < len(lines); i++ {
		m := kvRE.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		v := strings.TrimSpace(m[2])
		switch {
		case v == ">" || v == "|" || v == ">-" || v == "|-":
			var parts []string
			for i+1 < len(lines) && (strings.HasPrefix(lines[i+1], " ") || strings.HasPrefix(lines[i+1], "\t")) {
				i++
				parts = append(parts, strings.TrimSpace(lines[i]))
			}
			sep := "\n"
			if strings.HasPrefix(v, ">") {
				sep = " "
			}
			v = strings.Join(parts, sep)
		case len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')):
			v = strings.ReplaceAll(v[1:len(v)-1], `\"`, `"`)
		}
		out[m[1]] = v
	}
	return out
}

var sourceName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// validSource rejects names that could escape <data>/skills or collide with the temp dirs Install creates.
func validSource(name string) error {
	if !sourceName.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("source name %q must match [A-Za-z0-9][A-Za-z0-9._-]* and must not contain \"..\"", name)
	}
	return nil
}

// validSubPath rejects absolute and parent-relative subpaths, which would read outside the cloned tree.
func validSubPath(p string) error {
	if p == "" {
		return nil
	}
	if filepath.IsAbs(p) || strings.HasPrefix(p, "-") {
		return fmt.Errorf("path %q must be relative", p)
	}
	for _, part := range strings.Split(filepath.ToSlash(p), "/") {
		if part == ".." {
			return fmt.Errorf("path %q must not contain ..", p)
		}
	}
	return nil
}

// Install copies a git repo (optionally only `path` inside it) or a local dir into <data>/skills/<source>
// and registers every SKILL.md below it. The copy lands in a temp dir and replaces the old install only on
// success, so a typo'd URL or a network failure does not destroy a working install.
func Install(d *db.DB, src, path, name string) ([]Skill, error) {
	source := name
	if source == "" {
		base := src
		if path != "" {
			base = path
		}
		source = strings.TrimSuffix(filepath.Base(strings.TrimRight(base, "/")), ".git")
	}
	if err := validSource(source); err != nil {
		return nil, err
	}
	if err := validSubPath(path); err != nil {
		return nil, err
	}
	dest := filepath.Join(Root(), source)
	if err := os.MkdirAll(Root(), 0o700); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp(Root(), ".install-"+source+"-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	isGit := strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") || strings.HasPrefix(src, "git@") || strings.HasSuffix(src, ".git")
	if isGit {
		if strings.HasPrefix(src, "-") {
			return nil, fmt.Errorf("git URL %q must not start with \"-\"", src)
		}
		clone, err := os.MkdirTemp("", "code418-skill-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(clone)
		args := []string{"clone", "--depth", "1", "--filter=blob:none"}
		if path != "" {
			args = append(args, "--sparse")
		}
		args = append(args, "--", src)
		if out, err := exec.Command("git", append(args, filepath.Join(clone, "repo"))...).CombinedOutput(); err != nil {
			return nil, fmt.Errorf("git clone: %s", out)
		}
		c := exec.Command("git", "sparse-checkout", "set", "--", path)
		c.Dir = filepath.Join(clone, "repo")
		if path != "" {
			if out, err := c.CombinedOutput(); err != nil {
				return nil, fmt.Errorf("sparse-checkout: %s", out)
			}
		}
		from := filepath.Join(clone, "repo", path)
		if _, err := os.Stat(from); err != nil {
			return nil, fmt.Errorf("path %q not found in %s", path, src)
		}
		if err := copyDir(from, tmp); err != nil {
			return nil, err
		}
	} else if err := copyDir(filepath.Join(config.ExpandHome(src), path), tmp); err != nil {
		return nil, err
	}
	if err := os.RemoveAll(dest); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, dest); err != nil {
		return nil, err
	}
	return Register(d, source, dest)
}

func copyDir(from, to string) error {
	return filepath.Walk(from, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		if info.IsDir() && info.Name() == ".git" {
			return filepath.SkipDir
		}
		target := filepath.Join(to, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o600)
	})
}

// Register (re)scans a source dir. Name clashes with another source get the "<source>:" prefix.
func Register(d *db.DB, source, dir string) ([]Skill, error) {
	if _, err := d.Exec(`delete from skills where source = ?`, source); err != nil {
		return nil, err
	}
	var out []Skill
	err := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || info.Name() != "SKILL.md" {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		fm := ParseFrontmatter(string(b))
		sdir := filepath.Dir(p)
		name := fm["name"]
		if name == "" {
			name = filepath.Base(sdir)
		}
		var n int
		_ = d.QueryRow(`select count(*) from skills where name = ?`, name).Scan(&n)
		if n > 0 {
			name = source + ":" + name
		}
		s := Skill{Name: name, Source: source, Dir: sdir, Description: fm["description"], ModelInvocable: fm["disable-model-invocation"] != "true", Roles: config.Roles}
		roles, _ := json.Marshal(s.Roles)
		if _, err := d.Exec(`insert into skills (name, source, dir, description, model_invocable, roles_json) values (?, ?, ?, ?, ?, ?)`,
			s.Name, s.Source, s.Dir, s.Description, s.ModelInvocable, string(roles)); err != nil {
			return err
		}
		out = append(out, s)
		return nil
	})
	return out, err
}

func List(d *db.DB) ([]Skill, error) {
	rows, err := d.Query(`select name, source, dir, description, model_invocable, roles_json from skills order by source, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Skill{}
	for rows.Next() {
		var s Skill
		var roles string
		if err := rows.Scan(&s.Name, &s.Source, &s.Dir, &s.Description, &s.ModelInvocable, &roles); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(roles), &s.Roles)
		out = append(out, s)
	}
	return out, rows.Err()
}

func Get(d *db.DB, name string) (*Skill, error) {
	all, err := List(d)
	if err != nil {
		return nil, err
	}
	for _, s := range all {
		if s.Name == name {
			return &s, nil
		}
	}
	return nil, fmt.Errorf("skill %q not found", name)
}

func Update(d *db.DB, name string, roles []string, invocable *bool) (*Skill, error) {
	if roles != nil {
		b, _ := json.Marshal(roles)
		if _, err := d.Exec(`update skills set roles_json = ? where name = ?`, string(b), name); err != nil {
			return nil, err
		}
	}
	if invocable != nil {
		if _, err := d.Exec(`update skills set model_invocable = ? where name = ?`, *invocable, name); err != nil {
			return nil, err
		}
	}
	return Get(d, name)
}

func RemoveSource(d *db.DB, source string) error {
	if err := validSource(source); err != nil {
		return err
	}
	if _, err := d.Exec(`delete from skills where source = ?`, source); err != nil {
		return err
	}
	return os.RemoveAll(filepath.Join(Root(), source))
}

func has(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Catalog is the block that goes into a role's system prompt.
func Catalog(d *db.DB, role string) string {
	all, _ := List(d)
	var lines, explicit []string
	for _, s := range all {
		if !has(s.Roles, role) {
			continue
		}
		if !s.ModelInvocable {
			explicit = append(explicit, s.Name)
			continue
		}
		desc := strings.Join(strings.Fields(s.Description), " ")
		if len(desc) > 400 {
			n := 400
			for n > 0 && !utf8.RuneStart(desc[n]) {
				n--
			}
			desc = desc[:n] + "…"
		}
		lines = append(lines, "- "+s.Name+": "+desc)
	}
	if len(lines) == 0 {
		lines = append(lines, "(no skills to pick by description)")
	}
	if len(explicit) > 0 {
		lines = append(lines, "", "Load these only when your brief or the operator names them: "+strings.Join(explicit, ", "))
	}
	return strings.Join(lines, "\n")
}

// Load is what the load_skill tool returns.
func Load(d *db.DB, name, role string) (string, []string, error) {
	s, err := Get(d, name)
	if err != nil {
		return "", nil, err
	}
	if !has(s.Roles, role) {
		return "", nil, fmt.Errorf("skill %q is not enabled for %s", name, role)
	}
	body, err := os.ReadFile(filepath.Join(s.Dir, "SKILL.md"))
	if err != nil {
		return "", nil, err
	}
	var files []string
	_ = filepath.Walk(s.Dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && len(files) < 60 {
			files = append(files, p)
		}
		return nil
	})
	var b strings.Builder
	fmt.Fprintf(&b, "# Skill %s\nDirectory: %s\n\n%s\n\nFiles in the skill directory (open them with read_file by absolute path):\n", s.Name, s.Dir, body)
	for _, f := range files {
		b.WriteString("- " + f + "\n")
	}
	return b.String(), []string{s.Dir}, nil
}
