package container

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// hexRe matches a full commit id, SHA-1 or SHA-256.
var hexRe = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// cloneScript clones the mirror into the run volume and checks out branch
// ($1), from the mirror's branch if it has one, else from the base branch
// ($2), and prints made. A clone that already exists is kept, and the step
// prints kept, so it can repeat; a new one is made beside it and moved in
// place, so a killed step leaves none half made.
const cloneScript = `set -eu
[ -d ` + RepoDir + ` ] && { echo kept; exit 0; }
rm -rf ` + WorkDir + `/.clone
git clone --quiet --no-checkout ` + MirrorDir + ` ` + WorkDir + `/.clone >&2
cd ` + WorkDir + `/.clone
if git rev-parse --verify --quiet "refs/remotes/origin/$1" >/dev/null; then
  git checkout --quiet --no-track -B "$1" "origin/$1" >&2
else
  git checkout --quiet --no-track -B "$1" "origin/$2" >&2
fi
cd / && mv ` + WorkDir + `/.clone ` + RepoDir + `
echo made`

// ParseClone reads the clone step's output: whether it made the clone.
func ParseClone(b []byte) (bool, error) {
	switch string(b) {
	case "made\n":
		return true, nil
	case "kept\n":
		return false, nil
	}
	return false, fmt.Errorf("clone step: unexpected output %q", b)
}

// CloneArgs clones the host's bare mirror of the repo into the run volume, on
// branch, which starts at the mirror's baseBranch when the mirror lacks it.
func CloneArgs(s Step, mirror, branch, baseBranch string) ([]string, error) {
	if err := checkRefs(branch, baseBranch); err != nil {
		return nil, err
	}
	if mirror == "" {
		return nil, errors.New("clone needs the mirror")
	}
	if err := checkAbs("mirror", mirror); err != nil {
		return nil, err
	}
	o := stepOpts{rw: true, mounts: []string{"type=bind,src=" + mirror + ",dst=" + MirrorDir + ",readonly"}}
	return s.args("clone", o, cloneScript, branch, baseBranch)
}

// PinRulesScript, run in a clone at a PR's head, puts the rules the agents
// load by themselves (every CLAUDE.md, CLAUDE.local.md, AGENTS.md,
// AGENTS.override.md, GEMINI.md, the REVIEW.md a built-in review follows, and
// .claude/ file) as they are on origin's base branch ($1) in place of the head's, and
// hides the swap from git, so a PR's own review follows the base's rules and
// sees a clean clone. A rule the base lacks is removed. A file a rule
// imports by another name is not covered. origin/HEAD names the base too,
// since Claude's built-in review reads the root REVIEW.md from there.
const PinRulesScript = `set -eu
g() { git -c core.fsmonitor=false -c core.hooksPath=/dev/null "$@"; }
base="refs/remotes/origin/$1"
g rev-parse --verify --quiet "$base^{commit}" >/dev/null
g symbolic-ref refs/remotes/origin/HEAD "$base"
rules() { g ls-tree -r --name-only "$1" | grep -E '(^|/)(CLAUDE\.md|CLAUDE\.local\.md|AGENTS\.md|AGENTS\.override\.md|GEMINI\.md|REVIEW\.md)$|(^|/)\.claude(/|$)' || true; }
{ rules HEAD; rules "$base"; } | sort -u | while IFS= read -r p; do
  rm -rf -- "$p"
  if g cat-file -e "$base:$p" 2>/dev/null; then
    mkdir -p -- "$(dirname -- "$p")"
    g show "$base:$p" > "$p"
  fi
  if g ls-files --error-unmatch -- "$p" >/dev/null 2>&1; then
    g update-index --skip-worktree -- "$p"
  else
    printf '/%s\n' "$p" >> "$(g rev-parse --git-path info/exclude)"
  fi
done
echo pinned`

// PinRulesArgs runs PinRulesScript in the run's clone, from a container with
// no network and the run volume read-write.
func PinRulesArgs(s Step, baseBranch string) ([]string, error) {
	if err := checkWord("ref", baseBranch); err != nil {
		return nil, err
	}
	return s.args("pin-rules", stepOpts{rw: true}, "cd "+RepoDir+"\n"+PinRulesScript, baseBranch)
}

// readGit defines g, git for the read-only steps: without the hooks or
// fsmonitor the run may have configured, with no transport at all, so a
// promisor remote it set cannot start a fetch, and taking no optional locks
// it could not write. Other config the run wrote (filters, say) still runs,
// inside the step's container.
const readGit = `g() { GIT_OPTIONAL_LOCKS=0 GIT_NO_LAZY_FETCH=1 GIT_ALLOW_PROTOCOL=none git -c core.fsmonitor=false -c core.hooksPath=/dev/null -c protocol.allow=never "$@"; }
cd ` + RepoDir + `
`

// cleanScript prints whether the clone has nothing uncommitted: no changes
// and no merge left to commit.
const cleanScript = `set -eu
` + readGit + `if g rev-parse -q --verify MERGE_HEAD >/dev/null; then echo false; exit 0; fi
status=$(g status --porcelain)
if [ -z "$status" ]; then echo true; else echo false; fi`

// CleanArgs prints "true" when the run's clone has nothing uncommitted, else
// "false" (see ParseClean), from a container with no network and the run
// volume read-only. It is a hint from the run, not a fact: the run's own
// config decides what git status shows.
func CleanArgs(s Step) ([]string, error) {
	return s.args("clean", stepOpts{}, cleanScript)
}

// ParseClean reads the clean step's output.
func ParseClean(b []byte) (bool, error) {
	switch string(b) {
	case "true\n":
		return true, nil
	case "false\n":
		return false, nil
	}
	return false, fmt.Errorf("clean step: unexpected output %q", b)
}

// noCommits starts what the bundle step writes when the branch has no
// commits past the base, for git makes no empty bundle: then the branch's
// head follows.
const noCommits = "no commits "

// bundleScript writes a bundle of base ($2) to branch ($1) on stdout, naming
// the branch in full so a tag of the same name never stands in for it.
const bundleScript = `set -eu
` + readGit + `if [ "$(g rev-list --count "$2..refs/heads/$1")" = 0 ]; then
  at=$(g rev-parse --verify "refs/heads/$1^{commit}")
  echo "` + noCommits + `$at"; exit 0
fi
g bundle create --quiet - "$2..refs/heads/$1"`

// BundleArgs writes a git bundle of baseCommit..branch to stdout, from a
// container with no network and the run volume read-only, or, when branch
// has no commits past baseCommit, a line naming its head (see NoCommits).
// The host writes stdout to a file it creates itself (Docker.OutputFile)
// and fetches that (gitx.Repo.FetchBundle): nothing the run wrote reaches
// the host's git but that stream, and the host reads the branch's head and
// commits from what it fetched. baseCommit is a commit id: a name would be
// resolved in the run's clone, where the run can move it.
func BundleArgs(s Step, branch, baseCommit string) ([]string, error) {
	if !hexRe.MatchString(baseCommit) {
		return nil, fmt.Errorf("base %q: not a commit id", baseCommit)
	}
	if err := checkRefs(branch, baseCommit); err != nil {
		return nil, err
	}
	return s.args("bundle", stepOpts{}, bundleScript, branch, baseCommit)
}

// NoCommits reads the start of what the bundle step wrote: when it is no
// bundle but the line saying the branch has no commits past the base, the
// branch's head as the run's clone has it, and true.
func NoCommits(b []byte) (string, bool) {
	at, ok := strings.CutPrefix(string(b), noCommits)
	at, nl := strings.CutSuffix(at, "\n")
	if !ok || !nl || !hexRe.MatchString(at) {
		return "", false
	}
	return at, true
}

// checkRefs refuses a branch or base that git would read as an option or as
// a range.
func checkRefs(branch, base string) error {
	for _, r := range []string{branch, base} {
		if err := checkWord("ref", r); err != nil {
			return err
		}
		if strings.Contains(r, "..") {
			return fmt.Errorf("ref %q: a range, not a ref", r)
		}
	}
	return nil
}

// InputDir is where a run's input files are delivered in the run volume.
const InputDir = WorkDir + "/.factory"

// inputScript writes stdin to the input file $1, in a file beside it moved
// in place, so a killed step leaves no half-written input.
const inputScript = `set -eu
mkdir -p ` + InputDir + `
cat > "` + InputDir + `/.$1.part"
mv "` + InputDir + `/.$1.part" "` + InputDir + `/$1"`

// InputArgs writes the step's stdin to InputDir/name in the run volume, from
// a container with no network: the way a host file reaches a run, since no
// host folder but the mirror is mounted in it.
func InputArgs(s Step, name string) ([]string, error) {
	if !runIDRe.MatchString(name) || name == "." || name == ".." {
		return nil, fmt.Errorf("input %q: want a file name of letters, digits, _ . -", name)
	}
	return s.args("input", stepOpts{rw: true, stdin: true}, inputScript, name)
}

// mergeScript merges the base branch's commit ($1) into the clone's branch,
// after fetching the base branch ($2) from the mirror, as the identity $3 <$4>,
// and prints "clean", "conflicts" (left in place for the run to resolve) or
// "uptodate". A merge an earlier run left unfinished counts as conflicts. The
// clone's own hooks and fsmonitor stay off: the step merges, nothing else.
const mergeScript = `set -eu
name=$3 email=$4
g() { git -c core.fsmonitor=false -c core.hooksPath=/dev/null -c protocol.allow=never -c protocol.file.allow=always -c user.name="$name" -c user.email="$email" "$@"; }
cd ` + RepoDir + `
if g rev-parse -q --verify MERGE_HEAD >/dev/null; then echo conflicts; exit 0; fi
g fetch --quiet --no-tags ` + MirrorDir + ` "+refs/heads/$2:refs/remotes/origin/$2"
g cat-file -e "$1^{commit}"
if g merge-base --is-ancestor "$1" HEAD; then echo uptodate; exit 0; fi
if g merge --quiet --no-edit "$1" >&2; then echo clean; exit 0; fi
if g rev-parse -q --verify MERGE_HEAD >/dev/null; then echo conflicts; exit 0; fi
exit 1`

// MergeArgs merges baseCommit, the head of baseBranch in the mirror, into the
// branch checked out in the run's clone, committing as name <email>, from a
// container with no network, the run volume read-write and the mirror
// read-only (see ParseMerge). It runs git in a clone the run has had, which is
// why it runs in a container and not on the host.
func MergeArgs(s Step, mirror, baseBranch, baseCommit, name, email string) ([]string, error) {
	if !hexRe.MatchString(baseCommit) {
		return nil, fmt.Errorf("base %q: not a commit id", baseCommit)
	}
	if err := checkRefs(baseBranch, baseCommit); err != nil {
		return nil, err
	}
	if err := checkAbs("mirror", mirror); err != nil {
		return nil, err
	}
	for _, v := range []string{name, email} {
		if strings.TrimSpace(v) == "" || strings.ContainsAny(v, "\n\r") {
			return nil, fmt.Errorf("identity %q: empty or has a line break", v)
		}
	}
	o := stepOpts{rw: true, mounts: []string{"type=bind,src=" + mirror + ",dst=" + MirrorDir + ",readonly"}}
	return s.args("merge", o, mergeScript, baseCommit, baseBranch, name, email)
}

// Merge results, as the merge step prints them.
const (
	MergeClean     = "clean"
	MergeConflicts = "conflicts"
	MergeUpToDate  = "uptodate"
)

// ParseMerge reads the merge step's output.
func ParseMerge(b []byte) (string, error) {
	switch s := strings.TrimSuffix(string(b), "\n"); s {
	case MergeClean, MergeConflicts, MergeUpToDate:
		return s, nil
	}
	return "", fmt.Errorf("merge step: unexpected output %q", b)
}
