package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/container"
	"github.com/ericschaal/factory/internal/sh"
)

// Codex runs OpenAI's Codex CLI headless: codex exec --json, signed in as
// the lead. A run that is not confined starts in its container, signed in
// from the sign-in volume. A confined run runs on the host (codex login, in
// ~/.codex) in Codex's read-only sandbox, which is its boundary: it may run
// any command, and the OS stops every write and all network access. No hook
// narrows it to the run's tools.
type Codex struct {
	Bin string // default "codex"
}

func (c *Codex) bin() string {
	if c.Bin != "" {
		return c.Bin
	}
	return "codex"
}

// Args builds the command line of a confined run of s sent prompt, with the
// result's strict schema in schemaFile ("" for none). Codex refuses -s, -C
// and --add-dir after resume, so resume <id> comes last, before the prompt.
func (c *Codex) Args(s Spec, prompt, schemaFile string) []string {
	args := []string{"exec", "--json", "-m", s.Model, "--ignore-user-config", "--skip-git-repo-check",
		"-s", "read-only", "-c", `approval_policy="never"`, "-c", `web_search="disabled"`}
	if s.ephemeral {
		args = append(args, "--ephemeral")
	}
	args = append(args, codexShell...)
	args = append(args, codexEffort(s)...)
	for _, d := range s.AddDirs {
		args = append(args, "--add-dir", d)
	}
	args = append(args, "-C", s.Dir)
	if schemaFile != "" {
		args = append(args, "--output-schema", schemaFile)
	}
	if s.Resume {
		args = append(args, "resume", s.SessionID)
	}
	return append(args, "--", prompt)
}

// codexShell runs the agent's commands in a plain shell, not a login one: a
// login shell reads /etc/profile, which resets the PATH an image sets, so
// tools such as go vanish from a run in a container.
var codexShell = []string{"-c", "allow_login_shell=false"}

// codexNoAccountTools turns off the features that start the tool servers of
// the plugins and apps installed on the signed-in ChatGPT account, which
// nobody chose for a run. Codex refuses to start on a feature name it does
// not know, so a version that drops one of these fails every run that sets it.
var codexNoAccountTools = []string{"--disable", "plugins", "--disable", "apps"}

// codexEffort is the config override that sets s's reasoning effort, none
// for the model's default.
func codexEffort(s Spec) []string {
	if s.Effort == "" {
		return nil
	}
	return []string{"-c", fmt.Sprintf("model_reasoning_effort=%q", s.Effort)}
}

// Start launches the run. Codex picks a new run's thread id; the result
// reads it from the log.
func (c *Codex) Start(ctx context.Context, s Spec) (Run, error) {
	in, err := placed(s)
	if err != nil {
		return nil, err
	}
	if !s.Resume {
		s.SessionID = ""
	} else if err := markThreadTotal(s.LogPath, s.SessionID); err != nil {
		return nil, err
	}
	if in {
		return c.startIn(ctx, s)
	}
	prompt, err := agyPrompt(s)
	if err != nil {
		return nil, err
	}
	schema, err := schemaFile(s, schemaPath(s.LogPath))
	if err != nil {
		return nil, err
	}
	return start(c.bin(), c.Args(s, prompt, schema), s, slices.Concat(os.Environ(), s.Env), parseCodexFile, "")
}

// codexVars are set in a container run's container.
var codexVars = []string{"CODEX_HOME=" + container.CodexHomeTarget}

// codexHome mounts Codex's home from the run volume, where CodexSeedArgs
// made it, so a later run's resume finds the thread.
func codexHome(c *Container) []container.SubpathMount {
	return []container.SubpathMount{{Volume: container.Volume(c.RunID), Subpath: container.CodexHome, Target: container.CodexHomeTarget}}
}

// codexCmd is the command a container run of s starts, sent prompt, with
// the result's strict schema in schemaFile ("" for none): codex with every
// permission, since the container is the boundary. resume <id> comes last,
// as in Args.
func codexCmd(s Spec, prompt, schemaFile string) []string {
	cmd := codexExec(s)
	if schemaFile != "" {
		cmd = append(cmd, "--output-schema", schemaFile)
	}
	if s.Resume {
		cmd = append(cmd, "resume", s.SessionID)
	}
	cmd = append(cmd, "--", prompt)
	if reviews(s) {
		review := append(codexExec(s), "review", "--base", s.Review, "-o", container.ReviewDraft)
		cmd = container.AfterReview(codexReviewUsage(container.ReviewDraft, review), "", cmd...)
	}
	return cmd
}

// reviewUsageEvent is the line the factory writes in a run's log for each
// thread of Codex's built-in review, with the thread's total: the review
// runs in a thread of its own, whose turns the JSON output reports with no
// usage.
const reviewUsageEvent = "factory.review_usage"

// codexReviewUsage is review, Codex's built-in review, followed by a
// reviewUsageEvent line for each thread it began in CODEX_HOME, taken from
// the thread's last token count; it ends as review did. A review that
// stopped before its assessment still writes a report, saying so, and exits
// 0: that one fails.
func codexReviewUsage(report string, review []string) []string {
	script := `report=$1
shift
rollouts() { find "$CODEX_HOME/sessions" -name 'rollout-*.jsonl' 2>/dev/null; }
before=$(mktemp) || exit
rollouts > "$before"
"$@"
rc=$?
for f in $(rollouts | grep -vxF -f "$before"); do
  u=$(grep '"type":"token_count"' "$f" | tail -n 1 | sed -n 's/.*"total_token_usage":\({[^}]*}\).*/\1/p')
  [ -n "$u" ] && printf '{"type":"` + reviewUsageEvent + `","thread_id":"%s","usage":%s}\n' "${f##*/}" "$u"
done
rm -f "$before"
if [ "$rc" -eq 0 ] && head -n 1 "$report" 2>/dev/null | grep -q '^` + codexReviewInterrupted + `'; then
  echo "factory: Codex's built-in review was interrupted" >&2
  exit 1
fi
exit "$rc"`
	return append([]string{"sh", "-c", script, "sh", report}, review...)
}

// codexReviewInterrupted is how Codex's review report begins when the review
// stopped before its assessment.
const codexReviewInterrupted = "Review was interrupted"

// codexExec is codex exec as a container run starts it, before its
// subcommand and prompt.
func codexExec(s Spec) []string {
	cmd := []string{"codex", "exec", "--json", "-m", s.Model, "--dangerously-bypass-approvals-and-sandbox",
		"--skip-git-repo-check", "-C", container.RepoDir}
	cmd = append(cmd, codexNoAccountTools...)
	cmd = append(cmd, codexShell...)
	return append(cmd, codexEffort(s)...)
}

// inContainer is what a container run of s starts: its command, sent the
// skill as the image has it and told where it runs, and the host file its
// strict result schema goes in before it is delivered to the run, "" when s
// has no schema.
func (c *Codex) inContainer(s Spec) (cmd []string, schemaFile string, err error) {
	s.SystemPrompt = strings.TrimSpace(s.SystemPrompt + "\n\n" + workspaceNote(s))
	prompt, err := agyPromptAt(s, container.PluginDir)
	if err != nil {
		return nil, "", err
	}
	delivered := ""
	if s.JSONSchema != "" {
		schemaFile = schemaPath(s.LogPath)
		delivered = container.InputDir + "/" + filepath.Base(schemaFile)
	}
	return codexCmd(s, prompt, delivered), schemaFile, nil
}

// ContainerArgs is the docker command line of a run in the container name.
func (c *Codex) ContainerArgs(s Spec, name string) ([]string, error) {
	cmd, _, err := c.inContainer(s)
	if err != nil {
		return nil, err
	}
	return dockerArgs(s, name, cmd, codexVars, codexHome(s.Container))
}

// startIn starts a run in its container, once Codex's home is in the run
// volume with the current sign-in and the strict schema is among the run's
// inputs. When the run exits, however it does, the sign-in it refreshed
// goes back to the sign-in volume.
func (c *Codex) startIn(ctx context.Context, s Spec) (Run, error) {
	cmd, schemaFile, err := c.inContainer(s)
	if err != nil {
		return nil, err
	}
	ctr := *s.Container
	if schemaFile != "" {
		if err := os.MkdirAll(filepath.Dir(schemaFile), 0o755); err != nil {
			return nil, err
		}
		if err := writeStrict(schemaFile, s.JSONSchema); err != nil {
			return nil, err
		}
		ctr.Inputs = append(slices.Clone(ctr.Inputs), schemaFile)
	}
	s.Container = &ctr
	exited := func(path string, r *agentrun.Result, now time.Time) {
		parseCodexContainerFile(path, r, now)
		if err := ctr.saveCodex(); err != nil {
			note(path, "saving the sign-in codex refreshed: %v", err)
		}
	}
	return startIn(ctx, "codex", s, cmd, codexVars, codexHome(&ctr), ctr.seedCodex, exited)
}

// CodexSignIn says how the lead signs in to Codex in the sign-in volume. It
// is a sign-in of the volume's own: a copy of the host's would be
// superseded by the host's next refresh.
const CodexSignIn = "sign in with `factory login codex`"

// codexAuth is c's sign-in volume, which a codex run cannot start without:
// docker would make a missing one, empty.
func (c *Container) codexAuth(ctx context.Context) error {
	if c.CodexAuth == "" {
		return errors.New("a codex run in a container needs the sign-in volume, and this one names none")
	}
	ok, err := container.Docker{}.VolumeExists(ctx, c.CodexAuth)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("codex sign-in volume %s does not exist: %s", c.CodexAuth, CodexSignIn)
	}
	return nil
}

// seedCodex makes Codex's home in c's volume, with the current sign-in.
func (c *Container) seedCodex(ctx context.Context) error {
	if err := c.codexAuth(ctx); err != nil {
		return err
	}
	args, err := container.CodexSeedArgs(c.step(), c.CodexAuth)
	if err != nil {
		return err
	}
	if err := (container.Docker{}).Run(ctx, args...); err != nil {
		return fmt.Errorf("making codex's home in the run from the sign-in volume %s (%s): %w", c.CodexAuth, CodexSignIn, err)
	}
	return nil
}

// saveCodex copies the sign-in a finished run's Codex refreshed back to the
// sign-in volume. No context stops it: it runs when the run is over, a
// killed one included.
func (c *Container) saveCodex() error {
	ctx, cancel := context.WithTimeout(context.Background(), stepDeadline+removeTimeout)
	defer cancel()
	if err := c.codexAuth(ctx); err != nil {
		return err
	}
	if c.VM != nil {
		return c.saveVMAuth(ctx)
	}
	args, err := container.CodexSaveArgs(c.step(), c.CodexAuth)
	if err != nil {
		return err
	}
	out, err := container.Docker{}.Output(ctx, args...)
	if err != nil {
		return err
	}
	_, err = container.ParseCodexSave(out)
	return err
}

func (c *Codex) Ask(ctx context.Context, q Query) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	s := q.spec()
	var schema string
	if q.JSONSchema != "" {
		tmp, err := os.MkdirTemp("", "factory-codex-ask-")
		if err != nil {
			return "", err
		}
		defer os.RemoveAll(tmp)
		schema, err = schemaFile(s, filepath.Join(tmp, "ask.schema.json"))
		if err != nil {
			return "", err
		}
	}
	cmd := sh.Command(ctx, c.bin(), c.Args(s, q.Prompt, schema)...)
	return q.run(ctx, cmd, "codex exec (helper)", func(in io.Reader, r *agentrun.Result) {
		parseCodexLog(in, r, time.Now())
	})
}

func (c *Codex) Probe(ctx context.Context, s Spec) error {
	return probe(ctx, c, s, 2*time.Minute)
}
