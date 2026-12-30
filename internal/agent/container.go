package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
// container.RepoDir of the run's volume, which Start refuses to run without.
type Container struct {
	Image  string
	RunID  string // names the run's volume and containers
	Home   string // the factory home that labels its containers, or ""
	Mirror string // host folder of the repo's bare mirror
	Limits container.Limits
	// ClaudeAuth is a docker volume holding Claude's long-lived token,
	// mounted read-only in a claude run; or "".
	ClaudeAuth string
	// AgyAuth is a docker volume holding a signed-in ~/.gemini, copied into
	// an agy run's volume at each start; or "".
	AgyAuth string
	// CodexAuth is a docker volume holding a signed-in Codex's auth.json,
	// copied into a codex run's volume at each start and copied back when
	// the run refreshed it; or "".
	CodexAuth string
	// Inputs are host files delivered to container.InputDir, by their base
	// names, which must differ, before the agent starts: a prompt names them
	// there.
	Inputs []string
}

// ContainerNote is what every run in a container is told about where it
// runs. It has no credentials, so a push would fail anyway; the note keeps
// it from trying.
const ContainerNote = "You run in a throwaway container, in your own clone of the repository at " + container.RepoDir +
	", with no credentials for git, GitHub or bd. You can't push: the factory pushes your commits, " +
	"and opens and updates the pull request, from the result you return. Commit your work in the clone."

// contained reports whether s runs in a container. A confined run stays on
// the host: its allowed commands read bd and GitHub with the lead's
// credentials.
func contained(s Spec) bool { return s.Container != nil && !s.Confined }

// errUncontained refuses a run that is neither confined nor in a container:
// it may use a shell freely, and only a container holds it.
var errUncontained = errors.New("a run that is not confined runs only in a container, and this one has none")

// placed is contained(s), or errUncontained for a run that may run nowhere.
func placed(s Spec) (bool, error) {
	if !s.Confined && s.Container == nil {
		return false, errUncontained
	}
	return contained(s), nil
}

// stepDeadline bounds each short step that runs before or after the agent.
const stepDeadline = 2 * time.Minute

func (c *Container) step() container.Step {
	return container.Step{RunID: c.RunID, Home: c.Home, Image: c.Image, Limits: c.Limits, Deadline: stepDeadline}
}

// check refuses a run whose volume is missing, since mounting it would
// make it empty, or whose inputs would land on the same file.
func (c *Container) check(ctx context.Context) error {
	seen := map[string]string{}
	for _, f := range c.Inputs {
		if other, ok := seen[filepath.Base(f)]; ok {
			return fmt.Errorf("inputs %s and %s would both be %s in the run", other, f, filepath.Base(f))
		}
		seen[filepath.Base(f)] = f
	}
	vol := container.Volume(c.RunID)
	ok, err := container.Docker{}.VolumeExists(ctx, vol)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("run %s has no volume %s: clone the run into it first", c.RunID, vol)
	}
	return nil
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

// dockerArgs is the docker command line that runs cmd as s's agent in the
// container name, with vars (KEY=value) and s.Env set in it and mounts
// added. The values travel in the docker CLI's environment (containerEnv):
// the command line names them only. The resume of a review run goes ahead
// only once its built-in review has reported.
func dockerArgs(s Spec, name string, cmd, vars []string, mounts []container.SubpathMount) ([]string, error) {
	c := s.Container
	if resumesReview(s) {
		cmd = container.ResumeAfterReview(cmd...)
	}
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
	return container.AgentArgs(container.Agent{RunID: c.RunID, Home: c.Home, Name: name, Image: c.Image, Mirror: c.Mirror,
		Env: names, Mounts: mounts, Limits: c.Limits, Cmd: cmd})
}

// containerEnv is the docker CLI's environment for s's agent: what docker
// needs of the dispatcher's, and the values dockerArgs names.
func containerEnv(s Spec, vars []string) ([]string, error) {
	return container.HostEnv(os.Environ(), slices.Concat(vars, s.Env))
}

// has reports whether c holds provider's sign-in for a run of another
// provider, own: a planner's container has every sign-in the repo uses, so
// it can try each CLI.
func (c *Container) has(own, provider string) bool {
	if own == provider {
		return false
	}
	switch provider {
	case "claude":
		return c.ClaudeAuth != ""
	case "agy":
		return c.AgyAuth != ""
	case "codex":
		return c.CodexAuth != ""
	}
	return false
}

// others adds, to the command, variables and mounts of a run of provider
// own, what the other providers' CLIs need to find the sign-ins c holds.
func (c *Container) others(own string, cmd, vars []string, mounts []container.SubpathMount) ([]string, []string, []container.SubpathMount) {
	vars, mounts = slices.Clone(vars), slices.Clone(mounts)
	if c.has(own, "claude") {
		cmd, vars, mounts = container.WithClaudeToken(cmd...), append(vars, claudeVars...), append(mounts, claudeAuth(c)...)
	}
	if c.has(own, "agy") {
		vars, mounts = append(vars, agyVars...), append(mounts, agyHome(c)...)
	}
	if c.has(own, "codex") {
		vars, mounts = append(vars, codexVars...), append(mounts, codexHome(c)...)
	}
	return cmd, vars, mounts
}

// seedOthers readies in c's volume the sign-ins others mounts.
func (c *Container) seedOthers(ctx context.Context, own string) error {
	if c.has(own, "claude") {
		if err := c.checkClaudeAuth(ctx); err != nil {
			return err
		}
	}
	if c.has(own, "agy") {
		if err := c.seedAgy(ctx); err != nil {
			return err
		}
	}
	if c.has(own, "codex") {
		return c.seedCodex(ctx)
	}
	return nil
}

// startIn checks s's container, runs prepare unless it is nil, readies the
// other providers' sign-ins it holds (others), delivers s's inputs and
// starts the agent of provider own in its container, with its output in
// s.LogPath as on the host. A Codex sign-in the run refreshed is saved back
// when it exits, whichever provider it ran on.
func startIn(ctx context.Context, own string, s Spec, cmd, vars []string, mounts []container.SubpathMount, prepare func(context.Context) error, parse func(string, *agentrun.Result, time.Time)) (*proc, error) {
	name := container.AgentName(s.Container.RunID)
	ctr := *s.Container
	cmd, vars, mounts = ctr.others(own, cmd, vars, mounts)
	if ctr.has(own, "codex") {
		inner := parse
		parse = func(path string, r *agentrun.Result, now time.Time) {
			inner(path, r, now)
			if err := ctr.saveCodex(); err != nil {
				note(path, "saving the sign-in codex refreshed: %v", err)
			}
		}
	}
	args, err := dockerArgs(s, name, cmd, vars, mounts)
	if err != nil {
		return nil, err
	}
	env, err := containerEnv(s, vars)
	if err != nil {
		return nil, err
	}
	if err := s.Container.check(ctx); err != nil {
		return nil, err
	}
	if prepare != nil {
		if err := prepare(ctx); err != nil {
			return nil, err
		}
	}
	if err := ctr.seedOthers(ctx, own); err != nil {
		return nil, err
	}
	if err := s.Container.deliver(ctx); err != nil {
		return nil, err
	}
	return start("docker", args, s, env, parse, name)
}

// removeTimeout bounds removing a container, so Kill and a restart never
// wait long on a docker that does not answer.
const removeTimeout = 15 * time.Second

// removeContainer stops and removes the agent container name, and reports
// whether there was one: docker prints the name of a container it removed.
// An already absent container is not an error.
func removeContainer(ctx context.Context, name string) (bool, error) {
	if !container.IsAgentName(name) {
		return false, fmt.Errorf("container %q: not a run's agent container", name)
	}
	ctx, cancel := context.WithTimeout(ctx, removeTimeout)
	defer cancel()
	out, err := container.Docker{}.Output(ctx, "rm", "--force", name)
	if err != nil {
		msg := strings.ToLower(err.Error())
		if strings.Contains(msg, "no such container") {
			return false, nil
		}
		return false, err
	}
	return strings.TrimSpace(string(out)) != "", nil
}
