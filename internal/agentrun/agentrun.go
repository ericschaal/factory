// Package agentrun holds what the dispatcher's decisions need to know about an
// agent run without starting one: pinned model ids, how a run ended, what it
// used and the usage limits that stop it. Package agent starts the runs.
package agentrun

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Split reads a pinned model id, <provider>:<model>[@<effort>] such as
// "claude:claude-opus-5-5" or "codex:gpt-6.2-sol@high", into its provider and
// the provider's own model id, without the effort (see Effort). An id with no
// provider gives provider "".
func Split(id string) (provider, model string) {
	id, _, _ = strings.Cut(id, "@")
	provider, model, ok := strings.Cut(id, ":")
	if !ok {
		return "", id
	}
	return provider, model
}

// Effort is the reasoning effort a pinned model id asks for after its "@",
// such as "high" in "codex:gpt-6.2-sol@high"; "" for the provider's default.
func Effort(id string) string {
	_, effort, _ := strings.Cut(id, "@")
	return effort
}

var efforts = map[string][]string{
	"agy":    {"none", "low", "medium", "high", "xhigh", "max"},
	"claude": {"low", "medium", "high", "xhigh", "max"},
	"codex":  {"low", "medium", "high", "xhigh", "max"},
}

// CheckModel checks a pinned id's format and effort independently of installed backends.
func CheckModel(id string) error {
	if p, model := Split(id); p == "" || model == "" {
		return fmt.Errorf("%q must have the form <provider>:<model id>, such as %q", id, "claude:claude-opus-5-5")
	}
	return CheckEffort(id)
}

// CheckEffort validates the optional reasoning effort in a pinned model id.
func CheckEffort(id string) error {
	_, effort, ok := strings.Cut(id, "@")
	if !ok {
		return nil
	}
	p, _ := Split(id)
	levels := efforts[p]
	switch {
	case len(levels) == 0:
		return fmt.Errorf("%s does not accept an effort. Remove @%s from %q", p, effort, id)
	case !slices.Contains(levels, effort):
		return fmt.Errorf("%s takes the efforts %s, and %q specifies %q", p, strings.Join(levels, ", "), id, effort)
	}
	return nil
}

// SameModel reports whether pinned ids a and b name the same model of the
// same provider, whatever effort each asks for.
func SameModel(a, b string) bool {
	pa, ma := Split(a)
	pb, mb := Split(b)
	return pa == pb && ma == mb
}

// Result is how a run ended.
type Result struct {
	ExitCode  int
	SessionID string // the run's session, to resume it

	Model      string // the model the run used, from its log
	Text       string // the agent's final message
	Structured []byte // the typed result, nil if the run returned none
	IsError    bool
	// Err carries provider errors, log read errors and cleanup failures.
	// Callers test it with errors.As and errors.Is.
	Err     error
	Killed  bool             // stopped by Kill
	Usage   Usage            // what every turn in the log used
	ByModel map[string]Usage // provider model IDs before pricing
}

// ErrCleanup leaves the run's ownership record for another cleanup attempt.
var ErrCleanup = errors.New("agent teardown could not be confirmed")

// ErrLogRead means the provider's log could not be read to completion.
var ErrLogRead = errors.New("agent log could not be read")

// ErrSessionNotFound: the session to resume does not exist.
var ErrSessionNotFound = errors.New("the session to resume was not found")

// LimitError is a usage or rate limit that stopped a run or that a probe
// found.
type LimitError struct {
	// Quotas are the used-up quotas the limit is on; none when it is on
	// the whole provider.
	Quotas []Quota
	// Model is the model the provider reported the limit for, when it
	// names one, as Claude does; it does not narrow what the limit stops.
	Model string
	Reset time.Time // when the limit resets, zero if unknown
	At    time.Time // when it was hit, zero when the log it was read from does not say
	Line  string    // the raw line the limit was read from
}

// Quota is one of a provider's usage quotas, shared by some of its models.
type Quota struct {
	Name   string
	Models []string // the provider's ids of the models it covers; see InQuota
}

// InQuota reports whether model, a provider's own id, is one of models: the
// same id, or one with a suffix, as gemini-4-neon-low is of gemini-4-neon.
func InQuota(model string, models []string) bool {
	return model != "" && slices.ContainsFunc(models, func(id string) bool {
		return id != "" && (model == id || strings.HasPrefix(model, id+"-"))
	})
}

func (e *LimitError) Error() string {
	msg := "usage limit"
	if len(e.Quotas) > 0 {
		names := make([]string, len(e.Quotas))
		for i, q := range e.Quotas {
			names[i] = q.Name
		}
		msg += " on " + strings.Join(names, ", ")
	} else if e.Model != "" {
		msg += " on " + e.Model
	}
	if !e.Reset.IsZero() {
		msg += " until " + e.Reset.Format(time.RFC3339)
	}
	if e.Line != "" {
		msg += ": " + e.Line
	}
	return msg
}

// Usage is what a run used, summed over every turn in its log.
type Usage struct {
	CostUSD    float64 `json:"cost_usd,omitempty"`
	Input      int64   `json:"input,omitempty"`
	Output     int64   `json:"output,omitempty"`
	CacheRead  int64   `json:"cache_read,omitempty"`
	CacheWrite int64   `json:"cache_write,omitempty"`
	// Unpriced: a turn was stopped before it reported its cost. CostUSD
	// leaves it out, and the tokens hold what its messages showed so far.
	Unpriced bool `json:"unpriced,omitempty"`
	// NoPrice: the agent reports no cost at all, so CostUSD is 0 whatever
	// the tokens.
	NoPrice bool `json:"no_price,omitempty"`
}
