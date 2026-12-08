package pipeline

import (
	"slices"
	"strings"
	"testing"
)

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
