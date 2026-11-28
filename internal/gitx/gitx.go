// Package gitx: one branch and worktree per task, rebase + fast-forward merge, never a merge commit.
package gitx

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"code418/internal/config"
	"code418/internal/envx"
)

// gitAskpass feeds username and PAT to git without putting the token in the URL, the command line or .git/config.
// GitHub expects x-access-token, GitLab oauth2; the helper picks the name from the host git prompts for.
const gitAskpass = `!f() { h=""; while IFS= read -r l; do case "$l" in host=*) h="${l#host=}";; esac; done; case "$h" in github.com) u=x-access-token;; *) u=oauth2;; esac; printf 'username=%s\npassword=%s\n' "$u" "$CODE418_GIT_TOKEN"; }; f`

func displayArgs(args []string) string {
	var out []string
	for i := 0; i < len(args); i++ {
		if args[i] == "-c" && i+1 < len(args) {
			i++ // the credential helper text is long and carries no useful error context
			continue
		}
		out = append(out, args[i])
	}
	return strings.Join(out, " ")
}

// noPromptEnv keeps git from opening an interactive credential prompt, which would hang a server process.
func noPromptEnv(env []string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if strings.HasPrefix(kv, "GIT_TERMINAL_PROMPT=") {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "GIT_TERMINAL_PROMPT=0")
}

func runGit(dir string, env []string, args ...string) (string, error) {
	c := exec.Command("git", args...)
	c.Dir = dir
	c.Env = noPromptEnv(env)
	out, err := c.CombinedOutput()
	s := strings.TrimSpace(string(out))
	if err != nil {
		return s, fmt.Errorf("git %s: %s", displayArgs(args), s)
	}
	return s, nil
}

// Git runs git in dir with the core's secrets stripped from the environment.
func Git(dir string, args ...string) (string, error) {
	return runGit(dir, envx.Safe(), args...)
}

// gitToken runs git with a credential helper that answers with the repository PAT.
func gitToken(dir, token string, args ...string) (string, error) {
	if token == "" {
		return runGit(dir, envx.Safe(), args...)
	}
	env := append(envx.Safe(), "CODE418_GIT_TOKEN="+token)
	args = append([]string{"-c", "credential.helper=", "-c", "credential.helper=" + gitAskpass}, args...)
	return runGit(dir, env, args...)
}

// Clone fetches remote into path. The token authenticates private GitHub/GitLab repositories.
func Clone(remote, path, token string) error {
	if remote == "" {
		return fmt.Errorf("remote URL is required to clone")
	}
	if strings.HasPrefix(remote, "-") {
		return fmt.Errorf("remote URL %q must not start with \"-\"", remote)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	_, err := gitToken(filepath.Dir(path), token, "clone", "--", remote, filepath.Base(path))
	return err
}

// Init creates a repository with one empty commit, so the base branch exists for worktrees.
func Init(path, base string) error {
	if err := os.MkdirAll(path, 0o755); err != nil {
		return err
	}
	if _, err := runGit(path, envx.Safe(), "init", "-b", base); err != nil {
		return err
	}
	if _, err := runGit(path, withIdentity(envx.Safe()), "commit", "--allow-empty", "-m", "init"); err != nil {
		return err
	}
	return nil
}

// withIdentity fills in a committer for hosts where git has no user.name configured.
func withIdentity(env []string) []string {
	has := func(k string) bool {
		for _, kv := range env {
			if strings.HasPrefix(kv, k+"=") {
				return true
			}
		}
		return false
	}
	for _, kv := range [][2]string{
		{"GIT_AUTHOR_NAME", "code418"}, {"GIT_AUTHOR_EMAIL", "code418@localhost"},
		{"GIT_COMMITTER_NAME", "code418"}, {"GIT_COMMITTER_EMAIL", "code418@localhost"},
	} {
		if !has(kv[0]) {
			env = append(env, kv[0]+"="+kv[1])
		}
	}
	return env
}

// SetRemote points origin at url, adding or updating it.
func SetRemote(path, url string) error {
	if _, err := Git(path, "remote", "get-url", "origin"); err == nil {
		_, err := Git(path, "remote", "set-url", "origin", url)
		return err
	}
	_, err := Git(path, "remote", "add", "origin", url)
	return err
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
// local and origin diverged while the task is reported merged. The PAT, when set, authenticates the push.
func Merge(r config.Repo, dir, token string) (sha, msg string, err error) {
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
	remote := r.Remote
	if remote == "" {
		if origin, err := Git(r.Path, "remote", "get-url", "origin"); err == nil {
			remote = origin
		}
	}
	if remote != "" {
		if out, err := gitToken(r.Path, token, "push", remote, sha+":refs/heads/"+base); err != nil {
			return "", "", fmt.Errorf("push to %s failed: %s", remote, out)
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
