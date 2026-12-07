package gitx

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// bundleRepos makes a source repo whose branch bead/x is one commit ahead of
// main, a host repo that has main, and a bundle of main..bead/x plus the
// given tags. It returns the host repo, the bundle path and bead/x's sha.
func bundleRepos(t *testing.T, tags ...string) (host *Repo, bundle, sha string) {
	t.Helper()
	needGit(t)
	// FetchBundle drops needGit's GIT_CONFIG_GLOBAL, so keep the user's
	// global config out through HOME.
	t.Setenv("HOME", t.TempDir())
	src := newRepo(t)
	commit(t, src, "base", map[string]string{"f": "1\n"})
	hostDir := filepath.Join(t.TempDir(), "host")
	run(t, filepath.Dir(hostDir), "clone", "--quiet", src, hostDir)
	run(t, src, "checkout", "--quiet", "-b", "bead/x")
	sha = commit(t, src, "work", map[string]string{"f": "2\n"})
	for _, tag := range tags {
		run(t, src, "tag", "-a", "-m", tag, tag, "main")
	}
	bundle = filepath.Join(t.TempDir(), "run.bundle")
	run(t, src, append([]string{"bundle", "create", "--quiet", bundle, "main..refs/heads/bead/x"}, tags...)...)
	return &Repo{Dir: hostDir}, bundle, sha
}

func TestFetchBundle(t *testing.T) {
	// A tag named like the branch must not stand in for it.
	host, bundle, sha := bundleRepos(t, "v9.9.9", "release-1.0", "bead/x")
	t.Setenv("GIT_DIR", filepath.Join(t.TempDir(), "elsewhere"))
	if err := host.FetchBundle(context.Background(), bundle, "bead/x", "refs/factory/run/1"); err != nil {
		t.Fatal(err)
	}
	if err := os.Unsetenv("GIT_DIR"); err != nil { // t.Setenv restores it after the test
		t.Fatal(err)
	}
	if got := run(t, host.Dir, "rev-parse", "refs/factory/run/1"); got != sha {
		t.Errorf("refs/factory/run/1 = %s, want %s", got, sha)
	}
	if n, err := host.Ahead(context.Background(), "main", "refs/factory/run/1"); err != nil || n != 1 {
		t.Errorf("Ahead = %d, %v; want 1", n, err)
	}
	if tags := run(t, host.Dir, "tag", "--list"); tags != "" {
		t.Errorf("tags arrived: %q", tags)
	}
	if _, err := os.Stat(filepath.Join(host.Dir, ".git", "FETCH_HEAD")); err == nil {
		t.Error("FETCH_HEAD written")
	}
}

func TestFetchBundleRefuses(t *testing.T) {
	host, bundle, _ := bundleRepos(t)
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "dir.bundle")
	run(t, tmp, "clone", "--quiet", "--bare", host.Dir, dir)
	link := filepath.Join(tmp, "link.bundle")
	if err := os.Symlink(bundle, link); err != nil {
		t.Fatal(err)
	}
	// A regular file git would follow to another repository.
	gitdir := filepath.Join(tmp, "gitdir.bundle")
	if err := os.WriteFile(gitdir, []byte("gitdir: "+dir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(tmp, "empty.bundle")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ file, branch, ref, want string }{
		"gitdir file":    {gitdir, "main", "refs/factory/a", "not a git bundle"},
		"empty file":     {empty, "bead/x", "refs/factory/a", "not a git bundle"},
		"directory":      {dir, "bead/x", "refs/factory/a", "not a regular file"},
		"symlink":        {link, "bead/x", "refs/factory/a", "not a regular file"},
		"relative":       {"run.bundle", "bead/x", "refs/factory/a", "not an absolute path"},
		"missing":        {filepath.Join(tmp, "none"), "bead/x", "refs/factory/a", "no such file"},
		"ref outside":    {bundle, "bead/x", "refs/heads/main", "not under refs/factory/"},
		"second refspec": {bundle, "bead/x:refs/heads/main", "refs/factory/a", "not a valid ref name"},
		"pattern":        {bundle, "*", "refs/factory/a", "not a valid ref name"},
		"bad ref":        {bundle, "bead/x", "refs/factory/a..b", "not a valid ref name"},
		"option in ref":  {bundle, "bead/x", "refs/factory/ --upload-pack=x", "not a valid ref name"},
	} {
		t.Run(name, func(t *testing.T) {
			err := host.FetchBundle(context.Background(), c.file, c.branch, c.ref)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
	if refs := run(t, host.Dir, "for-each-ref", "refs/factory/"); refs != "" {
		t.Errorf("refs written: %s", refs)
	}
}
