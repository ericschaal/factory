package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/dispatch"
	"github.com/ericschaal/factory/internal/github"
)

// rulesGitHub answers DefaultBranch with main and BranchRules with err;
// nothing else is called.
type rulesGitHub struct {
	dispatch.GitHub
	err error
}

func (rulesGitHub) DefaultBranch(context.Context) (string, error) { return "main", nil }

func (g rulesGitHub) BranchRules(context.Context, string) (*github.Rules, error) {
	if g.err != nil {
		return nil, g.err
	}
	return &github.Rules{}, nil
}

func TestLoadRulesWarnsWhenUnreadable(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"read", nil, ""},
		{"unreadable", errors.New("HTTP 404"), "app: could not read branch rules, shown as strict: HTTP 404\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := testRepo(&dispatch.Repo{Name: "app", GH: rulesGitHub{err: c.err}}, &config.Repo{})
			var w strings.Builder
			loadRules(context.Background(), []*dispatch.Repo{r}, &w)
			if w.String() != c.want {
				t.Errorf("warning %q, want %q", w.String(), c.want)
			}
		})
	}
}
