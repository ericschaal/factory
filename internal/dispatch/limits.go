package dispatch

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
)

// LimitCheck is how often a provider at its usage limit is probed for an
// early reset.
const LimitCheck = 5 * time.Minute

// pauseForLimit stops new runs on the models limit's scopes cover (see
// pipeline.ScopeLimits) until it ends (pipeline.LimitEnd; the next start is
// the probe). Runs on other scopes go on starting.
func (d *Dispatcher) pauseForLimit(model string, limit *agentrun.LimitError) {
	set := pipeline.ScopeLimits(model, limit, pipeline.LimitEnd(limit, d.Now()))
	// A probe going for one of these scopes asked before this run's answer:
	// stopped before the update below, it cannot lift what the run found.
	d.mu.Lock()
	for s := range set {
		if cancel := d.probes[s]; cancel != nil {
			cancel()
		}
	}
	d.mu.Unlock()
	if err := recordLimits(d.Control, set, d.Repos); err != nil {
		d.logf("control state: %v", err)
		return
	}
	d.mu.Lock()
	for s := range set {
		d.probedAt[s] = d.Now()
	}
	d.mu.Unlock()
}

// recordLimits keeps set, limits by scope, in control, where a later limit
// already on a scope stands, and says so in each repo's journal.
func recordLimits(control config.ControlFile, set map[string]config.Limit, repos []*Repo) error {
	c, err := control.Update(func(c *config.Control) {
		if c.Limits == nil {
			c.Limits = map[string]config.Limit{}
		}
		for s, l := range set {
			if c.Limits[s].Until.Before(l.Until) {
				c.Limits[s] = l
			}
		}
	})
	if err != nil {
		return err
	}
	for _, s := range slices.Sorted(maps.Keys(set)) {
		for _, r := range repos {
			_ = r.Log.Add(events.Event{Event: events.FactoryPaused, Detail: s + " usage limit until " + c.Limits[s].Until.Local().Format("15:04")})
		}
	}
	return nil
}

// RecordSessionLimit records in control the usage limit that a live session
// of r on model ended at, res's, as a run's is recorded, unless it is over
// by now.
func RecordSessionLimit(control config.ControlFile, r *Repo, model string, res agentrun.Result, now time.Time) error {
	limit, ok := errors.AsType[*agentrun.LimitError](res.Err)
	if !ok {
		return nil
	}
	set := pipeline.InForce(pipeline.ScopeLimits(model, limit, pipeline.LimitEnd(limit, now)), now)
	if len(set) == 0 {
		return nil
	}
	return recordLimits(control, set, []*Repo{r})
}

// resumeAfterLimit clears each scope's usage limit once it has reset. The
// snapshot c only says whether to look: a run may have set a later limit
// since, so the limits to clear are chosen again from the state being
// updated.
func (d *Dispatcher) resumeAfterLimit(ctx context.Context, c *config.Control) {
	if len(pipeline.ExpiredLimits(c.Limits, d.Now())) == 0 {
		return
	}
	var reset []string
	if _, err := d.Control.UpdateContext(ctx, func(c *config.Control) {
		reset = pipeline.ExpiredLimits(c.Limits, d.Now())
		for _, s := range reset {
			delete(c.Limits, s)
		}
	}); err != nil {
		d.logf("control state: %v", err)
		return
	}
	for _, s := range reset {
		delete(c.Limits, s)
		for _, r := range d.Repos {
			_ = r.Log.Add(events.Event{Event: events.FactoryResumed, Detail: s + " usage limit reset"})
		}
	}
}

// probeLimits starts a probe of each scope at its usage limit, at most
// every LimitCheck and one at a time per scope, that asks whether the limit
// still holds. Probes run in the background, so a slow provider does not
// hold up the tick. A probe that lifts a limit wakes the dispatcher.
func (d *Dispatcher) probeLimits(ctx context.Context, c *config.Control) {
	d.mu.Lock()
	probing := make(map[string]bool, len(d.probes))
	for s := range d.probes {
		probing[s] = true
	}
	due := pipeline.ProbesDue(c.Limits, d.probedAt, probing, d.Now(), LimitCheck)
	d.mu.Unlock()
	for _, s := range due {
		if ctx.Err() != nil {
			return
		}
		model := pipeline.ProbeModel(s, c.Limits[s], d.repoModels)
		d.mu.Lock()
		d.probedAt[s] = d.Now()
		if model == "" {
			d.mu.Unlock()
			continue
		}
		if d.probes == nil {
			d.probes = map[string]context.CancelFunc{}
		}
		pctx, cancel := context.WithCancel(ctx)
		d.probes[s] = cancel
		until := c.Limits[s].Until
		d.probeWG.Go(func() { d.probeLimit(pctx, s, model, until) })
		d.mu.Unlock()
	}
}

// probeLimit probes scope with model and lifts its limit when it no longer
// holds: a limit can end before its reset time. A failed or stopped probe
// changes nothing. The limit is lifted only if it still ends at probed, as
// when the probe started, so a later limit a run set meanwhile stands. A
// run that confirms the same reset time leaves no such trace, so
// pauseForLimit stops the probe instead; ctx is read under the control
// file's lock because that stop comes just before pauseForLimit's own
// update.
func (d *Dispatcher) probeLimit(ctx context.Context, scope, model string, probed time.Time) {
	defer func() {
		d.mu.Lock()
		d.probes[scope]()
		delete(d.probes, scope)
		d.mu.Unlock()
	}()
	b, id, err := d.backend(model)
	if err != nil {
		d.logf("limit probe %s: %v", scope, err)
		return
	}
	provider, _ := agentrun.Split(model)
	spec := agent.Spec{Model: id}
	remove := func() {}
	var meter agentrun.Result
	var probe events.Event
	if agent.ProbeContained(provider) {
		if remove, err = d.probeSpec(ctx, scope, provider, &spec); err != nil {
			d.logf("limit probe %s: %v", scope, err)
			return
		}
	} else if len(d.Repos) > 0 {
		// Global probes belong to one journal only, regardless of repo count.
		spec.Meter = &meter
		probe = d.beginHelper(d.Repos[0], model, events.ProbeStarted)
	}
	err = b.Probe(ctx, spec)
	if spec.Meter != nil {
		d.endHelper(d.Repos[0], probe, events.ProbeEnded, meter, err)
	}
	remove()
	if err != nil {
		if _, limited := errors.AsType[*agentrun.LimitError](err); !limited {
			d.logf("limit probe %s: %v", scope, err)
		}
		return
	}
	lifted := false
	if _, err := d.Control.UpdateContext(ctx, func(c *config.Control) {
		if ctx.Err() == nil && c.Limits[scope].Until.Equal(probed) {
			delete(c.Limits, scope)
			lifted = true
		}
	}); err != nil {
		d.logf("control state: %v", err)
		return
	}
	if !lifted {
		return
	}
	for _, r := range d.Repos {
		_ = r.Log.Add(events.Event{Event: events.FactoryResumed, Detail: scope + " usage limit lifted early"})
	}
	d.wake()
}

// stopProbes stops the usage-limit probes going and waits for them to end.
func (d *Dispatcher) stopProbes() {
	d.mu.Lock()
	for _, cancel := range d.probes {
		cancel()
	}
	d.mu.Unlock()
	d.probeWG.Wait()
}

func (d *Dispatcher) repoModels(yield func(config.Models) bool) {
	for _, r := range d.Repos {
		if !yield(r.Config().Models) {
			return
		}
	}
}
