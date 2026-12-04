package pipeline

import (
	"context"
	"errors"
	"fmt"
	"maps"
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
		"api down":              {code: 1, stderr: "failed to connect to the docker API at unix:///x.sock; check if the path is correct and if the daemon is running", want: true},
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

func TestStepInfraFailure(t *testing.T) {
	for name, c := range map[string]struct {
		code    int
		answers bool
		want    bool
	}{
		"docker's own exit":             {code: 125, answers: true, want: true},
		"daemon gone":                   {code: 1, want: true},
		"step failed, imitating docker": {code: 1, answers: true},
		"step timed out":                {code: 137, answers: true},
		"build failed in a RUN":         {code: 1, answers: true},
	} {
		t.Run(name, func(t *testing.T) {
			if got := StepInfraFailure(c.code, c.answers); got != c.want {
				t.Errorf("StepInfraFailure(%d, %v) = %v", c.code, c.answers, got)
			}
		})
	}
}

func TestInfraQuestion(t *testing.T) {
	for name, c := range map[string]struct {
		n   int
		ask bool
	}{
		"first":        {n: 1},
		"one before":   {n: MaxInfra - 1},
		"at the cap":   {n: MaxInfra, ask: true},
		"past the cap": {n: MaxInfra + 3, ask: true},
	} {
		t.Run(name, func(t *testing.T) {
			q := InfraQuestion(c.n, "exit 125")
			if (q != nil) != c.ask {
				t.Fatalf("InfraQuestion(%d) = %+v, want a question %v", c.n, q, c.ask)
			}
			if q != nil && !strings.Contains(q.Ask, "exit 125") {
				t.Errorf("the question does not say why: %s", q.Ask)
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

func TestNoCommitsHead(t *testing.T) {
	base, behind := strings.Repeat("ab", 20), strings.Repeat("cd", 20)
	for name, c := range map[string]struct {
		at   string
		want string
		err  bool
	}{
		"at the base":     {at: base, want: base},
		"moved back":      {at: behind, err: true},
		"reported empty":  {at: "", err: true},
		"reported a name": {at: "HEAD", err: true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := NoCommitsHead("bead/x", base, c.at)
			if got != c.want || (err != nil) != c.err {
				t.Errorf("NoCommitsHead(%q) = %q, %v", c.at, got, err)
			}
		})
	}
}

func TestRetryHarvest(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		want bool
	}{
		"docker failed":        {err: fmt.Errorf("bundle step: %w: exit 125", ErrInfra), want: true},
		"dispatcher stopping":  {err: fmt.Errorf("fetch: %w", context.Canceled), want: true},
		"dispatcher deadline":  {err: fmt.Errorf("fetch: %w", context.DeadlineExceeded), want: true},
		"branch deleted":       {err: errors.New("bundling t-1's work: exit status 128: fatal: bad revision")},
		"bundle step exit 128": {err: errors.New("bundle step: exit status 128")},
		"failed fsck":          {err: errors.New("fetching t-1's work: fatal: fsck error in packed object")},
		"over MaxFile":         {err: errors.New("bundle step: output over 1073741824 bytes")},
		"step deadline":        {err: errors.New("bundle step: exit status 137")},
		"moved back":           {err: errors.New("branch bead/x is at cdcd…, which has nothing past abab…")},
	} {
		t.Run(name, func(t *testing.T) {
			if got := RetryHarvest(c.err); got != c.want {
				t.Errorf("RetryHarvest(%v) = %v, want %v", c.err, got, c.want)
			}
		})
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

func TestUnregisteredWorkspaces(t *testing.T) {
	const home = "/h"
	registered := []string{"factory.", "my.app."}
	for name, c := range map[string]struct {
		ids, want []string
		others    map[string]string // ids with a label other than home's: "" for none
	}{
		"a registered repo's are kept": {ids: []string{"factory.bead.f-1", "factory.review.f-1", "factory.refine", "my.app.bead.m-2.1"}},
		"a gone repo's are named":      {ids: []string{"old.bead.o-1", "old.review.o-1.3", "old.probe.claude", "old.refine"}, want: []string{"old.bead.o-1", "old.probe.claude", "old.refine", "old.review.o-1.3"}},
		"a gone repo with dots":        {ids: []string{"my.bead.m-1"}, want: []string{"my.bead.m-1"}},
		"a gone repo named like a kind": {ids: []string{"bead.bead.b-1", "factory.x.refine"},
			want: []string{"bead.bead.b-1", "factory.x.refine"}},
		"not a workspace": {ids: []string{"r1", "itest-abc", "old.bead.", "old.review", ".refine", "refine", "old.cache", ""}},
		"mixed":           {ids: []string{"factory.bead.f-1", "r1", "old.refine"}, want: []string{"old.refine"}},
		"another home's":  {others: map[string]string{"old.bead.o-1": "/other", "old.refine": "/h/sub"}},
		"no label":        {others: map[string]string{"old.bead.o-1": "", "old.refine": ""}},
		"mine among others": {ids: []string{"old.bead.o-2"}, others: map[string]string{"old.bead.o-1": "/other", "old.refine": ""},
			want: []string{"old.bead.o-2"}},
	} {
		t.Run(name, func(t *testing.T) {
			homes := map[string]string{}
			for _, id := range c.ids {
				homes[id] = home
			}
			maps.Copy(homes, c.others)
			if got := UnregisteredWorkspaces(homes, home, registered); !slices.Equal(got, c.want) {
				t.Errorf("UnregisteredWorkspaces(%v) = %v, want %v", homes, got, c.want)
			}
		})
	}
}

func TestOwnWorkspaces(t *testing.T) {
	homes := map[string]string{"r.bead.b": "/h", "r.refine": "/h", "s.bead.c": "/h", "r.bead.d": "/other", "r.bead.e": ""}
	for name, c := range map[string]struct {
		home, prefix string
		want         []string
	}{
		"its own, sorted":   {home: "/h", want: []string{"r.bead.b", "r.refine", "s.bead.c"}},
		"by prefix":         {home: "/h", prefix: "r.bead.", want: []string{"r.bead.b"}},
		"another home's":    {home: "/other", want: []string{"r.bead.d"}},
		"no home owns none": {home: ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := OwnWorkspaces(homes, c.home, c.prefix); !slices.Equal(got, c.want) {
				t.Errorf("OwnWorkspaces(%q, %q) = %v, want %v", c.home, c.prefix, got, c.want)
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
