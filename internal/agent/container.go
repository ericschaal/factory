package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/container"
)

// Container runs a run's agent in a throwaway Docker container
// (docs/containers.md) instead of on the host. The container is the
// boundary, so the agent runs with every permission and no tool lists, and
// no host path in the Spec reaches it: it works in the clone at
// container.RepoDir of the run's volume, which must exist.
type Container struct {
	Image   string
	RunID   string // names the run's volume and containers
	Mirror  string // host folder of the repo's bare mirror
	Limits  container.Limits
	EnvFile string // host file of the model's credentials, KEY=value lines; or ""
	// AgyAuth is a docker volume holding a signed-in ~/.gemini, copied into
	// an agy run's volume the first time; or "".
	AgyAuth string
	// Inputs are host files delivered to container.InputDir, by their base
	// name, before the agent starts: a prompt names them there.
	Inputs []string
}

// contained reports whether s runs in a container. A confined run stays on
// the host: its allowed commands read bd and GitHub with the lead's
// credentials.
func contained(s Spec) bool { return s.Container != nil && !s.Confined }

// stepDeadline bounds each short step that runs before the agent.
const stepDeadline = 2 * time.Minute

func (c *Container) step() container.Step {
	return container.Step{RunID: c.RunID, Image: c.Image, Limits: c.Limits, Deadline: stepDeadline}
}

// deliver writes c.Inputs into the run volume.
func (c *Container) deliver(ctx context.Context) error {
	for _, f := range c.Inputs {
		args, err := container.InputArgs(c.step(), filepath.Base(f))
		if err != nil {
			return err
		}
		in, err := os.Open(f)
		if err != nil {
			return err
		}
		err = container.Docker{}.RunInput(ctx, in, args...)
		in.Close()
		if err != nil {
			return fmt.Errorf("delivering %s to the run: %w", f, err)
		}
	}
	return nil
}

// dockerArgs is the docker command line that runs cmd as s's agent, with
// vars (KEY=value) and s.Env set in its container and mounts added. The
// values travel in the docker CLI's environment (containerEnv): the command
// line names them only.
func dockerArgs(s Spec, cmd, vars []string, mounts []container.SubpathMount) ([]string, error) {
	c := s.Container
	var names []string
	for _, kv := range slices.Concat(vars, s.Env) {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			return nil, fmt.Errorf("env %q: want KEY=value", kv)
		}
		if !slices.Contains(names, k) {
			names = append(names, k)
		}
	}
	return container.AgentArgs(container.Agent{RunID: c.RunID, Image: c.Image, Mirror: c.Mirror,
		Env: names, EnvFile: c.EnvFile, Mounts: mounts, Limits: c.Limits, Cmd: cmd})
}

// containerEnv is the docker CLI's environment for s's agent: what docker
// needs of the dispatcher's, and the values dockerArgs names.
func containerEnv(s Spec, vars []string) ([]string, error) {
	return container.HostEnv(os.Environ(), slices.Concat(vars, s.Env))
}

// startIn delivers s's inputs and starts its agent in its container, with
// its output in s.LogPath as on the host.
func startIn(ctx context.Context, s Spec, cmd, vars []string, mounts []container.SubpathMount, parse func(string, *agentrun.Result, time.Time)) (*proc, error) {
	args, err := dockerArgs(s, cmd, vars, mounts)
	if err != nil {
		return nil, err
	}
	env, err := containerEnv(s, vars)
	if err != nil {
		return nil, err
	}
	if err := s.Container.deliver(ctx); err != nil {
		return nil, err
	}
	return start("docker", args, s, env, parse, nil, container.Name(s.Container.RunID))
}

// containerRe is a run's agent container, as container.Name makes it.
var containerRe = regexp.MustCompile(`^factory-[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

// removeContainer stops and removes the container name, and reports whether
// there was one: docker prints the name of a container it removed. One that
// is gone, or that --rm is removing already, is not an error.
func removeContainer(name string) (bool, error) {
	if !containerRe.MatchString(name) {
		return false, fmt.Errorf("container %q: not a run's", name)
	}
	out, err := container.Docker{}.Output(context.Background(), "rm", "--force", name)
	if err != nil {
		msg := strings.ToLower(err.Error())
		if strings.Contains(msg, "no such container") || strings.Contains(msg, "already in progress") {
			return false, nil
		}
		return false, err
	}
	return strings.TrimSpace(string(out)) != "", nil
}
