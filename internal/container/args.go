package container

import (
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
	// Network is the bridge agent containers run on: internet only, with no
	// way to each other, the host or the local network.
	Network   = "factory-runs"
	WorkDir   = "/work"      // the run volume
	RepoDir   = "/work/repo" // the run's clone, in the run volume
	MirrorDir = "/mirror"    // the repo's bare mirror, read-only
	BriefDir  = "/brief"     // the run's brief, read-only
)

// Volume is the name of a run's volume.
func Volume(runID string) string { return "run-" + runID }

// Name is the name of a run's agent container; its other steps' containers
// carry a suffix, so a step whose docker CLI was killed can still be removed.
func Name(runID string) string { return "factory-" + runID }

var (
	runIDRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
	envRe   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	hexRe   = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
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
	Image    string
	Limits   Limits
	Deadline time.Duration
}

// args runs script in sh with params as $1…, in a container named for the
// run and step, with no network, the run volume (read-only unless rw), and
// the mirror when not "".
func (s Step) args(suffix, mirror string, rw bool, script string, params ...string) ([]string, error) {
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
	if !rw {
		vol += ",readonly"
	}
	args := append([]string{"run", "--rm", "--name", Name(s.RunID) + "-" + suffix, "--network", "none"}, limits...)
	args = append(args, "--mount", vol)
	if mirror != "" {
		if err := checkAbs("mirror", mirror); err != nil {
			return nil, err
		}
		args = append(args, "--mount", "type=bind,src="+mirror+",dst="+MirrorDir+",readonly")
	}
	// timeout is the entrypoint, so the image's own cannot get in the way and
	// the deadline holds in the container even when the docker CLI is gone.
	secs := strconv.Itoa(int(s.Deadline / time.Second))
	args = append(args, "--entrypoint", "timeout", s.Image, "-s", "KILL", secs, "sh", "-c", script, "sh")
	return append(args, params...), nil
}

// cloneScript clones the mirror into the run volume and checks out branch
// ($1), from the mirror's branch if it has one, else from the base branch
// ($2). A clone that already exists is kept, so the step can repeat; a new
// one is made beside it and moved in place, so a killed step leaves none half
// made.
const cloneScript = `set -eu
[ -d ` + RepoDir + ` ] && exit 0
rm -rf ` + WorkDir + `/.clone
git clone --quiet --no-checkout ` + MirrorDir + ` ` + WorkDir + `/.clone
cd ` + WorkDir + `/.clone
if git rev-parse --verify --quiet "refs/remotes/origin/$1" >/dev/null; then
  git checkout --quiet --no-track -b "$1" "origin/$1"
else
  git checkout --quiet --no-track -b "$1" "origin/$2"
fi
cd / && mv ` + WorkDir + `/.clone ` + RepoDir

// CloneArgs clones the host's bare mirror of the repo into the run volume, on
// branch, which starts at the mirror's baseBranch when the mirror lacks it.
func CloneArgs(s Step, mirror, branch, baseBranch string) ([]string, error) {
	if err := checkRefs(branch, baseBranch); err != nil {
		return nil, err
	}
	if mirror == "" {
		return nil, errors.New("clone needs the mirror")
	}
	return s.args("clone", mirror, true, cloneScript, branch, baseBranch)
}

// readGit defines g, git for the read-only steps: without the hooks or
// fsmonitor the run may have configured, with no transport at all, so a
// promisor remote it set cannot start a fetch, and taking no optional locks
// it could not write. Other config the run wrote (filters, say) still runs,
// inside the step's container.
const readGit = `g() { GIT_OPTIONAL_LOCKS=0 GIT_NO_LAZY_FETCH=1 GIT_ALLOW_PROTOCOL=none git -c core.fsmonitor=false -c core.hooksPath=/dev/null -c protocol.allow=never "$@"; }
cd ` + RepoDir + `
`

// cleanScript prints whether the clone has nothing uncommitted.
const cleanScript = `set -eu
` + readGit + `status=$(g status --porcelain)
if [ -z "$status" ]; then echo true; else echo false; fi`

// CleanArgs prints "true" when the run's clone has nothing uncommitted, else
// "false" (see ParseClean), from a container with no network and the run
// volume read-only. It is a hint from the run, not a fact: the run's own
// config decides what git status shows.
func CleanArgs(s Step) ([]string, error) {
	return s.args("clean", "", false, cleanScript)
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

// BundleNoCommits is the bundle step's exit code when the branch has no
// commits past the base: git makes no empty bundle.
const BundleNoCommits = 3

// bundleScript writes a bundle of base ($2) to branch ($1) on stdout, naming
// the branch in full so a tag of the same name never stands in for it.
const bundleScript = `set -eu
` + readGit + `[ "$(g rev-list --count "$2..refs/heads/$1")" = 0 ] && exit 3
g bundle create --quiet - "$2..refs/heads/$1"`

// BundleArgs writes a git bundle of baseCommit..branch to stdout, from a
// container with no network and the run volume read-only, or exits
// BundleNoCommits. The host writes stdout to a file it creates itself
// (Docker.OutputFile) and fetches that (gitx.Repo.FetchBundle): nothing the
// run wrote reaches the host's git but that stream, and the host reads the
// branch's head and commits from what it fetched. baseCommit is a commit id:
// a name would be resolved in the run's clone, where the run can move it.
func BundleArgs(s Step, branch, baseCommit string) ([]string, error) {
	if !hexRe.MatchString(baseCommit) {
		return nil, fmt.Errorf("base %q: not a commit id", baseCommit)
	}
	if err := checkRefs(branch, baseCommit); err != nil {
		return nil, err
	}
	return s.args("bundle", "", false, bundleScript, branch, baseCommit)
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

// Mount is one more mount for the agent container: a named volume, or a
// subfolder of one (Subpath), or a host folder (Bind).
type Mount struct {
	Source   string // volume name, or host path when Bind
	Target   string
	Subpath  string // volume only
	Bind     bool
	ReadOnly bool
}

func (m Mount) arg() (string, error) {
	if err := checkAbs("mount target", m.Target); err != nil {
		return "", err
	}
	typ := "volume"
	if m.Bind {
		typ = "bind"
		if err := checkAbs("mount source", m.Source); err != nil {
			return "", err
		}
		// A docker socket in the container is the host.
		if strings.HasSuffix(m.Source, ".sock") {
			return "", fmt.Errorf("mount source %s: a socket", m.Source)
		}
		if m.Subpath != "" {
			return "", errors.New("mount: a subpath is for volumes")
		}
	} else if err := checkWord("mount source", m.Source); err != nil {
		return "", err
	}
	s := "type=" + typ + ",src=" + m.Source + ",dst=" + m.Target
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

// Agent is the agent step of a run.
type Agent struct {
	RunID   string
	Image   string
	Mirror  string   // host folder of the repo's bare mirror
	Brief   string   // host folder of the run's brief, or ""
	Env     []string // names of variables passed from the docker CLI's environment
	EnvFile string   // or ""
	Mounts  []Mount
	Limits  Limits
	Cmd     []string
}

// AgentArgs runs the agent CLI on the factory's network with the run volume,
// the mirror and the brief, and only the environment a names. It never gets
// the docker socket, privileges or capabilities.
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
	args := append([]string{"run", "--rm", "--init", "--name", Name(a.RunID), "--network", Network}, limits...)
	args = append(args,
		"--mount", "type=volume,src="+Volume(a.RunID)+",dst="+WorkDir,
		"--mount", "type=bind,src="+a.Mirror+",dst="+MirrorDir+",readonly")
	if a.Brief != "" {
		if err := checkAbs("brief", a.Brief); err != nil {
			return nil, err
		}
		args = append(args, "--mount", "type=bind,src="+a.Brief+",dst="+BriefDir+",readonly")
	}
	for _, name := range a.Env {
		if !envRe.MatchString(name) {
			return nil, fmt.Errorf("env %q: a name only, the value comes from the environment", name)
		}
		args = append(args, "--env", name)
	}
	if a.EnvFile != "" {
		if err := checkAbs("env file", a.EnvFile); err != nil {
			return nil, err
		}
		args = append(args, "--env-file", a.EnvFile)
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
