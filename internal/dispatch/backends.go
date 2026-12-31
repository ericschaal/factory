package dispatch

import (
	"context"
	"fmt"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
)

// checkBackends refuses a configured model whose provider has no backend:
// every model of a list takes runs, so one the dispatcher cannot start would
// fail every run sent to it.
func (d *Dispatcher) checkBackends() error {
	return d.checkModels(d.Global().Models)
}

// checkModels refuses models naming a provider with no backend.
func (d *Dispatcher) checkModels(m config.Models) error {
	for key, list := range m.Roles() {
		for _, id := range list {
			if _, _, err := d.backend(id); err != nil {
				return fmt.Errorf("models.%s: %w", key, err)
			}
		}
	}
	return nil
}

// pickModel picks the model a run of a role other than build or review
// starts on from list, as builds pick theirs but over that role's own starts
// (with none, the first model not at a limit), and reports
// whether every model of list is at a usage limit.
func (d *Dispatcher) pickModel(c *config.Control, list []string, starts map[string]time.Time) (model string, limited bool) {
	paused := pipeline.InForce(c.Limits, d.Now())
	model, ok := pipeline.PickModel(list, paused, pipeline.ModelHistory{LastStart: starts})
	return model, len(list) > 0 && !ok
}

// backend is the backend of model, a pinned id, and the provider's own id
// for it.
func (d *Dispatcher) backend(model string) (agent.Backend, string, error) {
	provider, id := agentrun.Split(model)
	b, err := d.providerBackend(provider)
	if err != nil {
		return nil, "", fmt.Errorf("model %q: %w", model, err)
	}
	if id == "" {
		return nil, "", fmt.Errorf("model %q: no model id", model)
	}
	return b, id, nil
}

// providerBackend is the backend of provider.
func (d *Dispatcher) providerBackend(provider string) (agent.Backend, error) {
	b, ok := d.Backends[provider]
	if !ok {
		return nil, fmt.Errorf("no agent backend for provider %q", provider)
	}
	return b, nil
}

func (d *Dispatcher) beginHelper(r *Repo, model, event string) events.Event {
	now := d.Now()
	e := events.Event{Event: event, Time: now, Run: newID("helper-", now), Model: model}
	if err := r.Log.Add(e); err != nil {
		d.logf("%s: record %s: %v", r.Name, event, err)
	}
	return e
}

func (d *Dispatcher) endHelper(r *Repo, e events.Event, end string, res agentrun.Result, err error) {
	e.Event, e.Time = end, d.Now()
	if err != nil {
		e.Detail = "failed"
	}
	e.Measure(e.Model, res)
	if err := r.Log.Add(e); err != nil {
		d.logf("%s: record %s: %v", r.Name, end, err)
	}
}

func (d *Dispatcher) ask(ctx context.Context, r *Repo, model, start, end string, q agent.Query) (string, error) {
	be, id, err := d.backend(model)
	if err != nil {
		return "", err
	}
	e := d.beginHelper(r, model, start)
	var meter agentrun.Result
	q.Model, q.Effort, q.Meter = id, agentrun.Effort(model), &meter
	answer, err := be.Ask(ctx, q)
	d.endHelper(r, e, end, meter, err)
	return answer, err
}

// start starts spec on the backend of model, a pinned id.
func (d *Dispatcher) start(ctx context.Context, model string, spec agent.Spec) (agent.Run, error) {
	b, id, err := d.backend(model)
	if err != nil {
		return nil, err
	}
	spec.Model, spec.Effort = id, agentrun.Effort(model)
	return b.Start(ctx, spec)
}
