package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/sh"
	"gopkg.in/yaml.v3"
)

// Agy runs Antigravity's CLI headless: agy -p. A run that is not confined
// starts in its container. agy has no allow lists, so a confined run
// proceeds on every tool call and the factory's PreToolUse hook (factory hook
// pretool, in agy's global hooks file) judges each call against the run's
// Policy.
type Agy struct {
	Bin       string // default "agy"
	Factory   string // the factory binary the hook runs; default this executable
	HooksFile string // agy's hooks file; default HooksFile()

	mu sync.Mutex // one writer of the hooks file at a time
}

func (a *Agy) bin() string {
	if a.Bin != "" {
		return a.Bin
	}
	return "agy"
}

// Interactive is unsupported: the factory starts agy only headless.
func (a *Agy) Interactive(Spec) (*exec.Cmd, error) {
	return nil, errors.ErrUnsupported
}

// alwaysProceed turns agy's own permission checks off for a confined run:
// the hook is the guard.
const alwaysProceed = `{"toolPermission":"always-proceed"}`

// Args builds the command line of a confined run on the host for a spec, its
// prompt and its settings. agy runs commands in the first workspace path in
// sorted order, so the run's directory is the only one. agy -p takes the
// next argument as its prompt, so the prompt is attached to it.
func (a *Agy) Args(s Spec, prompt, settings string) []string {
	return agyArgs(s, prompt, "--add-dir", s.Dir, "--settings", settings)
}

// agyArgs is the agy command line of a run sent prompt. where, what differs
// between a host and a container run, goes after the model.
func agyArgs(s Spec, prompt string, where ...string) []string {
	args := append([]string{"--output-format", "stream-json", "--model", s.Model}, where...)
	if s.Effort != "" {
		args = append(args, "--effort", s.Effort)
	}
	if s.Resume {
		args = append(args, "--conversation", s.SessionID)
	}
	if s.JSONSchema != "" {
		args = append(args, "--json-schema", s.JSONSchema)
	}
	return append(args, "-p="+prompt)
}

// agyPrompt is what agy is started with. agy cannot load the factory
// plugin for one run, so a skill is sent as Claude Code expands it (its base
// directory, its instructions and its arguments), followed by the plugin's
// other skills, which Claude Code would list to the model.
func agyPrompt(s Spec) (string, error) { return agyPromptAt(s, s.PluginDir) }

// agyPromptAt is agyPrompt for an agent that sees the plugin at shown: it
// reads the skills from s.PluginDir and names their paths under shown.
func agyPromptAt(s Spec, shown string) (string, error) {
	p := s.Prompt
	if s.Skill != "" {
		b, err := os.ReadFile(filepath.Join(s.PluginDir, "skills", s.Skill, "SKILL.md"))
		if err != nil {
			return "", fmt.Errorf("skill %s: %w", s.Skill, err)
		}
		p = "Base directory for this skill: " + filepath.Join(shown, "skills", s.Skill) + "\n\n" + strings.TrimSpace(stripFrontmatter(string(b)))
		others, err := otherSkills(s.PluginDir, shown, s.Skill)
		if err != nil {
			return "", err
		}
		if others != "" {
			p += "\n\n" + others
		}
		if s.Prompt != "" {
			p += "\n\nARGUMENTS: " + s.Prompt
		}
	}
	if s.SystemPrompt != "" {
		p = s.SystemPrompt + "\n\n" + p
	}
	return p, nil
}

// otherSkills lists the plugin's skills other than the one being run, by
// name, description and SKILL.md path under shown, or returns "" when there
// are none.
func otherSkills(pluginDir, shown, skip string) (string, error) {
	entries, err := os.ReadDir(filepath.Join(pluginDir, "skills"))
	if err != nil {
		return "", err
	}
	var lines []string
	for _, e := range entries {
		if !e.IsDir() || e.Name() == skip {
			continue
		}
		path := filepath.Join(pluginDir, "skills", e.Name(), "SKILL.md")
		b, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		var fm struct {
			Name        string `yaml:"name"`
			Description string `yaml:"description"`
		}
		if err := yaml.Unmarshal([]byte(frontmatter(string(b))), &fm); err != nil {
			return "", fmt.Errorf("skill %s: frontmatter: %w", e.Name(), err)
		}
		if fm.Name == "" {
			fm.Name = e.Name()
		}
		lines = append(lines, fmt.Sprintf("- %s (%s): %s", fm.Name, filepath.Join(shown, "skills", e.Name(), "SKILL.md"), strings.Join(strings.Fields(fm.Description), " ")))
	}
	if len(lines) == 0 {
		return "", nil
	}
	return "Other skills you can use: when one fits, read its SKILL.md and follow it.\n" + strings.Join(lines, "\n"), nil
}

// frontmatter is the YAML between a file's opening "---" lines, or "".
func frontmatter(s string) string {
	if rest, ok := strings.CutPrefix(s, "---\n"); ok {
		if fm, _, ok := strings.Cut(rest, "\n---\n"); ok {
			return fm
		}
	}
	return ""
}

func stripFrontmatter(s string) string {
	if rest, ok := strings.CutPrefix(s, "---\n"); ok {
		if _, body, ok := strings.Cut(rest, "\n---\n"); ok {
			return body
		}
	}
	return s
}

// policyPath is where a run's policy is written: next to its log.
func policyPath(logPath string) string {
	return strings.TrimSuffix(logPath, filepath.Ext(logPath)) + ".policy.json"
}

// setup makes sure the hook is in agy's hooks file before a confined run,
// since the run proceeds unguarded without it, and writes the run's policy,
// returning the environment that names it to the hook.
func (a *Agy) setup(s Spec, file string) ([]string, error) {
	hooks := a.HooksFile
	if hooks == "" {
		var err error
		if hooks, err = HooksFile(); err != nil {
			return nil, err
		}
	}
	a.mu.Lock()
	err := InstallHook(hooks)
	a.mu.Unlock()
	if err != nil {
		return nil, fmt.Errorf("installing the factory hook for agy: %w", err)
	}
	bin, err := factoryBin(a.Factory)
	if err != nil {
		return nil, err
	}
	if err := savePolicy(file, PolicyFor(s, file, hooks)); err != nil {
		return nil, err
	}
	return []string{PolicyEnv + "=" + file, BinEnv + "=" + bin}, nil
}

// Start launches the run. agy picks a new run's conversation id; the result
// reads it from the log.
func (a *Agy) Start(ctx context.Context, s Spec) (Run, error) {
	in, err := placed(s)
	if err != nil {
		return nil, err
	}
	if !s.Resume {
		s.SessionID = ""
	}
	if in {
		s.SystemPrompt = strings.TrimSpace(s.SystemPrompt + "\n\n" + ContainerNote)
	}
	exited := func(path string, r *agentrun.Result, _ time.Time) { a.exited(path, r, s) }
	if in {
		return a.startIn(ctx, s, exited)
	}
	prompt, err := agyPrompt(s)
	if err != nil {
		return nil, err
	}
	env, err := a.setup(s, policyPath(s.LogPath))
	if err != nil {
		return nil, err
	}
	return start(a.bin(), a.Args(s, prompt, alwaysProceed), s, slices.Concat(os.Environ(), s.Env, env), exited, "")
}

// agyVars are set in a container run's container.
var agyVars = []string{"AGY_CLI_DISABLE_AUTO_UPDATE=1"}

// agyHome mounts agy's home from the run volume, where SeedArgs made it, so
// a later run's --conversation finds the conversation.
func agyHome(c *Container) []container.SubpathMount {
	return []container.SubpathMount{{Volume: container.Volume(c.RunID), Subpath: container.AgyHome, Target: container.AgyHomeTarget}}
}

const agyReport = `last(inputs | select(.event == "result")) | .result | select(.status == "SUCCESS") | .response | strings`

// agyCmd is the command a container run starts, sent prompt: agy with every
// permission, since the container is the boundary.
func agyCmd(s Spec, prompt string) []string {
	command := func(s Spec, prompt string) []string {
		return append([]string{"agy"}, agyArgs(s, prompt, "--add-dir", container.RepoDir, "--dangerously-skip-permissions")...)
	}
	cmd := command(s, prompt)
	if reviews(s) {
		review := command(Spec{Model: s.Model, Effort: s.Effort},
			"/review-agent Review the changes from commit "+s.Review+" to HEAD (git diff "+s.Review+"...HEAD). Change nothing.")
		cmd = container.AfterReview(review, agyReport, cmd...)
	}
	return cmd
}

// ContainerArgs is the docker command line of a run in the container name,
// sent prompt.
func (a *Agy) ContainerArgs(s Spec, name, prompt string) ([]string, error) {
	return dockerArgs(s, name, agyCmd(s, prompt), agyVars, agyHome(s.Container))
}

// startIn starts a run in its container, once agy's home is in the run
// volume with the current sign-in.
func (a *Agy) startIn(ctx context.Context, s Spec, exited func(string, *agentrun.Result, time.Time)) (Run, error) {
	prompt, err := agyPromptAt(s, container.PluginDir)
	if err != nil {
		return nil, err
	}
	c := s.Container
	return startIn(ctx, s, agyCmd(s, prompt), agyVars, agyHome(c), c.seedAgy, exited)
}

// seedAgy makes agy's home in c's volume, with the current sign-in.
func (c *Container) seedAgy(ctx context.Context) error {
	d := container.Docker{}
	if c.AgyAuth != "" {
		ok, err := d.VolumeExists(ctx, c.AgyAuth)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("agy sign-in volume %s does not exist: sign in with `factory login agy`", c.AgyAuth)
		}
	}
	args, err := container.SeedArgs(c.step(), c.AgyAuth)
	if err != nil {
		return err
	}
	if err := d.Run(ctx, args...); err != nil {
		return fmt.Errorf("making agy's home in the run: %w", err)
	}
	return nil
}

// exited reads a finished run's log and, when the run failed, agy's quota
// for s's model: agy's own errors do not say a limit stopped the run. A run
// in a container asks agy there, signed in as the run was.
func (a *Agy) exited(path string, r *agentrun.Result, s Spec) {
	parseAgyFile(path, r)
	if errors.Is(r.Err, agentrun.ErrLogRead) {
		return
	}
	if r.ExitCode == 0 && !r.IsError && (r.Text != "" || r.Structured != nil) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	usage := a.usage
	if contained(s) {
		usage = func(ctx context.Context) ([]byte, error) { return usageIn(ctx, s) }
	}
	out, err := usage(ctx)
	if err != nil {
		return
	}
	if limit, ok := errors.AsType[*agentrun.LimitError](agyQuota(out, s.Model)); ok {
		r.Err = errors.Join(r.Err, limit)
	}
}

// usageIn runs agy usage --json in a container of s's run, with agy's home
// from the run volume: the host has no agy sign-in of its own.
func usageIn(ctx context.Context, s Spec) ([]byte, error) {
	args, err := dockerArgs(s, container.AgentName(s.Container.RunID), []string{"agy", "usage", "--json"}, agyVars, agyHome(s.Container))
	if err != nil {
		return nil, err
	}
	return container.Docker{Env: slices.Concat(agyVars, s.Env)}.Output(ctx, args...)
}

// usage runs agy usage --json.
func (a *Agy) usage(ctx context.Context) ([]byte, error) {
	out, err := sh.Command(ctx, a.bin(), "usage", "--json").Output()
	if err != nil {
		return nil, &sh.Error{Cmd: "agy usage --json", Err: err}
	}
	return out, nil
}

// Probe reads agy's quotas for s.Model; it costs no tokens. It asks agy in
// a container of s.Container's volume, signed in from the sign-in volume as
// runs are, not as agy on the host.
func (a *Agy) Probe(ctx context.Context, s Spec) error {
	if s.Container == nil {
		return errors.New("agy's quota is read in a container, and this probe has none")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := s.Container.check(ctx); err != nil {
		return err
	}
	if err := s.Container.seedAgy(ctx); err != nil {
		return err
	}
	out, err := usageIn(ctx, s)
	if err != nil {
		return err
	}
	return agyQuota(out, s.Model)
}

func (a *Agy) Ask(ctx context.Context, q Query) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	tmp, err := os.MkdirTemp("", "factory-agy-ask-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	s := q.spec()
	env, err := a.setup(s, filepath.Join(tmp, "ask.policy.json"))
	if err != nil {
		return "", err
	}
	cmd := sh.Command(ctx, a.bin(), a.Args(s, q.Prompt, alwaysProceed)...)
	cmd.Env = append(os.Environ(), env...)
	return q.run(ctx, cmd, "agy -p (helper)", parseAgyLog)
}
