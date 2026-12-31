package container

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// cloneScript clones a mirror whose HEAD names the repo's default branch onto
// that default branch, another branch the mirror has, or a new branch starting
// at the base branch, checking out its files with a clean status.
func TestCloneScript(t *testing.T) {
	needTools(t, "sh", "git")

	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	mirror := filepath.Join(tmp, "mirror.git")
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	git(src, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(src, "add", "a.txt")
	git(src, "commit", "-q", "-m", "main")
	mainSHA := git(src, "rev-parse", "HEAD")

	git(src, "checkout", "-q", "-b", "feature")
	if err := os.WriteFile(filepath.Join(src, "b.txt"), []byte("feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(src, "add", "b.txt")
	git(src, "commit", "-q", "-m", "feature")
	featureSHA := git(src, "rev-parse", "HEAD")

	git(tmp, "init", "-q", "--bare", "-b", "main", mirror)
	git(mirror, "fetch", "-q", src, "+refs/heads/*:refs/heads/*")
	if head := git(mirror, "symbolic-ref", "HEAD"); head != "refs/heads/main" {
		t.Fatalf("mirror HEAD = %q, want refs/heads/main", head)
	}

	for _, tc := range []struct {
		name      string
		branch    string
		base      string
		wantSHA   string
		wantFiles map[string]string
		noFile    string
	}{
		{
			name:      "default branch",
			branch:    "main",
			base:      "main",
			wantSHA:   mainSHA,
			wantFiles: map[string]string{"a.txt": "main\n"},
			noFile:    "b.txt",
		},
		{
			name:      "existing branch",
			branch:    "feature",
			base:      "main",
			wantSHA:   featureSHA,
			wantFiles: map[string]string{"a.txt": "main\n", "b.txt": "feature\n"},
		},
		{
			name:      "new branch",
			branch:    "bead/new",
			base:      "main",
			wantSHA:   mainSHA,
			wantFiles: map[string]string{"a.txt": "main\n"},
			noFile:    "b.txt",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := t.TempDir()
			script := strings.NewReplacer(WorkDir, work, MirrorDir, mirror).Replace(cloneScript)
			var stdout, stderr bytes.Buffer
			cmd := exec.Command("sh", "-c", script, "sh", tc.branch, tc.base)
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("cloneScript: %v\nstdout: %s\nstderr: %s", err, stdout.String(), stderr.String())
			}
			made, err := ParseClone(stdout.Bytes())
			if err != nil || !made {
				t.Fatalf("ParseClone(%q) = %v, %v; want true, nil", stdout.String(), made, err)
			}
			repo := filepath.Join(work, "repo")
			if got := git(repo, "branch", "--show-current"); got != tc.branch {
				t.Errorf("branch = %q, want %q", got, tc.branch)
			}
			if got := git(repo, "rev-parse", "HEAD"); got != tc.wantSHA {
				t.Errorf("HEAD = %q, want %q", got, tc.wantSHA)
			}
			for name, want := range tc.wantFiles {
				if b, err := os.ReadFile(filepath.Join(repo, name)); err != nil || string(b) != want {
					t.Errorf("%s = %q (%v), want %q", name, b, err, want)
				}
			}
			if tc.noFile != "" {
				if _, err := os.Stat(filepath.Join(repo, tc.noFile)); !os.IsNotExist(err) {
					t.Errorf("%s unexpectedly present: %v", tc.noFile, err)
				}
			}
			if st := git(repo, "status", "--porcelain"); st != "" {
				t.Errorf("git status not clean:\n%s", st)
			}
		})
	}
}

func TestNoCommits(t *testing.T) {
	sha := strings.Repeat("ab", 20)
	for name, c := range map[string]struct {
		in   string
		want string
		ok   bool
	}{
		"no commits":   {in: "no commits " + sha + "\n", want: sha, ok: true},
		"a bundle":     {in: "# v2 git bundle\n" + sha + " refs/heads/b\n"},
		"no newline":   {in: "no commits " + sha},
		"not a commit": {in: "no commits HEAD\n"},
		"more after":   {in: "no commits " + sha + "\nx\n"},
		"empty":        {in: ""},
	} {
		t.Run(name, func(t *testing.T) {
			at, ok := NoCommits([]byte(c.in))
			if at != c.want || ok != c.ok {
				t.Errorf("NoCommits(%q) = %q, %v; want %q, %v", c.in, at, ok, c.want, c.ok)
			}
		})
	}
}

func TestParseClone(t *testing.T) {
	for name, c := range map[string]struct {
		in        string
		made, err bool
	}{
		"made":      {in: "made\n", made: true},
		"kept":      {in: "kept\n"},
		"empty":     {in: "", err: true},
		"two lines": {in: "kept\nmade\n", err: true},
	} {
		t.Run(name, func(t *testing.T) {
			made, err := ParseClone([]byte(c.in))
			if (err != nil) != c.err || made != c.made {
				t.Errorf("ParseClone(%q) = %v, %v", c.in, made, err)
			}
		})
	}
}

func TestParseMerge(t *testing.T) {
	for name, c := range map[string]struct {
		in, want string
		err      bool
	}{
		"clean":     {in: "clean\n", want: MergeClean},
		"conflicts": {in: "conflicts\n", want: MergeConflicts},
		"uptodate":  {in: "uptodate\n", want: MergeUpToDate},
		"two lines": {in: "clean\nconflicts\n", err: true},
		"empty":     {in: "", err: true},
		"other":     {in: "Merge made by the 'ort' strategy.\n", err: true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ParseMerge([]byte(c.in))
			if (err != nil) != c.err || got != c.want {
				t.Errorf("ParseMerge(%q) = %q, %v", c.in, got, err)
			}
		})
	}
}

func TestParseClean(t *testing.T) {
	for name, c := range map[string]struct {
		in   string
		want bool
		err  bool
	}{
		"clean":      {in: "true\n", want: true},
		"dirty":      {in: "false\n"},
		"no newline": {in: "true", err: true},
		"extra":      {in: "true\nfalse\n", err: true},
		"git error":  {in: "fatal: not a git repository\n", err: true},
		"empty":      {in: "", err: true},
		"json":       {in: `{"clean":true}`, err: true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ParseClean([]byte(c.in))
			if (err != nil) != c.err || got != c.want {
				t.Errorf("ParseClean(%q) = %v, %v", c.in, got, err)
			}
		})
	}
}
