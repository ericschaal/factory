package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ericschaal/factory/internal/sh"
	"gopkg.in/yaml.v3"
)

// Agy runs Antigravity's CLI headless: agy -p. agy has no allow lists, and
// its sandbox refuses the commits a worktree makes in the main repo's .git,
// so a run proceeds on every tool call and the factory's PreToolUse hook
// (factory hook pretool, in agy's global hooks file) judges each call
// against the run's Policy.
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

// alwaysProceed turns agy's own permission checks off for one run: the hook
// is the guard.
const alwaysProceed = `{"toolPermission":"always-proceed"}`

// Args builds the command line for a spec and its prompt. agy runs commands
// in the first workspace path in sorted order, so the run's directory is the
// only one. agy -p takes the next argument as its prompt, so the prompt is
// attached to it.
func (a *Agy) Args(s Spec, prompt string) []string {
	args := []string{"--output-format", "stream-json", "--model", s.Model, "--add-dir", s.Dir, "--settings", alwaysProceed}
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
func agyPrompt(s Spec) (string, error) {
	p := s.Prompt
	if s.Skill != "" {
		dir := filepath.Join(s.PluginDir, "skills", s.Skill)
		b, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
		if err != nil {
			return "", fmt.Errorf("skill %s: %w", s.Skill, err)
		}
		p = "Base directory for this skill: " + dir + "\n\n" + strings.TrimSpace(stripFrontmatter(string(b)))
		others, err := otherSkills(s.PluginDir, s.Skill)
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
// name, description and SKILL.md path, or returns "" when there are none.
func otherSkills(pluginDir, skip string) (string, error) {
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
		lines = append(lines, fmt.Sprintf("- %s (%s): %s", fm.Name, path, strings.Join(strings.Fields(fm.Description), " ")))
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

// setup makes sure the hook is in agy's hooks file before every run, since
// the run proceeds unguarded without it, and writes the run's policy,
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
	bin := a.Factory
	if bin == "" {
		var err error
		if bin, err = os.Executable(); err != nil {
			return nil, err
		}
	}
	b, err := json.MarshalIndent(PolicyFor(s, file, hooks), "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(file, b, 0o644); err != nil {
		return nil, err
	}
	return []string{PolicyEnv + "=" + file, BinEnv + "=" + bin}, nil
}

// Start launches the run. agy picks a new run's conversation id; the result
// reads it from the log.
func (a *Agy) Start(ctx context.Context, s Spec) (Run, error) {
	if !s.Resume {
		s.SessionID = ""
	}
	prompt, err := agyPrompt(s)
	if err != nil {
		return nil, err
	}
	env, err := a.setup(s, policyPath(s.LogPath))
	if err != nil {
		return nil, err
	}
	return start(a.bin(), a.Args(s, prompt), s, env, func(path string, r *Result, now time.Time) {
		a.parse(path, r, now, s.Model)
	})
}

// Parse reads a run's log.
func (a *Agy) Parse(logPath string, now time.Time) Result {
	var r Result
	a.parse(logPath, &r, now, "")
	return r
}

// parse reads a run's log and, when the run failed, agy's quota for the
// model (the log's own when model is "").
func (a *Agy) parse(path string, r *Result, now time.Time, model string) {
	if f, err := os.Open(path); err == nil {
		ParseAgyLog(f, r, now)
		f.Close()
	}
	if r.ExitCode == 0 && !r.IsError && (r.Text != "" || r.Structured != nil) {
		return
	}
	if model == "" {
		model = r.Model
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, a.bin(), "usage", "--json")
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.Output()
	if err != nil {
		return
	}
	if limit, reset, line := UsageLimit(out, model); limit {
		r.Limit, r.LimitReset, r.LimitLine = true, reset, line
	}
}

// agyLine is a stream-json line of agy: the init line, a step, or the
// result.
type agyLine struct {
	Event          string `json:"event"`
	ConversationID string `json:"conversation_id"`
	Init           *struct {
		Model string `json:"model"`
	} `json:"init"`
	Result *struct {
		ConversationID string          `json:"conversation_id"`
		Status         string          `json:"status"` // "SUCCESS" or "ERROR"
		Response       string          `json:"response"`
		Error          string          `json:"error"`
		Structured     json.RawMessage `json:"structured_output"`
	} `json:"result"`
}

// ParseAgyLog reads an agy stream-json log and fills in the result fields.
// A resumed turn appends to the log, so only the last turn counts.
func ParseAgyLog(in io.Reader, r *Result, now time.Time) {
	var last *agyLine
	var plain []string // non-JSON lines (stderr)
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		ln := sc.Bytes()
		var l agyLine
		if len(ln) > 0 && ln[0] == '{' && json.Unmarshal(ln, &l) == nil {
			switch {
			case l.Event == "init":
				last, plain = nil, nil
				r.SessionID = l.ConversationID
				if l.Init != nil && l.Init.Model != "" {
					r.Model = l.Init.Model
				}
			case l.Event == "result" && l.Result != nil:
				last = &l
			}
			continue
		}
		if s := strings.TrimSpace(string(ln)); s != "" {
			plain = append(plain, s)
			if len(plain) > 20 {
				plain = plain[1:]
			}
		}
	}
	candidates := plain
	r.Structured = nil
	if last != nil {
		res := last.Result
		if res.ConversationID != "" {
			r.SessionID = res.ConversationID
		}
		r.IsError = res.Status != "SUCCESS"
		r.Text = res.Response
		if r.Text == "" {
			r.Text = res.Error
		}
		if len(res.Structured) > 0 && string(res.Structured) != "null" {
			r.Structured = res.Structured
		}
		candidates = append(candidates, res.Error)
		if r.IsError && strings.Contains(res.Error, "conversation") && strings.Contains(res.Error, "not found") {
			r.ResumeFailed = true
		}
	}
	for _, c := range candidates {
		if IsLimit(c) {
			r.Limit, r.LimitLine = true, c
			r.LimitReset = LimitReset(c, now)
		}
	}
}

// agyUsage is agy usage --json: each quota group, the models in it, and
// its buckets (a weekly and a 5-hour share).
type agyUsage struct {
	Command struct {
		Data struct {
			Groups []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Buckets     []struct {
					Name string `json:"name"`
					// A bucket without it counts as used up, so a 0 left out
					// of the JSON still stops runs.
					Remaining *float64 `json:"remaining_fraction"`
					ResetTime string   `json:"reset_time"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

// UsageLimit reads agy usage --json: whether a quota of model's group is
// used up, when it resets (the latest reset of the used-up quotas, zero if
// agy does not say), and a line saying which. A model no group names has
// no limit: a failure it cannot tie to a quota counts as a failure.
func UsageLimit(raw []byte, model string) (bool, time.Time, string) {
	var u agyUsage
	if json.Unmarshal(raw, &u) != nil {
		return false, time.Time{}, ""
	}
	groups := u.Command.Data.Groups
	var mine []int
	for i, g := range groups {
		_, list, _ := strings.Cut(g.Description, ":")
		for _, name := range strings.Split(list, ",") {
			id := strings.NewReplacer(" ", "-", ".", "-").Replace(strings.ToLower(strings.TrimSpace(name)))
			if id != "" && model != "" && (model == id || strings.HasPrefix(model, id+"-")) {
				mine = append(mine, i)
				break
			}
		}
	}
	if len(mine) == 0 {
		return false, time.Time{}, ""
	}
	var (
		limit bool
		reset time.Time
		lines []string
	)
	for _, i := range mine {
		g := groups[i]
		for _, b := range g.Buckets {
			if b.Remaining != nil && *b.Remaining > 0 {
				continue
			}
			limit = true
			line := fmt.Sprintf("agy usage: %s, %s: 0%%", g.Name, b.Name)
			if t, err := time.Parse(time.RFC3339, b.ResetTime); err == nil && t.Unix() > 0 {
				line += ", resets " + t.Format(time.RFC3339)
				if t.After(reset) {
					reset = t
				}
			}
			lines = append(lines, line)
		}
	}
	return limit, reset, strings.Join(lines, "; ")
}

// Probe reads agy's quotas for model; it costs no tokens.
func (a *Agy) Probe(ctx context.Context, model string) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, a.bin(), "usage", "--json")
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.Output()
	if err != nil {
		return Result{}, &sh.Error{Cmd: "agy usage --json", Err: err}
	}
	var r Result
	r.Limit, r.LimitReset, r.LimitLine = UsageLimit(out, model)
	return r, nil
}

// Ask runs a one-shot prompt under a confined policy with no tools.
func (a *Agy) Ask(ctx context.Context, dir, model, prompt string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	tmp, err := os.MkdirTemp("", "factory-agy-ask-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	s := Spec{Dir: dir, Model: model, Prompt: prompt, Confined: true}
	env, err := a.setup(s, filepath.Join(tmp, "ask.policy.json"))
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, a.bin(), a.Args(s, prompt)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	cmd.WaitDelay = 5 * time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var r Result
	ParseAgyLog(bytes.NewReader(out), &r, time.Now())
	if err != nil || r.IsError {
		return "", &sh.Error{Cmd: "agy -p (helper)", Err: fmt.Errorf("%v %s", err, r.Text), Stderr: stderr.String()}
	}
	return strings.TrimSpace(r.Text), nil
}
