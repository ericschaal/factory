package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"

	"github.com/cli/go-gh/v2/pkg/api"

	"github.com/ericschaal/factory/internal/sh"
)

// isNotFound reports whether err is GitHub answering 404.
func isNotFound(err error) bool {
	var he *api.HTTPError
	return errors.As(err, &he) && he.StatusCode == http.StatusNotFound
}

// Only GitHub's plan limit means the feature is absent. Other 403s leave the rules unknown.
func planExcludesRules(err error) bool {
	he, ok := errors.AsType[*api.HTTPError](err)
	if !ok || he.StatusCode != http.StatusForbidden {
		return false
	}
	return he.Message == "Upgrade to GitHub Pro or make this repository public to enable this feature."
}

// Rules is what a branch accepts, read from repo settings, rulesets and
// classic branch protection together.
type Rules struct {
	MergeMethods   []string // in preference order: squash, merge, rebase
	RequiredChecks []string
	// Strict: a PR must be up to date with the branch before it merges.
	Strict     bool
	MergeQueue bool
}

// AllMethods is the order merge methods are listed in.
var AllMethods = []string{"squash", "merge", "rebase"}

// BranchRules reads the merge methods and required checks branch accepts.
//
// It calls the REST API through go-gh rather than gh api: a branch with no
// classic protection answers 404, which only a typed error tells apart from a
// real failure.
func (c *Client) BranchRules(ctx context.Context, branch string) (*Rules, error) {
	slug, err := c.Slug(ctx)
	if err != nil {
		return nil, err
	}
	opts := api.ClientOptions{Timeout: sh.Timeout} // bounded, as gh is by sh.Run
	if c.transport != nil {
		opts.Transport, opts.AuthToken = c.transport, "test"
	}
	rest, err := api.NewRESTClient(opts)
	if err != nil {
		return nil, err
	}
	get := func(path string, v any) error {
		return rest.DoWithContext(ctx, http.MethodGet, "repos/"+slug+path, nil, v)
	}

	var settings struct {
		Squash bool `json:"allow_squash_merge"`
		Merge  bool `json:"allow_merge_commit"`
		Rebase bool `json:"allow_rebase_merge"`
	}
	if err := get("", &settings); err != nil {
		return nil, err
	}
	acc := ruleSet{
		allowed: map[string]bool{"squash": settings.Squash, "merge": settings.Merge, "rebase": settings.Rebase},
		checks:  map[string]bool{},
	}

	var rules []rulesetRule
	if err := get("/rules/branches/"+url.PathEscape(branch), &rules); err != nil && !planExcludesRules(err) {
		return nil, err
	}
	for _, rule := range rules {
		if err := acc.applyRule(rule); err != nil {
			return nil, err
		}
	}

	// 404 means the branch has no classic protection.
	var p protection
	if err := get("/branches/"+url.PathEscape(branch)+"/protection", &p); err != nil {
		if !isNotFound(err) && !planExcludesRules(err) {
			return nil, err
		}
	}
	acc.applyProtection(p)
	return acc.rules(), nil
}

// rulesetRule is one rule of the rulesets that apply to a branch.
type rulesetRule struct {
	Type       string          `json:"type"`
	Parameters json.RawMessage `json:"parameters"`
}

// protection is a branch's classic protection.
type protection struct {
	Linear *struct {
		Enabled bool `json:"enabled"`
	} `json:"required_linear_history"`
	Status *struct {
		Strict   bool     `json:"strict"`
		Contexts []string `json:"contexts"`
		Checks   []struct {
			Context string `json:"context"`
		} `json:"checks"`
	} `json:"required_status_checks"`
}

// ruleSet gathers what a branch accepts from each place GitHub keeps it.
type ruleSet struct {
	allowed    map[string]bool // merge method → still allowed
	checks     map[string]bool // the required checks
	strict     bool
	mergeQueue bool
}

func decodeRuleParameters(rule rulesetRule, dst any) error {
	if len(rule.Parameters) == 0 {
		return nil
	}
	if err := json.Unmarshal(rule.Parameters, dst); err != nil {
		return fmt.Errorf("github: decode %s rule parameters: %w", rule.Type, err)
	}
	return nil
}

func (a *ruleSet) applyRule(rule rulesetRule) error {
	switch rule.Type {
	case "pull_request":
		var p struct {
			Allowed []string `json:"allowed_merge_methods"`
		}
		if err := decodeRuleParameters(rule, &p); err != nil {
			return err
		}
		if len(p.Allowed) == 0 {
			return nil
		}
		for m := range a.allowed {
			a.allowed[m] = a.allowed[m] && slices.Contains(p.Allowed, m)
		}
	case "required_linear_history":
		a.allowed["merge"] = false
	case "required_status_checks":
		var p struct {
			Strict bool `json:"strict_required_status_checks_policy"`
			Checks []struct {
				Context string `json:"context"`
			} `json:"required_status_checks"`
		}
		if err := decodeRuleParameters(rule, &p); err != nil {
			return err
		}
		a.strict = a.strict || p.Strict
		for _, ch := range p.Checks {
			a.checks[ch.Context] = true
		}
	case "merge_queue":
		a.mergeQueue = true
	}
	return nil
}

func (a *ruleSet) applyProtection(p protection) {
	if p.Linear != nil && p.Linear.Enabled {
		a.allowed["merge"] = false
	}
	if p.Status == nil {
		return
	}
	a.strict = a.strict || p.Status.Strict
	for _, ctx := range p.Status.Contexts {
		a.checks[ctx] = true
	}
	for _, ch := range p.Status.Checks {
		a.checks[ch.Context] = true
	}
}

func (a *ruleSet) rules() *Rules {
	r := &Rules{Strict: a.strict, MergeQueue: a.mergeQueue, RequiredChecks: slices.Sorted(maps.Keys(a.checks))}
	for _, m := range AllMethods {
		if a.allowed[m] {
			r.MergeMethods = append(r.MergeMethods, m)
		}
	}
	return r
}
