package pipeline

import (
	"iter"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/config"
)

// Limited reports whether the usage limit on scope, from limits, still
// holds at now.
func Limited(limits map[string]config.Limit, scope string, now time.Time) bool {
	return now.Before(limits[scope].Until)
}

// InForce are the limits that still hold at now.
func InForce(limits map[string]config.Limit, now time.Time) map[string]config.Limit {
	out := map[string]config.Limit{}
	for s, l := range limits {
		if Limited(limits, s, now) {
			out[s] = l
		}
	}
	return out
}

// ConfirmedLimit returns the limit to record for a scope. Even when the
// held limit wins, a fresh confirmation invalidates probes already running.
func ConfirmedLimit(held, incoming config.Limit, confirmation string) config.Limit {
	if held.Until.Before(incoming.Until) {
		held = incoming
	}
	held.Confirmation = confirmation
	return held
}

// ProbeCanLift reports whether a successful probe still applies to the held limit.
func ProbeCanLift(held, probed config.Limit) bool {
	return held.Until.Equal(probed.Until) && held.Confirmation == probed.Confirmation
}

// ExpiredLimits lists, sorted, the scopes in limits whose usage limit no
// longer holds at now.
func ExpiredLimits(limits map[string]config.Limit, now time.Time) []string {
	var out []string
	for s := range limits {
		if !Limited(limits, s, now) {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return out
}

// ProbesDue lists, sorted, the scopes in limits whose usage limit still
// holds at now, that have no probe running (probing) and that were last
// probed (probed, by scope; zero if never) at least every ago: a limit can
// end before its reset time, as when the account's limit is reset by hand.
func ProbesDue(limits map[string]config.Limit, probed map[string]time.Time, probing map[string]bool, now time.Time, every time.Duration) []string {
	var out []string
	for s := range limits {
		if Limited(limits, s, now) && !probing[s] && now.Sub(probed[s]) >= every {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return out
}

// LimitProbe is how long a usage limit with no reset time is taken to hold:
// the next start after it is the probe.
const LimitProbe = time.Hour

// LimitEnd is until when limit, found at now, stops new runs: its reset
// time, or LimitProbe after it was hit when it names none, or one that had
// already passed then.
func LimitEnd(limit *agentrun.LimitError, now time.Time) time.Time {
	hit := limit.At
	if hit.IsZero() {
		hit = now
	}
	if limit.Reset.Before(hit) {
		return hit.Add(LimitProbe)
	}
	return limit.Reset
}

// ScopeLimits are the limits that limit, hit by model (a pinned id), sets
// until then: one per used-up quota it names, keyed provider:quota, or one
// keyed by the provider when it names none.
func ScopeLimits(model string, limit *agentrun.LimitError, until time.Time) map[string]config.Limit {
	provider, _ := agentrun.Split(model)
	if len(limit.Quotas) == 0 {
		return map[string]config.Limit{provider: {Until: until, Model: model}}
	}
	out := map[string]config.Limit{}
	for _, q := range limit.Quotas {
		out[provider+":"+q.Name] = config.Limit{Until: until, Model: model, Models: q.Models}
	}
	return out
}

// Covers reports whether the limit l on scope stops model, a pinned id: the
// scope is model's provider, or a quota of it that covers model or that
// model hit.
func Covers(scope string, l config.Limit, model string) bool {
	provider, quota, _ := strings.Cut(scope, ":")
	p, id := agentrun.Split(model)
	if p != provider {
		return false
	}
	return quota == "" || agentrun.SameModel(model, l.Model) || agentrun.InQuota(id, l.Models)
}

// ProbeModel is the model to probe the limit l on scope with: the one that
// hit it, else (a limit recorded without one) the first configured model it
// covers.
func ProbeModel(scope string, l config.Limit, models iter.Seq[config.Models]) string {
	if l.Model != "" {
		return l.Model
	}
	for m := range models {
		for _, list := range m.Roles() {
			for _, id := range list {
				if Covers(scope, l, id) {
					return id
				}
			}
		}
	}
	return ""
}

// PausedBy is the scope in paused whose limit stops model, a pinned id; ""
// if none does. When several do, report the last to reset.
func PausedBy(paused map[string]config.Limit, model string) string {
	var last string
	for scope, limit := range paused {
		if !Covers(scope, limit, model) {
			continue
		}
		until := paused[last].Until
		if last == "" || limit.Until.After(until) || (limit.Until.Equal(until) && scope < last) {
			last = scope
		}
	}
	return last
}
