package agent

import (
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/container"
)

// A container run with Review starts with the provider's built-in review of
// that commit; a resume does not.
func TestReviewFirst(t *testing.T) {
	args := map[string]func(Spec) ([]string, error){
		"claude": func(s Spec) ([]string, error) { return (&Claude{}).ContainerArgs(s, testName) },
		"codex":  func(s Spec) ([]string, error) { return (&Codex{}).ContainerArgs(s, testName) },
		"agy":    func(s Spec) ([]string, error) { return (&Agy{}).ContainerArgs(s, testName, "go") },
	}
	review := map[string]string{
		"claude": "/code-review high abc123",
		"codex":  "'review' '--ephemeral' '--base' 'abc123' '-o' '" + container.ReviewReport + "'",
		"agy":    "-p=/review-agent Review the changes from commit abc123 to HEAD",
	}
	for provider, build := range args {
		for _, resume := range []bool{false, true} {
			name := provider + "/new"
			if resume {
				name = provider + "/resume"
			}
			t.Run(name, func(t *testing.T) {
				s := Spec{Model: "m", Prompt: "/work/.factory/brief.md", SessionID: "s1", Resume: resume, Review: "abc123", Container: testContainer()}
				got, err := build(s)
				if err != nil {
					t.Fatal(err)
				}
				line := strings.Join(got, " ")
				if has := strings.Contains(line, review[provider]); has == resume {
					t.Errorf("review in the command: %v, want %v\n%q", has, !resume, got)
				}
				if has := slices.Contains(got, container.ReviewReport) || strings.Contains(line, "f="+"'"+container.ReviewReport+"'"); has == resume {
					t.Errorf("waits for the report: %v, want %v\n%q", has, !resume, got)
				}
			})
		}
	}
}
