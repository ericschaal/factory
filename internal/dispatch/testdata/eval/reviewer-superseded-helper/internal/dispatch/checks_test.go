package dispatch

import (
	"slices"
	"testing"

	"github.com/ericschaal/factory/internal/github"
)

func TestCheckLabels(t *testing.T) {
	in := []github.Check{{Name: "go"}, {Name: "evals"}}
	if got := checkLabels(in); !slices.Equal(got, []string{"go", "evals"}) {
		t.Errorf("checkLabels() = %v", got)
	}
}

func TestFailedLabels(t *testing.T) {
	in := []github.Check{{Name: "go", Conclusion: "failure"}, {Name: "evals", Conclusion: "success"}}
	if got := failedLabels(in); !slices.Equal(got, []string{"go"}) {
		t.Errorf("failedLabels() = %v", got)
	}
}
