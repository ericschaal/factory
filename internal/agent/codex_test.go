package agent

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/container"
)

func TestCodexArgs(t *testing.T) {
	c := &Codex{}
	s := Spec{Dir: "/w/wt", Model: "gpt-5.5-codex", AddDirs: []string{"/w/repo", "/w/wts"}, Confined: true, SessionID: "t1"}
	head := []string{"exec", "--json", "-m", "gpt-5.5-codex", "--ignore-user-config", "--skip-git-repo-check",
		"-s", "read-only", "-c", `approval_policy="never"`, "-c", `web_search="disabled"`, "-c", "allow_login_shell=false", "--add-dir", "/w/repo", "--add-dir", "/w/wts", "-C", "/w/wt"}
	cases := []struct {
		name   string
		resume bool
		schema string
		want   []string
	}{
		{"new", false, "", slices.Concat(head, []string{"--", "-go"})},
		{"typed", false, "/runs/r1.schema.json", slices.Concat(head, []string{"--output-schema", "/runs/r1.schema.json", "--", "-go"})},
		{"resume", true, "", slices.Concat(head, []string{"resume", "t1", "--", "-go"})},
	}
	for _, c2 := range cases {
		t.Run(c2.name, func(t *testing.T) {
			s := s
			s.Resume = c2.resume
			if got := c.Args(s, "-go", c2.schema); !slices.Equal(got, c2.want) {
				t.Fatalf("Args =\n%q\nwant\n%q", got, c2.want)
			}
		})
	}
}

func TestCodexEffort(t *testing.T) {
	want := []string{"-c", `model_reasoning_effort="high"`}
	s := Spec{Dir: "/w/wt", Model: "gpt-6.2-sol", Effort: "high"}
	for name, args := range map[string][]string{
		"host":      (&Codex{}).Args(s, "go", ""),
		"container": codexCmd(s, "go", ""),
	} {
		t.Run(name, func(t *testing.T) {
			i := slices.Index(args, want[1])
			if i < 1 || args[i-1] != want[0] {
				t.Errorf("want %q in %q", want, args)
			}
		})
	}
	if args := (&Codex{}).Args(Spec{Model: "gpt-6.2-sol"}, "go", ""); slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "model_reasoning_effort") }) {
		t.Errorf("no effort asked, but got %q", args)
	}
}

// A review run starts Codex twice, for its built-in review and for the
// skill, and neither gets the account's plugins and apps.
func TestCodexReviewRunCommands(t *testing.T) {
	args := codexCmd(Spec{Model: "m", Review: "abc123"}, "go", "")
	codex := []string{"codex", "exec", "--json", "-m", "m", "--dangerously-bypass-approvals-and-sandbox", "--skip-git-repo-check", "-C", container.RepoDir,
		"--disable", "plugins", "--disable", "apps", "-c", "allow_login_shell=false"}
	want := slices.Concat(codex, []string{"review", "--base", "abc123", "-o", container.ReviewDraft}, codex, []string{"--", "go"})
	i := slices.Index(args, "codex")
	if i < 0 || !slices.Equal(args[i:], want) {
		t.Errorf("got\n  %q\nwant it to end in\n  %q", args, want)
	}
}

// fakeCodex writes a codex that prints its environment's policy on stderr,
// checks that its stdin is at its end at once, and replays the
// fixture named by FAKE_CODEX (typed.jsonl by default), exiting 1 for a
// failed one.
func fakeCodex(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("testdata", "codex"))
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "codex")
	script := `#!/bin/sh
echo "env [$FACTORY_POLICY]" >&2
if [ -t 0 ] || [ -n "$(cat)" ]; then echo "stdin is open" >&2; fi
echo "args $*" >&2
f=${FAKE_CODEX:-typed.jsonl}
cat '` + dir + `'/$f
case $f in limit*|not-found*) exit 1;; esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

// Start writes a confined run's strict schema next to its log, sets no hook
// and writes no policy, and closes the run's stdin.
func TestCodexStart(t *testing.T) {
	dir := t.TempDir()
	c := &Codex{Bin: fakeCodex(t)}
	s := Spec{Dir: dir, Model: "gpt-5.5-codex", Prompt: "go", SessionID: "ignored", Confined: true, Tools: []string{"Read", "Bash"},
		AllowedTools: []string{"Read", "Bash(git log:*)"}, DisallowedTools: []string{"Bash(git push:*)"},
		JSONSchema: `{"type":"object","properties":{"word":{"type":"string"},"note":{"type":"string"}},"required":["word"]}`,
		LogPath:    filepath.Join(dir, "runs", "r1.log"), PIDPath: filepath.Join(dir, "r1.pid")}
	// The test's own stdin has input: the run must not see it.
	in, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString("input"); err != nil {
		t.Fatal(err)
	}
	w.Close()
	stdin := os.Stdin
	os.Stdin = in
	t.Cleanup(func() { os.Stdin = stdin; in.Close() })
	run, err := c.Start(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	res := run.Wait()
	if res.SessionID != "01a255a3-7421-7d50-817c-28ace3939554" || string(res.Structured) != `{"word":"smoke"}` || res.IsError || res.Err != nil {
		t.Fatalf("result %+v (structured %s)", res, res.Structured)
	}
	schemaFile := filepath.Join(dir, "runs", "r1.schema.json")
	log, _ := os.ReadFile(s.LogPath)
	if !strings.Contains(string(log), "env []") {
		t.Fatalf("the run's environment names a policy:\n%s", log)
	}
	if _, err := os.Stat(filepath.Join(dir, "runs", "r1.policy.json")); !os.IsNotExist(err) {
		t.Fatalf("the run has a policy file: %v", err)
	}
	if strings.Contains(string(log), "stdin is open") {
		t.Fatalf("the run's stdin is open:\n%s", log)
	}
	if !strings.Contains(string(log), "--output-schema "+schemaFile+" -- go") || strings.Contains(string(log), " resume ") {
		t.Fatalf("args:\n%s", log)
	}
	b, err := os.ReadFile(schemaFile)
	if want := `{"additionalProperties":false,"properties":{"note":{"type":["string","null"]},"word":{"type":"string"}},"required":["note","word"],"type":"object"}`; err != nil || string(b) != want {
		t.Fatalf("schema file %s, %v; want %s", b, err, want)
	}
}

// A run that is not confined and has no container is refused, and runs
// nothing.
func TestCodexStartRefusesUncontained(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "codex")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ntouch \"$0.ran\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	c := &Codex{Bin: bin}
	_, err := c.Start(t.Context(), Spec{Dir: dir, Model: "m", Prompt: "go", LogPath: filepath.Join(dir, "a.log")})
	if !errors.Is(err, errUncontained) {
		t.Errorf("Start = %v, want errUncontained", err)
	}
	if _, err := os.Stat(bin + ".ran"); err == nil {
		t.Error("codex ran")
	}
}

func TestCodexAsk(t *testing.T) {
	dir := t.TempDir()
	c := &Codex{Bin: fakeCodex(t)}
	if got, err := c.Ask(t.Context(), Query{Dir: dir, Model: "gpt-5.5-codex", Prompt: "hi", JSONSchema: `{"type":"object"}`}); err != nil || got != `{"word":"smoke"}` {
		t.Fatalf("Ask with a schema = %q, %v", got, err)
	}
	t.Setenv("FAKE_CODEX", "refused.jsonl")
	var meter agentrun.Result
	_, err := c.Ask(t.Context(), Query{Dir: dir, Model: "m", Prompt: "hi", JSONSchema: `{"type":"object"}`, Meter: &meter})
	if err == nil || meter.Usage.Tokens() != 360 || meter.Text != "" || meter.Structured != nil {
		t.Fatalf("invalid structured answer: meter %+v, error %v", meter, err)
	}
	if got, err := c.Ask(t.Context(), Query{Dir: dir, Model: "gpt-5.5-codex", Prompt: "hi"}); err != nil || got != "done" {
		t.Fatalf("Ask = %q, %v", got, err)
	}
	t.Setenv("FAKE_CODEX", "limit.jsonl")
	got, err := c.Ask(t.Context(), Query{Dir: dir, Model: "gpt-5.5-codex", Prompt: "hi"})
	if _, exited := errors.AsType[*exec.ExitError](err); !exited || !strings.Contains(err.Error(), "usage limit") {
		t.Fatalf("Ask = %q, %v", got, err)
	}
}

// Ask's run reads freely in Codex's read-only sandbox, with no hook.
func TestCodexAskReadsInTheSandbox(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "codex")
	args := filepath.Join(dir, "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + args + "'\necho '{\"type\":\"turn.started\"}'\necho '{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"ok\"}}'\necho '{\"type\":\"turn.completed\"}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	q := Query{Dir: dir, Model: "m", Effort: "low", Prompt: "hi"}
	if got, err := (&Codex{Bin: bin}).Ask(t.Context(), q); err != nil || got != "ok" {
		t.Fatalf("Ask = %q, %v", got, err)
	}
	b, err := os.ReadFile(args)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(string(b)), "\n")
	if !slices.Equal(got, (&Codex{}).Args(q.spec(), "hi", "")) || !slices.Contains(got, "--ephemeral") || !slices.Contains(got, `model_reasoning_effort="low"`) {
		t.Fatalf("Ask's args %q", got)
	}
	for _, a := range got {
		if strings.Contains(a, "hook") {
			t.Fatalf("Ask's run has a hook: %q", got)
		}
	}
}

func TestCodexProbe(t *testing.T) {
	c := &Codex{Bin: fakeCodex(t)}
	s := Spec{Model: "gpt-5.5-codex"}
	if err := c.Probe(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_CODEX", "limit.jsonl")
	err := c.Probe(t.Context(), s)
	if _, ok := errors.AsType[*agentrun.LimitError](err); !ok {
		t.Fatalf("Probe at the limit = %v", err)
	}
	t.Setenv("FAKE_CODEX", "not-found.jsonl")
	if err := c.Probe(t.Context(), s); err == nil {
		t.Fatal("a failed probe reported no error")
	}
	if ProbeContained("codex") {
		t.Fatal("codex's probe asks in a container")
	}
}
