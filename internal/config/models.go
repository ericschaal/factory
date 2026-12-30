package config

import (
	"fmt"
	"iter"

	"github.com/ericschaal/factory/internal/agentrun"
)

// Models maps roles to pinned model ids, <provider>:<model> such as
// "claude:claude-opus-5-5"; the provider picks the agent backend.
type Models struct {
	Backend           string    `toml:"backend"`
	Plan              ModelList `toml:"plan"`
	Implement         ModelList `toml:"implement"`
	ImplementAdvanced ModelList `toml:"implement_advanced"`
	Review            ModelList `toml:"review"`
	Helper            ModelList `toml:"helper"`
	// Refine, Audit and Retro take plan's list when the config leaves them
	// out (planFollowers).
	Refine ModelList `toml:"refine"`
	Audit  ModelList `toml:"audit"`
	Retro  ModelList `toml:"retro"`
}

// roles are the models keys with their field, for the defaults and the checks.
func (m *Models) roles() []struct {
	key  string
	list *ModelList
} {
	return []struct {
		key  string
		list *ModelList
	}{
		{"plan", &m.Plan}, {"implement", &m.Implement}, {"implement_advanced", &m.ImplementAdvanced},
		{"review", &m.Review}, {"helper", &m.Helper},
		{"refine", &m.Refine}, {"audit", &m.Audit}, {"retro", &m.Retro},
	}
}

// planFollowers fills each of refine, audit and retro the config left out
// with plan's list.
func (m *Models) planFollowers() {
	for _, l := range []*ModelList{&m.Refine, &m.Audit, &m.Retro} {
		if *l == nil {
			*l = m.Plan
		}
	}
}

// Roles yields each models key with its pinned ids.
func (m *Models) Roles() iter.Seq2[string, ModelList] {
	return func(yield func(string, ModelList) bool) {
		for _, r := range m.roles() {
			if !yield(r.key, *r.list) {
				return
			}
		}
	}
}

// Uses reports whether a role's list names a model of provider.
func (m *Models) Uses(provider string) bool {
	for _, r := range m.roles() {
		for _, id := range *r.list {
			if p, _ := agentrun.Split(id); p == provider {
				return true
			}
		}
	}
	return false
}

// check rejects a backend other than claude and a model with no provider.
func (m *Models) check() error {
	if m.Backend != "claude" {
		return fmt.Errorf("models.backend: %q is not supported; the provider now comes from each model's prefix, so use \"claude\" or drop the key", m.Backend)
	}
	for _, r := range m.roles() {
		if len(*r.list) == 0 {
			return fmt.Errorf("models.%s: no model", r.key)
		}
		for _, id := range *r.list {
			if err := agentrun.CheckModel(id); err != nil {
				return fmt.Errorf("models.%s: %w", r.key, err)
			}
		}
	}
	return nil
}

// ModelList decodes from a single string or a list of strings.
type ModelList []string

// UnmarshalTOML accepts "claude:claude-opus-5-5" or a list of such ids.
func (m *ModelList) UnmarshalTOML(v any) error {
	switch x := v.(type) {
	case string:
		*m = ModelList{x}
	case []any:
		out := ModelList{}
		for _, e := range x {
			s, ok := e.(string)
			if !ok {
				return fmt.Errorf("want model ids, got %T", e)
			}
			out = append(out, s)
		}
		*m = out
	default:
		return fmt.Errorf("want a model id or a list of them, got %T", v)
	}
	return nil
}

// First is the model of a role that runs one model (plan, helper).
func (m ModelList) First() string {
	if len(m) == 0 {
		return ""
	}
	return m[0]
}

// The Claude models the factory names, as <provider>:<model id>.
const (
	Opus   = "claude:claude-opus-5-5"
	Fable  = "claude:claude-fable-5-2"
	Sonnet = "claude:claude-sonnet-5-5"
	Haiku  = "claude:claude-haiku-5-5"
)

// DefaultModels are the models of a config with no [models] table.
func DefaultModels() Models {
	m := baseModels()
	m.planFollowers()
	return m
}

// baseModels are the defaults a config is read over: without the keys that
// follow plan, so they follow the config's plan.
func baseModels() Models {
	return Models{
		Backend:           "claude",
		Plan:              ModelList{Opus},
		Implement:         ModelList{Opus},
		ImplementAdvanced: ModelList{Fable},
		Review:            ModelList{Opus + "@high"},
		Helper:            ModelList{Haiku},
	}
}
