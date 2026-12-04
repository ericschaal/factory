package pipeline

import (
	"slices"
	"strings"
	"testing"
)

func TestInfraExit(t *testing.T) {
	for name, c := range map[string]struct {
		code   int
		result bool
		want   bool
	}{
		"docker failed":           {code: 125, want: true},
		"docker failed, a result": {code: 125, result: true},
		"agent crashed":           {code: 1},
		"killed":                  {code: 137},
		"ok":                      {code: 0, result: true},
	} {
		t.Run(name, func(t *testing.T) {
			if got := InfraExit(c.code, c.result); got != c.want {
				t.Errorf("InfraExit(%d, %v) = %v", c.code, c.result, got)
			}
		})
	}
}

func TestInfraFailure(t *testing.T) {
	for name, c := range map[string]struct {
		code   int
		stderr string
		want   bool
	}{
		"docker run's own exit": {code: 125, stderr: "docker: invalid reference format", want: true},
		"daemon down":           {code: 1, stderr: "Cannot connect to the Docker daemon at unix:///x.sock. Is the docker daemon running?", want: true},
		"image gone":            {code: 1, stderr: "Error response from daemon: No such image: factory-x", want: true},
		"volume gone":           {code: 1, stderr: "Error: No such volume: run-x", want: true},
		"step failed":           {code: 1, stderr: "fatal: not a git repository"},
		"step timed out":        {code: 137},
		"no commits":            {code: 3},
	} {
		t.Run(name, func(t *testing.T) {
			if got := InfraFailure(c.code, c.stderr); got != c.want {
				t.Errorf("InfraFailure(%d, %q) = %v", c.code, c.stderr, got)
			}
		})
	}
}

func TestDecideReuse(t *testing.T) {
	for name, c := range map[string]struct {
		f    WorkspaceFacts
		want Reuse
	}{
		"none":                     {f: WorkspaceFacts{}, want: ReuseNew},
		"no remote branch":         {f: WorkspaceFacts{Exists: true}, want: ReuseKeep},
		"has origin's commits":     {f: WorkspaceFacts{Exists: true, RemoteHas: true, RemoteIn: true}, want: ReuseKeep},
		"behind, clean":            {f: WorkspaceFacts{Exists: true, RemoteHas: true, HeadIn: true, Clean: true}, want: ReuseForward},
		"behind, uncommitted work": {f: WorkspaceFacts{Exists: true, RemoteHas: true, HeadIn: true}, want: ReuseRefuse},
		"diverged":                 {f: WorkspaceFacts{Exists: true, RemoteHas: true, Clean: true}, want: ReuseRefuse},
	} {
		t.Run(name, func(t *testing.T) {
			if got := DecideReuse(c.f); got != c.want {
				t.Errorf("DecideReuse(%+v) = %d, want %d", c.f, got, c.want)
			}
		})
	}
	if r := (WorkspaceFacts{HeadIn: true}).Refusal("b"); !strings.Contains(r, "uncommitted") {
		t.Errorf("refusal for uncommitted work: %s", r)
	}
	if r := (WorkspaceFacts{}).Refusal("b"); !strings.Contains(r, "diverged") {
		t.Errorf("refusal for a diverged branch: %s", r)
	}
}

func TestLeftoverWorkspaces(t *testing.T) {
	status := map[string]string{"c": "closed", "o": "open", "p": "in_progress", "b": "blocked"}
	for name, c := range map[string]struct {
		beads, want []string
	}{
		"closed goes":           {beads: []string{"c"}, want: []string{"c"}},
		"open, at work or held": {beads: []string{"o", "p", "b"}},
		"unread is kept":        {beads: []string{"x"}},
		"mixed":                 {beads: []string{"o", "c", "x"}, want: []string{"c"}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := LeftoverWorkspaces(c.beads, status); !slices.Equal(got, c.want) {
				t.Errorf("LeftoverWorkspaces(%v) = %v, want %v", c.beads, got, c.want)
			}
		})
	}
}

func TestGuardWorkflows(t *testing.T) {
	for name, c := range map[string]struct {
		touched, labels, want []string
	}{
		"no workflows":       {touched: []string{"a.go", "docs/github.md"}},
		"a workflow":         {touched: []string{"a.go", ".github/workflows/ci.yml"}, want: []string{".github/workflows/ci.yml"}},
		"codeowners":         {touched: []string{".github/CODEOWNERS"}, want: []string{".github/CODEOWNERS"}},
		"a file named so":    {touched: []string{".github"}, want: []string{".github"}},
		"a lookalike folder": {touched: []string{".githubx/a", "x/.github/a"}},
		"allowed":            {touched: []string{".github/workflows/ci.yml"}, labels: []string{"stage:implement", AllowWorkflows}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := GuardWorkflows(c.touched, c.labels); !slices.Equal(got, c.want) {
				t.Errorf("GuardWorkflows = %v, want %v", got, c.want)
			}
		})
	}
	q := WorkflowQuestion([]string{"1", "2", "3", "4", "5", "6", "7"})
	if !strings.Contains(q.Ask, "and 2 more") || len(q.Options) != 2 || q.Pick != "A" {
		t.Errorf("question %+v", q)
	}
}
