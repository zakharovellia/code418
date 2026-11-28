package core

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"code418/internal/config"
	"code418/internal/gitx"
	"code418/internal/secrets"
)

var repoName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// createErr adds a hint when the path is outside the writable volume (the usual Docker mistake).
func createErr(path string, err error) error {
	if errors.Is(err, fs.ErrPermission) {
		return fmt.Errorf("cannot create %s: %w. In Docker the path must be inside the mounted volume, e.g. /repos/<name>", path, err)
	}
	return fmt.Errorf("cannot create %s: %w", path, err)
}

// RepoInput is what the UI, the CLI and PUT /api/repos send. Token is the GitHub/GitLab PAT; empty keeps
// the stored one. Remote is the clone/push URL.
type RepoInput struct {
	Path   string `json:"path"`
	Base   string `json:"base"`
	Remote string `json:"remote"`
	Token  string `json:"token"`
}

// PutRepo adds or updates a repository. A missing path is cloned from Remote when given, otherwise
// initialized with one empty base commit. A provided PAT is stored encrypted and used for clone and push.
func (c *Core) PutRepo(name string, in RepoInput) (config.Repo, bool, error) {
	if !repoName.MatchString(name) || strings.Contains(name, "..") {
		return config.Repo{}, false, fmt.Errorf("repo name %q must match [A-Za-z0-9][A-Za-z0-9._-]*", name)
	}
	raw := strings.TrimSpace(in.Path)
	if raw == "" {
		return config.Repo{}, false, fmt.Errorf("path is required")
	}
	abs, err := filepath.Abs(filepath.Clean(config.ExpandHome(raw)))
	if err != nil {
		return config.Repo{}, false, err
	}
	in.Path = abs
	base := strings.TrimSpace(in.Base)
	if base == "" {
		base = "main"
	}
	token := in.Token
	if token == "" {
		if v, ok, err := secrets.Get(c.DB, "token", secrets.RepoScope(name)); err != nil {
			return config.Repo{}, false, err
		} else if ok {
			token = v
		}
	}

	st, err := os.Stat(in.Path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if in.Remote != "" {
			if err := gitx.Clone(in.Remote, in.Path, token); err != nil {
				return config.Repo{}, false, createErr(in.Path, err)
			}
		} else if err := gitx.Init(in.Path, base); err != nil {
			return config.Repo{}, false, createErr(in.Path, err)
		}
	case err != nil:
		return config.Repo{}, false, err
	case !st.IsDir():
		return config.Repo{}, false, fmt.Errorf("%s is not a directory", in.Path)
	default:
		if _, err := os.Stat(filepath.Join(in.Path, ".git")); err != nil {
			entries, _ := os.ReadDir(in.Path)
			if len(entries) > 0 {
				return config.Repo{}, false, fmt.Errorf("%s exists but is not a git repository", in.Path)
			}
			if err := gitx.Init(in.Path, base); err != nil {
				return config.Repo{}, false, createErr(in.Path, err)
			}
		}
	}

	if in.Remote != "" {
		if err := gitx.SetRemote(in.Path, in.Remote); err != nil {
			return config.Repo{}, false, err
		}
	}
	if _, err := gitx.Git(in.Path, "rev-parse", "--verify", base+"^{commit}"); err != nil {
		branches, _ := gitx.Git(in.Path, "for-each-ref", "--format=%(refname:short)", "refs/heads")
		return config.Repo{}, false, fmt.Errorf("base branch %q not found in %s; branches: %s", base, in.Path, strings.Join(strings.Fields(branches), ", "))
	}
	if in.Token != "" {
		if err := secrets.Put(c.DB, "token", secrets.RepoScope(name), in.Token, 0); err != nil {
			return config.Repo{}, false, err
		}
	}
	repo := config.Repo{Path: in.Path, Base: base, Remote: in.Remote}
	if err := c.UpdateConfig(func(cfg *config.Config) error {
		cfg.Repos[name] = repo
		return nil
	}); err != nil {
		return config.Repo{}, false, err
	}
	return repo, token != "", nil
}
