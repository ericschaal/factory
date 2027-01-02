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
	Guest    bool // run the same validated script in a booted Mac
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
	if s.Guest {
		return append([]string{"sh", "-c", script, "sh"}, params...), nil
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
	// Attach is "" for a headless run. A live session's is "tty", on a
	// terminal, or "stdin": docker's detach keys are then SessionDetachKeys.
	Attach string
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
	args := []string{"run", "--rm", "--init"}
	switch a.Attach {
	case "":
	case "tty":
		args = append(args, "--interactive", "--tty", "--detach-keys", SessionDetachKeys)
	case "stdin":
		args = append(args, "--interactive")
	default:
		return nil, fmt.Errorf("agent attach %q: want tty or stdin", a.Attach)
	}
	args = append(append(args, "--name", a.Name, "--label", RunLabel+"="+a.RunID), home...)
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
