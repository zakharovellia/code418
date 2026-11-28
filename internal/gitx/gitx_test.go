package gitx

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"code418/internal/config"
	"code418/internal/envx"
)

func runGitTest(t *testing.T, dir string, args ...string) {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
}

func TestCloneAndMergePushesToRemote(t *testing.T) {
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "test")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "test@example.com")
	}
	root := t.TempDir()
	bare := filepath.Join(root, "origin.git")
	runGitTest(t, root, "init", "--bare", "-b", "main", bare)

	seed := filepath.Join(root, "seed")
	runGitTest(t, root, "clone", bare, seed)
	if err := os.WriteFile(filepath.Join(seed, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, seed, "add", "-A")
	runGitTest(t, seed, "commit", "-m", "seed")
	runGitTest(t, seed, "push", "origin", "main")

	work := filepath.Join(root, "work")
	if err := Clone(bare, work, ""); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(root, "wt")
	if _, err := Git(work, "worktree", "add", "-b", "code418/t-1", wt, "main"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "b.txt"), []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, wt, "add", "-A")
	runGitTest(t, wt, "commit", "-m", "task")

	sha, _, err := Merge(config.Repo{Path: work, Base: "main", Remote: bare}, wt, "")
	if err != nil {
		t.Fatal(err)
	}
	out, err := Git(work, "ls-remote", bare, "refs/heads/main")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, sha) {
		t.Fatalf("remote main is %q, want %s", out, sha)
	}
}

func TestTokenHelperPicksUsernameByHost(t *testing.T) {
	cases := []struct{ host, want string }{
		{"github.com", "username=x-access-token"},
		{"gitlab.com", "username=oauth2"},
	}
	for _, tc := range cases {
		c := exec.Command("git", "-c", "credential.helper=", "-c", "credential.helper="+gitAskpass, "credential", "fill")
		c.Env = append(envx.Safe(), "CODE418_GIT_TOKEN=secret-pat")
		c.Stdin = strings.NewReader("protocol=https\nhost=" + tc.host + "\n\n")
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", tc.host, err, out)
		}
		if !strings.Contains(string(out), tc.want) || !strings.Contains(string(out), "password=secret-pat") {
			t.Fatalf("%s: got %s", tc.host, out)
		}
	}
}
