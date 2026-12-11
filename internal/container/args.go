package container

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Where a run's containers see things.
const (
	// Network is the bridge agent containers run on, with no traffic between
	// them; the firewall keeps it off the host and the LAN (factory doctor).
	Network   = "factory-runs"
	WorkDir   = "/work"           // the run volume
	RepoDir   = "/work/repo"      // the run's clone, in the run volume
	MirrorDir = "/mirror"         // the repo's bare mirror, read-only
	PluginDir = "/factory/plugin" // the factory plugin, in the factory's images
)

// Volume is the name of a run's volume.
func Volume(runID string) string { return "run-" + runID }

// Name is the start of the names of a run's containers; each step's carries
// the step as a suffix.
func Name(runID string) string { return "factory-" + runID }

// AgentName is a new name for a run's agent container. Each start of the
// agent gets its own, so removing a container that one start left never
// stops another's.
func AgentName(runID string) string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return Name(runID) + "-agent-" + hex.EncodeToString(b)
}

// RunLabel labels each of a run's containers, its steps' and its agent's,
// with the run's id, so what a killed dispatcher left can be found and
// removed, by run or all at once.
const RunLabel = "factory.run"

// HomeLabel labels each volume and container a dispatcher makes with its
// factory home, so a dispatcher's sweeps touch only its own: one docker may
// serve several homes.
const HomeLabel = "factory.home"

// homeArgs labels a container or volume with home, unless it is "".
func homeArgs(home string) ([]string, error) {
	if home == "" {
		return nil, nil
	}
	if err := checkAbs("factory home", home); err != nil {
		return nil, err
	}
	return []string{"--label", HomeLabel + "=" + home}, nil
}

// IsAgentName reports whether name is one AgentName makes: the check before
// removing a container by a name read back from a file.
func IsAgentName(name string) bool { return agentNameRe.MatchString(name) }

var (
	agentNameRe = regexp.MustCompile(`^factory-[a-zA-Z0-9][a-zA-Z0-9_.-]*-agent-[0-9a-f]{8}$`)
	runIDRe     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
	envRe       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	hexRe       = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
)

func checkRunID(id string) error {
	if !runIDRe.MatchString(id) {
		return fmt.Errorf("run id %q: want letters, digits, _ . -", id)
	}
	return nil
}

// checkWord refuses a value that would be read as an option, or that would
// break out of its field in a --mount list.
func checkWord(what, v string) error {
	if v == "" || strings.HasPrefix(v, "-") || strings.ContainsAny(v, ",\"'\n\r") {
		return fmt.Errorf("%s %q: empty, an option, or has a comma, quote or line break", what, v)
	}
	return nil
}

func checkAbs(what, p string) error {
	if err := checkWord(what, p); err != nil {
		return err
	}
	if !filepath.IsAbs(p) {
		return fmt.Errorf("%s %s: not an absolute path", what, p)
	}
	return nil
}

// BuildArgs builds the image tag from dockerfile in contextDir, with build args
// and, unless it is "", the stage target.
func BuildArgs(tag, dockerfile, contextDir string, buildArgs map[string]string, target string) ([]string, error) {
	if err := checkWord("tag", tag); err != nil {
		return nil, err
	}
	if err := checkAbs("dockerfile", dockerfile); err != nil {
		return nil, err
	}
	if err := checkAbs("context", contextDir); err != nil {
		return nil, err
	}
	args := []string{"build", "--quiet", "--tag", tag, "--file", dockerfile}
	if target != "" {
		if err := checkWord("target", target); err != nil {
			return nil, err
		}
		args = append(args, "--target", target)
	}
	for _, k := range slices.Sorted(maps.Keys(buildArgs)) {
		if !envRe.MatchString(k) {
			return nil, fmt.Errorf("build arg %q: not a name", k)
		}
		args = append(args, "--build-arg", k+"="+buildArgs[k])
	}
	return append(args, contextDir), nil
}

// Limits caps a container's resources.
type Limits struct {
	CPUs   float64 // cores
	Memory string  // docker's notation, e.g. 8g
	PIDs   int
}

func (l Limits) args() ([]string, error) {
	if l.CPUs <= 0 || l.PIDs <= 0 {
		return nil, fmt.Errorf("limits %+v: every limit is needed", l)
	}
	if err := checkWord("memory", l.Memory); err != nil {
		return nil, err
	}
	return []string{
		"--cpus", strconv.FormatFloat(l.CPUs, 'f', -1, 64),
		"--memory", l.Memory,
		"--pids-limit", strconv.Itoa(l.PIDs),
	}, nil
}

// Step is what each step of a run but the agent's needs. The steps run git
// in the run's clone, whose config the agent wrote, so each one is capped
// and killed at its deadline.
type Step struct {
	RunID    string
	Home     string // the factory home that labels its container, or ""
	Image    string
	Limits   Limits
	Deadline time.Duration
}

// stepOpts is what sets one step's container apart.
type stepOpts struct {
	rw     bool     // the run volume read-write
	stdin  bool     // stdin open, for the step to read
	mounts []string // more --mount values, each checked by the step's builder
	root   bool     // as root, not the image's user
}

// args runs script in sh with params as $1…, in a container named for the
// run and step, with no network and the run volume (read-only unless o.rw).
func (s Step) args(suffix string, o stepOpts, script string, params ...string) ([]string, error) {
	if err := checkRunID(s.RunID); err != nil {
		return nil, err
	}
	if err := checkWord("image", s.Image); err != nil {
		return nil, err
	}
	if s.Deadline < time.Second {
		return nil, fmt.Errorf("step deadline %s: under a second", s.Deadline)
	}
	limits, err := s.Limits.args()
	if err != nil {
		return nil, err
	}
	vol := "type=volume,src=" + Volume(s.RunID) + ",dst=" + WorkDir
	if !o.rw {
		vol += ",readonly"
	}
	home, err := homeArgs(s.Home)
	if err != nil {
		return nil, err
	}
	args := []string{"run"}
	if o.stdin {
		args = append(args, "--interactive")
	}
	args = append(append(append(args, "--rm", "--name", Name(s.RunID)+"-"+suffix, "--label", RunLabel+"="+s.RunID), home...), "--network", "none")
	args = append(args, limits...)
	if o.root {
		args = append(args, "--user", "0")
	}
	args = append(args, "--mount", vol)
	for _, m := range o.mounts {
		args = append(args, "--mount", m)
	}
	// timeout is the entrypoint, so the image's own cannot get in the way and
	// the deadline holds in the container even when the docker CLI is gone.
	secs := strconv.Itoa(int(s.Deadline / time.Second))
	args = append(args, "--entrypoint", "timeout", s.Image, "-s", "KILL", secs, "sh", "-c", script, "sh")
	return append(args, params...), nil
}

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
  git checkout --quiet --no-track -b "$1" "origin/$1" >&2
else
  git checkout --quiet --no-track -b "$1" "origin/$2" >&2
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

// Where agy's home lives: a subfolder of the run volume, mounted as the
// agent's ~/.gemini, so a later run of the session finds its conversation.
const (
	AgyHome       = "agy-home"
	AgyHomeTarget = "/home/agent/.gemini"
	authDir       = "/auth"
)

// seedScript makes agy's home in the run volume unless it exists, and copies
// the sign-in at /auth, when it is mounted, over it: every seed, so a new
// sign-in reaches a resumed run, which keeps its conversations. An empty
// sign-in is an error, not a home that never signs in. It runs as root,
// since the sign-in may belong to another user than the image's, and gives
// the home to user agent.
const seedScript = `set -eu
h=` + WorkDir + `/` + AgyHome + `
if [ -d ` + authDir + ` ] && [ -z "$(ls -A ` + authDir + `)" ]; then
  echo "the agy sign-in volume is empty: sign in to agy into it" >&2
  exit 1
fi
mkdir -p "$h"
if [ -d ` + authDir + ` ]; then cp -a ` + authDir + `/. "$h/"; fi
chown -R agent:agent "$h"`

// SeedArgs makes agy's home in the run volume, at AgyHome, and copies the
// signed-in ~/.gemini in the volume auth over it, unless auth is "". The
// agent's container mounts the home with a SubpathMount, which needs it to
// exist. A missing auth volume would be made, empty, by docker: the caller
// checks that it exists.
func SeedArgs(s Step, auth string) ([]string, error) {
	o := stepOpts{rw: true, root: true}
	if auth != "" {
		m, err := authMount(auth, true)
		if err != nil {
			return nil, err
		}
		o.mounts = []string{m}
	}
	return s.args("seed", o, seedScript)
}

// Where Codex's home lives: a subfolder of the run volume, mounted as the
// agent's CODEX_HOME, so a later run of the session finds its thread.
const (
	CodexHome       = "codex-home"
	CodexHomeTarget = "/home/agent/.codex"
)

// codexNewer defines newer, which holds when the Codex sign-in file $1 was
// refreshed later than $2. Codex rotates the refresh token in auth.json and
// stamps last_refresh, and the copy left behind stops working, so the later
// of two is the one to keep. A file the run wrote counts only when it is a
// regular file with a refresh token and a last_refresh that is not in the
// future: a date ahead of the clock would win over every real refresh after
// it.
const codexNewer = `refreshed() {
  [ -f "$1" ] && [ ! -L "$1" ] || return 0
  t=$(jq -r 'select(.tokens.refresh_token | type == "string" and length > 0) | .last_refresh | sub("\\.[0-9]+"; "") | sub("\\+00:00$"; "Z") | fromdateiso8601 | floor' "$1" 2>/dev/null) || return 0
  case "$t" in ''|*[!0-9]*) return 0 ;; esac
  echo "$t"
}
newer() {
  a=$(refreshed "$1"); b=$(refreshed "$2")
  [ -n "$a" ] && [ -n "$b" ] && [ "$a" -gt "$b" ] && [ "$a" -le $(($(date +%s) + 300)) ]
}
`

// codexSeedScript makes Codex's home ($2) in the run volume unless it
// exists, owned by $3, and copies the sign-in of $1 into it: every seed, so
// a new sign-in reaches a resumed run, which keeps its threads. It keeps the
// home's own sign-in when that is the newer one, which a run whose
// write-back never happened leaves: the volume's copy is then superseded.
const codexSeedScript = `set -eu
auth=$1 home=$2
` + codexNewer + `if [ ! -f "$auth/auth.json" ]; then
  echo "the codex sign-in volume has no auth.json: sign in with factory login codex" >&2
  exit 1
fi
mkdir -p "$home"
if ! newer "$home/auth.json" "$auth/auth.json"; then
  rm -rf "$home/auth.json" "$home/.auth.json.part"
  cp "$auth/auth.json" "$home/.auth.json.part"
  mv "$home/.auth.json.part" "$home/auth.json"
fi
chmod 600 "$home/auth.json"
chown -R "$3" "$home"`

// codexSaveScript copies the run's sign-in, in Codex's home ($1), over the
// sign-in volume's ($2) when the run refreshed it, and prints saved or
// kept. The copy is checked, not the run's file, given the old file's owner
// and mode, and moved in place, so a killed step leaves the old sign-in
// whole.
const codexSaveScript = `set -eu
home=$1 auth=$2
` + codexNewer + `if [ ! -f "$home/auth.json" ] || [ -L "$home/auth.json" ] || [ ! -f "$auth/auth.json" ]; then echo kept; exit 0; fi
tmp=$(mktemp "$auth/.auth.json.XXXXXX")
trap 'rm -f "$tmp"' EXIT
cp "$home/auth.json" "$tmp"
if ! newer "$tmp" "$auth/auth.json"; then echo kept; exit 0; fi
chown "$(stat -c %u:%g "$auth/auth.json")" "$tmp"
chmod "$(stat -c %a "$auth/auth.json")" "$tmp"
mv "$tmp" "$auth/auth.json"
echo saved`

// authMount mounts the sign-in volume auth at authDir.
func authMount(auth string, readonly bool) (string, error) {
	if err := checkWord("auth volume", auth); err != nil {
		return "", err
	}
	m := "type=volume,src=" + auth + ",dst=" + authDir
	if readonly {
		m += ",readonly"
	}
	return m, nil
}

// CodexSeedArgs makes Codex's home in the run volume, at CodexHome, with the
// auth.json of the signed-in volume auth (see codexSeedScript), and fails
// when the volume has none. The agent's container mounts the home with a
// SubpathMount, which needs it to exist. A missing auth volume would be
// made, empty, by docker: the caller checks that it exists.
func CodexSeedArgs(s Step, auth string) ([]string, error) {
	m, err := authMount(auth, true)
	if err != nil {
		return nil, err
	}
	return s.args("seed", stepOpts{rw: true, root: true, mounts: []string{m}}, codexSeedScript, authDir, WorkDir+"/"+CodexHome, "agent:agent")
}

// CodexSaveArgs copies the auth.json a run's Codex refreshed back to the
// sign-in volume auth, from a container with no network and the run volume
// read-only (see ParseCodexSave). Without it the volume's refresh token,
// which Codex rotates, would be a superseded one days later.
func CodexSaveArgs(s Step, auth string) ([]string, error) {
	m, err := authMount(auth, false)
	if err != nil {
		return nil, err
	}
	return s.args("save", stepOpts{root: true, mounts: []string{m}}, codexSaveScript, WorkDir+"/"+CodexHome, authDir)
}

// ParseCodexSave reads the save step's output: whether it replaced the
// volume's sign-in.
func ParseCodexSave(b []byte) (bool, error) {
	switch string(b) {
	case "saved\n":
		return true, nil
	case "kept\n":
		return false, nil
	}
	return false, fmt.Errorf("codex save step: unexpected output %q", b)
}

// SubpathMount mounts a subfolder of a named volume into the agent
// container, such as agy's ~/.gemini from a volume of agent CLI state.
type SubpathMount struct {
	Volume  string
	Subpath string // "" mounts the whole volume
	Target  string
	// ReadOnly mounts it so: a sign-in the run reads and must not change.
	ReadOnly bool
}

func (m SubpathMount) arg() (string, error) {
	if err := checkWord("mount volume", m.Volume); err != nil {
		return "", err
	}
	if err := checkAbs("mount target", m.Target); err != nil {
		return "", err
	}
	s := "type=volume,src=" + m.Volume + ",dst=" + m.Target
	if m.Subpath != "" {
		if err := checkWord("mount subpath", m.Subpath); err != nil {
			return "", err
		}
		s += ",volume-subpath=" + m.Subpath
	}
	if m.ReadOnly {
		s += ",readonly"
	}
	return s, nil
}

// Where a run finds Claude's sign-in: a long-lived token (claude
// setup-token) alone in the file token of the sign-in volume, mounted
// read-only. It never refreshes, so every run reads the one copy.
const (
	ClaudeAuthTarget = "/factory/claude-auth"
	ClaudeTokenFile  = ClaudeAuthTarget + "/token"
)

// WithClaudeToken is cmd run with CLAUDE_CODE_OAUTH_TOKEN read from
// ClaudeTokenFile, where Claude Code looks for it.
func WithClaudeToken(cmd ...string) []string {
	return append([]string{"sh", "-c",
		`CLAUDE_CODE_OAUTH_TOKEN="$(cat ` + ClaudeTokenFile + `)" && export CLAUDE_CODE_OAUTH_TOKEN && exec "$@"`, "sh"}, cmd...)
}

// ClaudeTokenStoreArgs keeps the token on stdin as ClaudeTokenFile in the
// volume auth, readable by the agent user alone. It runs as root, since a
// new volume's folder is root's.
func ClaudeTokenStoreArgs(image, auth string) ([]string, error) {
	if err := checkWord("image", image); err != nil {
		return nil, err
	}
	if err := checkWord("auth volume", auth); err != nil {
		return nil, err
	}
	return []string{"run", "--rm", "--interactive", "--network", "none", "--user", "0",
		"--mount", "type=volume,src=" + auth + ",dst=" + ClaudeAuthTarget, "--entrypoint", "sh", image, "-c",
		`umask 077 && cat > ` + ClaudeTokenFile + `.new && chown agent ` + ClaudeTokenFile + `.new && mv ` + ClaudeTokenFile + `.new ` + ClaudeTokenFile}, nil
}

// Agent is the agent step of a run.
type Agent struct {
	RunID  string
	Home   string // the factory home that labels its container, or ""
	Name   string // the container's, from AgentName(RunID)
	Image  string
	Mirror string   // host folder of the repo's bare mirror
	Env    []string // names of variables passed from the docker CLI's environment
	Mounts []SubpathMount
	Limits Limits
	Cmd    []string
}

// AgentArgs runs the agent CLI on the factory's network with the run volume,
// the mirror read-only, a's volume subfolders, and only the environment a
// names. No host folder but the mirror is mounted, and it gets docker's default
// capabilities less NET_RAW, which with sudo would let it forge packets on
// the bridge: never privileges, added capabilities or the docker socket.
func AgentArgs(a Agent) ([]string, error) {
	if err := checkRunID(a.RunID); err != nil {
		return nil, err
	}
	if err := checkWord("image", a.Image); err != nil {
		return nil, err
	}
	if err := checkAbs("mirror", a.Mirror); err != nil {
		return nil, err
	}
	limits, err := a.Limits.args()
	if err != nil {
		return nil, err
	}
	if len(a.Cmd) == 0 {
		return nil, errors.New("agent: no command")
	}
	if !IsAgentName(a.Name) || !strings.HasPrefix(a.Name, Name(a.RunID)+"-agent-") {
		return nil, fmt.Errorf("agent container %q: not a name AgentName(%q) makes", a.Name, a.RunID)
	}
	home, err := homeArgs(a.Home)
	if err != nil {
		return nil, err
	}
	args := append([]string{"run", "--rm", "--init", "--name", a.Name, "--label", RunLabel + "=" + a.RunID}, home...)
	args = append(append(args, "--network", Network, "--cap-drop", "NET_RAW"), limits...)
	args = append(args,
		"--mount", "type=volume,src="+Volume(a.RunID)+",dst="+WorkDir,
		"--mount", "type=bind,src="+a.Mirror+",dst="+MirrorDir+",readonly")
	for _, name := range a.Env {
		if !envRe.MatchString(name) {
			return nil, fmt.Errorf("env %q: a name only, the value comes from the environment", name)
		}
		args = append(args, "--env", name)
	}
	for _, m := range a.Mounts {
		s, err := m.arg()
		if err != nil {
			return nil, err
		}
		args = append(args, "--mount", s)
	}
	args = append(args, "--workdir", RepoDir, a.Image)
	return append(args, a.Cmd...), nil
}

// ReviewReport is where a review run's built-in code review leaves its
// report, beside the run's other inputs.
const ReviewReport = InputDir + "/review-report"

// AfterReview is cmd, run once review, a provider's built-in code review,
// has left its report in ReviewReport; review's own output goes to the run's
// log as it comes, ahead of cmd's. With last set, review prints JSON lines and its report
// is the last line holding last; without, review writes ReviewReport
// itself. A report already there, from an earlier start of the run, is
// kept. A review that fails, or leaves no report, ends the run.
func AfterReview(review []string, last string, cmd ...string) []string {
	return afterReview(ReviewReport, review, last, cmd...)
}

func afterReview(report string, review []string, last string, cmd ...string) []string {
	quoted := make([]string, len(review))
	for i, a := range review {
		quoted[i] = shQuote(a)
	}
	extract := ""
	if last != "" {
		extract = `grep -F ` + shQuote(last) + ` "$out" | tail -n 1 > "$f"` + "\n"
	}
	script := `f=` + shQuote(report) + `
if [ ! -s "$f" ]; then
  mkdir -p "${f%/*}" || exit
  out="$f.log"
  { ` + strings.Join(quoted, " ") + `; echo "$?" > "$f.rc"; } | tee "$out"
  rc=$(cat "$f.rc" 2>/dev/null || echo 1)
  rm -f "$f.rc"
  if [ "$rc" -ne 0 ]; then rm -f "$f" "$out"; exit "$rc"; fi
  ` + extract + `  rm -f "$out"
  if [ ! -s "$f" ]; then echo "factory: the built-in review left no report" >&2; exit 1; fi
fi
exec "$@"`
	return append([]string{"sh", "-c", script, "sh"}, cmd...)
}

// NoReviewToResume is what a resumed review run prints, and ends on, when
// the built-in review left no report: the session it would resume is the
// review's own, not the skill's, so there is nothing to resume.
const NoReviewToResume = "factory: no report from the built-in review, so no skill session to resume"

// ResumeAfterReview is cmd, the resume of a review run, run only when the
// run's built-in review left its report.
func ResumeAfterReview(cmd ...string) []string { return resumeAfterReview(ReviewReport, cmd...) }

func resumeAfterReview(report string, cmd ...string) []string {
	script := `[ -s ` + shQuote(report) + ` ] || { echo ` + shQuote(NoReviewToResume) + ` >&2; exit 1; }
exec "$@"`
	return append([]string{"sh", "-c", script, "sh"}, cmd...)
}

// shQuote is s as one shell word.
func shQuote(s string) string {
	return `'` + strings.ReplaceAll(s, `'`, `'"'"'`) + `'`
}
