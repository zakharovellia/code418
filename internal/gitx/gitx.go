// Package gitx: one branch and worktree per task, rebase + fast-forward merge, never a merge commit.
package gitx

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"code418/internal/config"
)

func Git(dir string, args ...string) (string, error) {
	c := exec.Command("git", args...)
	c.Dir = dir
	out, err := c.CombinedOutput()
	s := strings.TrimSpace(string(out))
	if err != nil {
		return s, fmt.Errorf("git %s: %s", strings.Join(args, " "), s)
	}
	return s, nil
}

// EnsureWorktree reuses the task's worktree on retries, so the next worker starts from the last commit.
func EnsureWorktree(r config.Repo, taskKey string) (branch, dir string, err error) {
	k := strings.ToLower(taskKey)
	branch = "code418/" + k
	dir = filepath.Join(config.DataDir(), "worktrees", k)
	if _, err := os.Stat(dir); err == nil {
		return branch, dir, nil
	}
	if _, err := Git(r.Path, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		_, err = Git(r.Path, "worktree", "add", dir, branch)
		return branch, dir, err
	}
	_, err = Git(r.Path, "worktree", "add", "-b", branch, dir, r.BaseBranch())
	return branch, dir, err
}

func RemoveWorktree(r config.Repo, dir, branch string) {
	_, _ = Git(r.Path, "worktree", "remove", "--force", dir)
	_, _ = Git(r.Path, "worktree", "prune")
	if branch != "" {
		_, _ = Git(r.Path, "branch", "-D", branch)
	}
}

// CommitsAhead counts commits on the task branch that base does not have. A git failure is reported, not
// folded into zero: a broken worktree must not read as "no commits".
func CommitsAhead(r config.Repo, dir string) (int, error) {
	out, err := Git(dir, "rev-list", "--count", r.BaseBranch()+"..HEAD")
	if err != nil {
		return 0, err
	}
	var n int
	if _, err := fmt.Sscan(out, &n); err != nil {
		return 0, fmt.Errorf("unexpected rev-list output %q", out)
	}
	return n, nil
}

func Diff(r config.Repo, dir string) (string, error) {
	return Git(dir, "diff", r.BaseBranch()+"...HEAD")
}

func checkedOutAt(repoPath, branch string) string {
	out, err := Git(repoPath, "worktree", "list", "--porcelain")
	if err != nil {
		return ""
	}
	path := ""
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "worktree ") {
			path = l[9:]
		}
		if l == "branch refs/heads/"+branch {
			return path
		}
	}
	return ""
}

// Merge rebases the task branch onto base and fast-forwards base. A dirty checkout of base is never touched.
// The push happens before the local ref moves: a rejected push fails the merge instead of leaving
// local and origin diverged while the task is reported merged.
func Merge(r config.Repo, dir string) (sha, msg string, err error) {
	base := r.BaseBranch()
	at := checkedOutAt(r.Path, base)
	if at != "" {
		if st, _ := Git(at, "status", "--porcelain", "--untracked-files=no"); st != "" {
			return "", "", fmt.Errorf("%s is checked out with local changes at %s", base, at)
		}
	}
	if out, err := Git(dir, "rebase", base); err != nil {
		_, _ = Git(dir, "rebase", "--abort")
		return "", "", fmt.Errorf("rebase on %s failed: %s", base, out)
	}
	sha, err = Git(dir, "rev-parse", "HEAD")
	if err != nil {
		return "", "", err
	}
	if _, err := Git(r.Path, "remote", "get-url", "origin"); err == nil {
		if out, err := Git(r.Path, "push", "origin", sha+":refs/heads/"+base); err != nil {
			return "", "", fmt.Errorf("push to origin/%s failed: %s", base, out)
		}
	}
	if at != "" {
		if out, err := Git(at, "merge", "--ff-only", sha); err != nil {
			return "", "", fmt.Errorf("fast-forward failed: %s", out)
		}
	} else {
		old, err := Git(r.Path, "rev-parse", base)
		if err != nil {
			return "", "", err
		}
		if _, err := Git(r.Path, "update-ref", "refs/heads/"+base, sha, old); err != nil {
			return "", "", err
		}
	}
	msg = fmt.Sprintf("merged into %s at %s", base, sha[:7])
	return sha, msg, nil
}
