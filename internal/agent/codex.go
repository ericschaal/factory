package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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

// Interactive is unsupported: the factory starts codex only headless.
func (c *Codex) Interactive(Spec) (*exec.Cmd, error) {
	return nil, errors.ErrUnsupported
}

// Args builds the command line of a confined run of s sent prompt, with the
// result's strict schema in schemaFile ("" for none). Codex refuses -s, -C
// and --add-dir after resume, so resume <id> comes last, before the prompt.
func (c *Codex) Args(s Spec, prompt, schemaFile string) []string {
	args := []string{"exec", "--json", "-m", s.Model, "--ignore-user-config", "--skip-git-repo-check",
		"-s", "read-only", "-c", `approval_policy="never"`, "-c", `web_search="disabled"`}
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

// codexEffort is the config override that sets s's reasoning effort, none
// for the model's default.
func codexEffort(s Spec) []string {
	if s.Effort == "" {
		return nil
	}
	return []string{"-c", fmt.Sprintf("model_reasoning_effort=%q", s.Effort)}
}

// schemaPath is where a run's strict result schema is written: next to its
// log.
func schemaPath(logPath string) string {
	return strings.TrimSuffix(logPath, filepath.Ext(logPath)) + ".schema.json"
}

// schemaFile writes the strict form of s's result schema to file and
// returns the file to pass, "" when s has none.
func schemaFile(s Spec, file string) (string, error) {
	if s.JSONSchema == "" {
		return "", nil
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return "", err
	}
	return file, writeStrict(file, s.JSONSchema)
}

// writeStrict writes the strict form of the result schema to file.
func writeStrict(file, schema string) error {
	strict, err := StrictSchema(schema)
	if err != nil {
		return err
	}
	return os.WriteFile(file, []byte(strict), 0o644)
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
	cmd = append(cmd, codexShell...)
	return append(cmd, codexEffort(s)...)
}

// inContainer is what a container run of s starts: its command, sent the
// skill as the image has it and told where it runs, and the host file its
// strict result schema goes in before it is delivered to the run, "" when s
// has no schema.
func (c *Codex) inContainer(s Spec) (cmd []string, schemaFile string, err error) {
	s.SystemPrompt = strings.TrimSpace(s.SystemPrompt + "\n\n" + ContainerNote)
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
		parseCodexFile(path, r, now)
		if err := ctr.saveCodex(); err != nil {
			note(path, "saving the sign-in codex refreshed: %v", err)
		}
	}
	return startIn(ctx, s, cmd, codexVars, codexHome(&ctr), ctr.seedCodex, exited)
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

// Parse reads a run's log.
func (c *Codex) Parse(logPath string, now time.Time) agentrun.Result {
	var r agentrun.Result
	parseCodexFile(logPath, &r, now)
	return r
}

func parseCodexFile(path string, r *agentrun.Result, now time.Time) {
	f, offset, err := openRunLog(path)
	if err != nil {
		failedLog(r, err)
		return
	}
	defer f.Close()
	parseCodexLogFrom(f, offset, r, now)
}

// confinedRun runs a one-shot confined run of s in a temporary directory
// for its files, and parses its output.
func (c *Codex) confinedRun(ctx context.Context, s Spec, name string) (agentrun.Result, []byte, error) {
	tmp, err := os.MkdirTemp("", "factory-codex-"+name+"-")
	if err != nil {
		return agentrun.Result{}, nil, err
	}
	defer os.RemoveAll(tmp)
	schema, err := schemaFile(s, filepath.Join(tmp, name+".schema.json"))
	if err != nil {
		return agentrun.Result{}, nil, err
	}
	cmd := sh.Command(ctx, c.bin(), c.Args(s, s.Prompt, schema)...)
	cmd.Dir = s.Dir
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	runErr := cmd.Run()
	var r agentrun.Result
	parseCodexLog(bytes.NewReader(out.Bytes()), &r, time.Now())
	if runErr != nil && ctx.Err() != nil {
		runErr = fmt.Errorf("%w: %w", ctx.Err(), runErr)
	}
	return r, out.Bytes(), runErr
}

// Ask runs a one-shot confined prompt, which may only read.
func (c *Codex) Ask(ctx context.Context, dir, model, prompt, schema string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	s := Spec{Dir: dir, Model: model, Prompt: prompt, Confined: true, JSONSchema: schema}
	r, out, err := c.confinedRun(ctx, s, "ask")
	if err != nil || r.IsError {
		switch {
		case err != nil && r.Text != "":
			err = fmt.Errorf("%w: %s", err, r.Text)
		case err == nil && r.Text != "":
			err = errors.New(r.Text)
		case err == nil:
			err = errors.New("codex reported an error with no text")
		}
		return "", &sh.Error{Cmd: "codex exec (helper)", Err: err, Stderr: string(out)}
	}
	if schema != "" {
		if r.Structured == nil {
			return "", fmt.Errorf("codex helper: no structured output: %s", r.Text)
		}
		return string(r.Structured), nil
	}
	return strings.TrimSpace(r.Text), nil
}

// Probe sends s.Model a one-word prompt from an empty directory, in a
// confined run. A request the usage limit rejects costs nothing; one it
// accepts is a single short turn. It runs on the host,
// signed in as the confined runs are.
func (c *Codex) Probe(ctx context.Context, s Spec) (agentrun.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	dir, err := os.MkdirTemp("", "factory-probe-")
	if err != nil {
		return agentrun.Result{}, err
	}
	defer os.RemoveAll(dir)
	r, out, err := c.confinedRun(ctx, Spec{Dir: dir, Model: s.Model, Prompt: "Reply with OK.", Confined: true}, "probe")
	if _, limited := errors.AsType[*agentrun.LimitError](r.Err); limited {
		return r, nil
	}
	if err != nil || r.IsError {
		if err == nil {
			err = errors.New(r.Text)
		}
		return r, &sh.Error{Cmd: "codex exec (limit probe)", Err: err, Stderr: string(out)}
	}
	return r, nil
}

// codexEvent is a line of codex exec --json.
type codexEvent struct {
	Type     string      `json:"type"`
	ThreadID string      `json:"thread_id,omitempty"` // thread.started, threadTotalEvent, reviewUsageEvent
	Message  string      `json:"message,omitempty"`   // error
	Usage    *codexUsage `json:"usage,omitempty"`     // turn.completed, threadTotalEvent, reviewUsageEvent
	Error    *struct {
		Message string `json:"message"`
	} `json:"error"` // turn.failed
	Item *struct {
		Type string `json:"type"` // "agent_message", "command_execution", "error" (a warning), …
		Text string `json:"text"`
	} `json:"item"` // item.completed
}

// codexUsage is a turn's token usage, summed over its thread so far:
// a resumed thread's turns count its earlier turns too. input_tokens holds
// the cached ones and output_tokens the reasoning ones.
type codexUsage struct {
	Input      int64 `json:"input_tokens"`
	Cached     int64 `json:"cached_input_tokens"`
	CacheWrite int64 `json:"cache_write_input_tokens"`
	Output     int64 `json:"output_tokens"`
}

// threadTotalEvent is the line the factory writes in a run's log, before
// the run resumes a thread begun in other logs, with the thread's total
// from them: the parser counts only the run's own turns.
const threadTotalEvent = "factory.thread_total"

// markThreadTotal writes thread's last total in the other logs in the
// directory of logPath, when they have one, to logPath.
func markThreadTotal(logPath, thread string) error {
	total, ok, err := threadTotal(logPath, thread)
	if err != nil || !ok {
		return err
	}
	line, err := json.Marshal(codexEvent{Type: threadTotalEvent, ThreadID: thread, Usage: &total})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	return errors.Join(err, f.Close())
}

// threadTotal is thread's last total in the logs next to logPath, but not
// in logPath. A running total only grows and one run at a time uses a
// thread, so the newest log with a completed turn on it has the largest:
// the logs are read newest first, up to that one.
func threadTotal(logPath, thread string) (codexUsage, bool, error) {
	logs, err := filepath.Glob(filepath.Join(filepath.Dir(logPath), "*.log"))
	if err != nil {
		return codexUsage{}, false, err
	}
	type log struct {
		path string
		mod  time.Time
	}
	var byAge []log
	for _, l := range logs {
		if l == logPath {
			continue
		}
		if fi, err := os.Stat(l); err == nil {
			byAge = append(byAge, log{l, fi.ModTime()})
		}
	}
	slices.SortFunc(byAge, func(a, b log) int {
		if c := b.mod.Compare(a.mod); c != 0 {
			return c
		}
		return strings.Compare(b.path, a.path)
	})
	for _, l := range byAge {
		b, err := os.ReadFile(l.path)
		if err != nil || !bytes.Contains(b, []byte(thread)) {
			continue
		}
		if t, ok := codexTotals(bytes.NewReader(b))[thread]; ok {
			return t, true, nil
		}
	}
	return codexUsage{}, false, nil
}

// codexTotals is each thread's last running total in a codex log.
func codexTotals(in io.Reader) map[string]codexUsage {
	totals := map[string]codexUsage{}
	thread := ""
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var e codexEvent
		if ln := sc.Bytes(); len(ln) == 0 || ln[0] != '{' || json.Unmarshal(ln, &e) != nil {
			continue
		}
		switch {
		case e.Type == "thread.started":
			thread = e.ThreadID
		case e.Type == "turn.completed" && e.Usage != nil:
			totals[thread] = *e.Usage
		}
	}
	return totals
}

// noRollout is what codex exec resume says of a thread it cannot find.
const noRollout = "no rollout found for thread id"

// parseCodexLog reads a codex exec --json log (its stderr mixed in, and the
// factory's own notes, which are not Codex's and skipped) and fills in the
// result fields. A resumed turn appends to the log, so only the
// last turn's message counts, and the run is judged on what came after the
// last turn that completed. Usage is each thread's last count in the log,
// less its total before the log, which markThreadTotal wrote.
// Codex reports no cost, so usage is marked NoPrice.
func parseCodexLog(in io.Reader, r *agentrun.Result, now time.Time) {
	parseCodexLogFrom(in, 0, r, now)
}

func parseCodexLogFrom(in io.Reader, offset int64, r *agentrun.Result, now time.Time) {
	l := codexLog{usage: map[string]codexUsage{}, before: map[string]codexUsage{}}
	err := scanRunLog(in, offset, func(ln []byte) {
		var e codexEvent
		if len(ln) == 0 || ln[0] != '{' || json.Unmarshal(ln, &e) != nil {
			if s := strings.TrimSpace(string(ln)); s != "" && !strings.HasPrefix(s, factoryNote) {
				l.since = append(l.since, s)
			}
			return
		}
		l.event(e, r)
	}, func() {
		l.text, l.failed, l.turned, l.since = "", "", false, nil
		r.SessionID = ""
	})

	r.Usage = l.used()
	r.IsError = l.failed != ""
	r.Text, r.Structured = l.text, nil
	if l.failed != "" && l.text == "" {
		r.Text = l.failed
	}
	if l.turned && l.failed == "" {
		r.Structured = typedResult(l.text)
	}
	var errs []error
	var limit *agentrun.LimitError
	for _, s := range l.since {
		if strings.Contains(s, noRollout) && !slices.Contains(errs, agentrun.ErrSessionNotFound) {
			// The resume started no thread: the turn before it is not this
			// run's result.
			r.IsError, r.Text, r.Structured = true, s, nil
			errs = append(errs, agentrun.ErrSessionNotFound)
		}
		if codexLimitRE.MatchString(s) {
			limit = &agentrun.LimitError{Line: s, Reset: codexReset(s, now)}
		}
	}
	if limit != nil {
		errs = append(errs, limit)
	}
	r.Err = errors.Join(errs...)
	failedLog(r, err)
}

// codexLog is what parseCodexLog has read of a log so far.
type codexLog struct {
	text   string // the last turn's final agent message
	failed string // why the last turn failed, if it did
	turned bool   // a turn has ended
	// since the last turn that completed: stderr lines and error events
	since  []string
	thread string
	usage  map[string]codexUsage // a thread's last count
	before map[string]codexUsage // a thread's total before this log
}

func (l *codexLog) event(e codexEvent, r *agentrun.Result) {
	switch e.Type {
	case "thread.started":
		l.text, l.failed, l.turned = "", "", false
		l.thread = e.ThreadID
		r.SessionID = l.thread
	case "turn.started":
		l.text, l.failed, l.turned = "", "", false
	case "item.completed":
		if e.Item != nil && e.Item.Type == "agent_message" {
			l.text = e.Item.Text
		}
	case "turn.completed":
		l.turned, l.since = true, nil
		if e.Usage != nil {
			l.usage[l.thread] = *e.Usage
		}
	case reviewUsageEvent:
		if e.Usage != nil {
			l.usage[e.ThreadID] = *e.Usage
		}
	case threadTotalEvent:
		if _, ok := l.before[e.ThreadID]; !ok && e.Usage != nil {
			l.before[e.ThreadID] = *e.Usage
		}
	case "turn.failed":
		l.turned, l.failed = true, "the turn failed"
		if e.Error != nil && e.Error.Message != "" {
			l.failed = e.Error.Message
			l.since = append(l.since, l.failed)
		}
	case "error":
		if e.Message != "" {
			l.since = append(l.since, e.Message)
		}
	}
}

// used is what the log's own turns used.
func (l *codexLog) used() agentrun.Usage {
	var u agentrun.Usage
	for id, t := range l.usage {
		b := l.before[id]
		u.Input += t.Input - t.Cached - (b.Input - b.Cached)
		u.CacheRead += t.Cached - b.Cached
		u.CacheWrite += t.CacheWrite - b.CacheWrite
		u.Output += t.Output - b.Output
	}
	u.NoPrice = u != (agentrun.Usage{})
	return u
}

// typedResult is a final message that is a JSON object, with its null
// fields dropped, or nil. A strict schema makes an optional field nullable,
// where the dispatcher's own schema leaves it out.
func typedResult(text string) []byte {
	// Reject duplicate fields before normalizing the object.
	var v map[string]any
	if jsonv2.Unmarshal([]byte(text), &v) != nil || v == nil {
		return nil
	}
	b, err := json.Marshal(dropNulls(v))
	if err != nil {
		return nil
	}
	return b
}

// dropNulls removes every object field whose value is null, at any depth.
func dropNulls(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, f := range x {
			if f == nil {
				delete(x, k)
			} else {
				x[k] = dropNulls(f)
			}
		}
	case []any:
		for i, f := range x {
			x[i] = dropNulls(f)
		}
	}
	return v
}

// codexLimitRE matches Codex's usage limit ("You've hit your usage limit.
// … try again at 2:26 PM.") and a rate limit it gave up retrying.
var codexLimitRE = regexp.MustCompile(`(?i)usage limit|rate limit|429 Too Many Requests`)

var (
	codexDateRE  = regexp.MustCompile(`try again at ([A-Z][a-z]{2}) (\d{1,2})(?:st|nd|rd|th)?, (\d{4}) (\d{1,2}:\d{2} [AP]M)`)
	codexClockRE = regexp.MustCompile(`try again at (\d{1,2}:\d{2} [AP]M)`)
)

// codexReset reads when a usage limit resets from Codex's message, which
// gives the local time of the machine codex runs on: a date and time, or a
// time of day within the next 24 hours. Zero if it says neither.
func codexReset(s string, now time.Time) time.Time {
	if m := codexDateRE.FindStringSubmatch(s); m != nil {
		t, err := time.ParseInLocation("Jan 2 2006 3:04 PM", m[1]+" "+m[2]+" "+m[3]+" "+m[4], now.Location())
		if err == nil {
			return t
		}
		return time.Time{}
	}
	m := codexClockRE.FindStringSubmatch(s)
	if m == nil {
		return time.Time{}
	}
	c, err := time.Parse("3:04 PM", m[1])
	if err != nil {
		return time.Time{}
	}
	t := time.Date(now.Year(), now.Month(), now.Day(), c.Hour(), c.Minute(), 0, 0, now.Location())
	if !t.After(now) {
		t = t.AddDate(0, 0, 1)
	}
	return t
}

// StrictSchema rewrites a JSON Schema for OpenAI's strict structured
// output: every object lists all its properties in required, a property
// that was optional may be null instead, and no object takes other
// properties.
func StrictSchema(schema string) (string, error) {
	var v any
	if err := json.Unmarshal([]byte(schema), &v); err != nil {
		return "", fmt.Errorf("result schema: %w", err)
	}
	b, err := jsonv2.Marshal(strict(v), jsonv2.Deterministic(true))
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// strict rewrites one schema node and the schemas under it.
func strict(v any) any {
	s, ok := v.(map[string]any)
	if !ok {
		return v
	}
	for _, k := range []string{"items", "additionalItems", "not"} {
		if sub, ok := s[k]; ok {
			s[k] = strict(sub)
		}
	}
	for _, k := range []string{"anyOf", "oneOf", "allOf", "prefixItems"} {
		if subs, ok := s[k].([]any); ok {
			for i, sub := range subs {
				subs[i] = strict(sub)
			}
		}
	}
	for _, k := range []string{"$defs", "definitions"} {
		if defs, ok := s[k].(map[string]any); ok {
			for name, sub := range defs {
				defs[name] = strict(sub)
			}
		}
	}
	props, ok := s["properties"].(map[string]any)
	if !ok {
		return s
	}
	required := map[string]bool{}
	if req, ok := s["required"].([]any); ok {
		for _, k := range req {
			if name, ok := k.(string); ok {
				required[name] = true
			}
		}
	}
	for name, sub := range props {
		sub = strict(sub)
		if !required[name] {
			sub = nullable(sub)
		}
		props[name] = sub
	}
	// Strict output follows property order. If "base_fails" precedes
	// "kind", starting with {"kind":...} rules out a done result.
	var names []string
	kind, _ := props["kind"].(map[string]any)
	if enum, _ := kind["enum"].([]any); required["kind"] && len(enum) == 1 {
		delete(props, "kind")
		s["properties"] = struct {
			Kind   any            `json:"kind"`
			Fields map[string]any `json:",embed"`
		}{kind, props}
		names = append(names, "kind")
	}
	s["required"] = append(names, slices.Sorted(maps.Keys(props))...)
	s["additionalProperties"] = false
	return s
}

// nullable lets a schema node also be null.
func nullable(v any) any {
	s, ok := v.(map[string]any)
	if !ok {
		return v
	}
	switch t := s["type"].(type) {
	case string:
		if t != "null" {
			s["type"] = []any{t, "null"}
		}
	case []any:
		if !slices.Contains(t, any("null")) {
			s["type"] = append(t, "null")
		}
	default:
		return map[string]any{"anyOf": []any{s, map[string]any{"type": "null"}}}
	}
	if enum, ok := s["enum"].([]any); ok && !slices.Contains(enum, nil) {
		s["enum"] = append(enum, nil)
	}
	return s
}
