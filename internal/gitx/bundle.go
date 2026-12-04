package gitx

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ericschaal/factory/internal/sh"
)

// FetchBundle fetches branch from the bundle in file into ref of this
// repository. The bundle comes out of a run's container, so it is treated as
// hostile: file must be a regular file (not a symlink, nor a directory posing
// as a repository whose config git would honour), and git runs with a
// scrubbed environment, no hooks or fsmonitor, every transport but file
// refused, its objects checked, and no tags.
//
// ref must be under refs/factory/ and is force-updated: it only stages the
// run's result on the host, so a retried run that rewrote its commits
// replaces it, and the later push of the branch is never forced.
func (r *Repo) FetchBundle(ctx context.Context, file, branch, ref string) error {
	if !filepath.IsAbs(file) {
		return fmt.Errorf("bundle %s: not an absolute path", file)
	}
	fi, err := os.Lstat(file)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("bundle %s: not a regular file", file)
	}
	if err := checkBundleHeader(file); err != nil {
		return err
	}
	if !strings.HasPrefix(ref, "refs/factory/") {
		return fmt.Errorf("ref %s: not under refs/factory/", ref)
	}
	// A full ref name, so a tag of the same name in the bundle never stands in
	// for the branch.
	src := "refs/heads/" + branch
	for _, name := range []string{src, ref} {
		if err := checkRefFormat(ctx, name); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, sh.Timeout)
	defer cancel()
	args := []string{
		"-c", "core.hooksPath=" + os.DevNull,
		"-c", "core.fsmonitor=false",
		"-c", "transfer.fsckObjects=true",
		"-c", "protocol.allow=never",
		"-c", "protocol.file.allow=always",
		"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules",
		file, "+" + src + ":" + ref,
	}
	cmd := sh.Command(ctx, "git", args...)
	cmd.Dir = r.Dir
	cmd.Env = scrubbedEnv()
	var errb strings.Builder
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		return &sh.Error{Cmd: "git " + strings.Join(args, " "), Code: cmd.ProcessState.ExitCode(), Stderr: errb.String(), Err: err}
	}
	return nil
}

// Ahead counts the commits ref has that base lacks: what a run made, read
// from what was fetched rather than from the run.
func (r *Repo) Ahead(ctx context.Context, base, ref string) (int, error) {
	out, err := r.git(ctx, "rev-list", "--count", base+".."+ref)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(out)
}

// checkBundleHeader refuses a file that does not start as a git bundle does:
// git takes any path it can open as a repository, a "gitdir: …" file
// pointing at another one included.
func checkBundleHeader(file string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	head := make([]byte, len("# v2 git bundle\n"))
	if _, err := io.ReadFull(f, head); err != nil || (string(head) != "# v2 git bundle\n" && string(head) != "# v3 git bundle\n") {
		return fmt.Errorf("bundle %s: not a git bundle", file)
	}
	return nil
}

// checkRefFormat refuses a name git would not take as a full ref name, so a
// branch cannot smuggle an option, a pattern or a second refspec into a
// fetch.
func checkRefFormat(ctx context.Context, name string) error {
	if _, err := sh.Run(ctx, "", nil, "git", "check-ref-format", name); err != nil {
		return fmt.Errorf("ref %q: not a valid ref name", name)
	}
	return nil
}

// scrubbedEnv is the environment for git reading what a run made: PATH and
// HOME, and no system config. Any GIT_* variable of the dispatcher's
// (GIT_DIR, GIT_CONFIG_PARAMETERS, GIT_SSH_COMMAND) would otherwise steer it.
func scrubbedEnv() []string {
	env := []string{"GIT_CONFIG_NOSYSTEM=1"}
	for _, k := range []string{"PATH", "HOME"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}
