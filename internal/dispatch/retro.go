package dispatch

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	factory "github.com/ericschaal/factory"
	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/pipeline"
)

// Tracker says which registered repo holds the factory's own source: the
// gh CLI, or a fake in tests.
type Tracker interface {
	Slug(ctx context.Context, dir string) (string, error)
}

// ghTracker is the Tracker over the gh CLI.
type ghTracker struct{}

func (ghTracker) Slug(ctx context.Context, dir string) (string, error) {
	return (&github.Client{Dir: dir}).Slug(ctx)
}

// RetroBacklog is what the retro needs from the factory repo's beads.
// *beads.Client implements it; tests use a fake.
type RetroBacklog interface {
	ListFull(ctx context.Context, status, label string) ([]beads.Bead, error)
	Comments(ctx context.Context, id string) ([]beads.Note, error)
	File(ctx context.Context, actor string, s beads.Spec) (string, error)
	Comment(ctx context.Context, id, actor, text string) error
}

// retroState is the retro's in-memory pacing: whether one is going, and when
// to look again. It is only a cache of what GitHub says (the newest marker),
// so a restart costs one read.
type retroState struct {
	mu   sync.Mutex
	busy bool
	next time.Time
	wg   sync.WaitGroup
	// pending are the actions a failed filing left: their findings are
	// judged already, and once one of them is filed its marker makes the
	// retro not due, so the retry files them without asking again. Only
	// the running retro touches it.
	pending []pipeline.RetroAction
}

// A failed retro waits retroRetry, so a usage limit or a bad answer does
// not spend a model call every tick. Findings judged but not filed wait only
// retroRefile: filing them asks no model, and they live in memory alone.
const (
	retroRetry  = time.Hour
	retroRefile = 5 * time.Minute
)

// maybeRetro starts the daily retro when it is on and the last one is
// RetroEvery old. The newest retro marker on the retro's beads says when
// that was.
func (d *Dispatcher) maybeRetro(ctx context.Context) {
	if !d.Global().Retro {
		return
	}
	s := &d.retro
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy || d.Now().Before(s.next) {
		return
	}
	s.busy = true
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		next, err := d.runRetro(ctx)
		if err != nil {
			d.logf("retro: %v", err)
			next = d.Now().Add(retroRetry)
			if len(s.pending) > 0 {
				next = d.Now().Add(retroRefile)
			}
		}
		s.mu.Lock()
		s.busy, s.next = false, next
		s.mu.Unlock()
	}()
}

func (d *Dispatcher) tracker() Tracker {
	if d.Tracker != nil {
		return d.Tracker
	}
	return ghTracker{}
}

// retroPrompt is the retro skill's text with the day's data under it. The
// run has no tools, so the skill comes in the prompt.
func retroPrompt(items []pipeline.RetroItem, rbs []pipeline.RetroBead, now time.Time) (string, error) {
	b, err := fs.ReadFile(factory.Plugin, "skills/retro/SKILL.md")
	if err != nil {
		return "", err
	}
	skill := string(b)
	if _, body, ok := strings.Cut(strings.TrimPrefix(skill, "---\n"), "\n---\n"); ok {
		skill = body
	}
	return fmt.Sprintf("%s\n---\n\n## Friction\n\n%s\n## Retro beads\n\n%s", strings.TrimSpace(skill),
		pipeline.RetroSummary(items), pipeline.RetroBeadsSummary(rbs, now)), nil
}

// retroOutcome is what one retro filed.
type retroOutcome struct {
	New, Updated []pipeline.RetroAction
}

// retroTarget finds the registered repo that holds the factory's own
// source (factorySlug), whose backlog takes the retro's beads and whose own
// beads alone are named in them, and its GitHub slug.
func (d *Dispatcher) retroTarget(ctx context.Context) (*Repo, string, error) {
	if d.factorySlug == "" {
		return nil, "", errors.New("this build does not know the factory's GitHub repo, so the retro has nowhere to file")
	}
	tr := d.tracker()
	for _, r := range d.Repos {
		slug, err := tr.Slug(ctx, r.Path)
		if err != nil {
			return nil, "", fmt.Errorf("%s slug: %w", r.Name, err)
		}
		if strings.EqualFold(slug, d.factorySlug) {
			return r, slug, nil
		}
	}
	return nil, "", fmt.Errorf("the factory's repo, %s, is not registered: register its checkout for the retro to file in", d.factorySlug)
}

// sourceSlug is the GitHub repo ("owner/name") this build's module came
// from, read from the build info; "" when it is not on GitHub or unknown.
func sourceSlug() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	rest, ok := strings.CutPrefix(bi.Main.Path, "github.com/")
	if !ok || strings.Count(rest, "/") != 1 {
		return ""
	}
	return rest
}

func (d *Dispatcher) retroBacklog(target *Repo) RetroBacklog {
	if d.retroBeads != nil {
		return d.retroBeads
	}
	return target.BD
}

func listSource(ctx context.Context, bl RetroBacklog, source beadtype.Source, legacy string) ([]beads.Bead, error) {
	var out []beads.Bead
	seen := map[string]bool{}
	for _, label := range []string{beadtype.SourceLabel(source), legacy} {
		list, err := bl.ListFull(ctx, beads.StatusAll, label)
		if err != nil {
			return nil, err
		}
		for _, b := range list {
			if !seen[b.ID] && pipeline.SourceOf(&b) == source {
				out = append(out, b)
				seen[b.ID] = true
			}
		}
	}
	return out, nil
}

// readRetroBeads reads the retro's beads in the target's backlog, with the
// comments that may hold its markers.
func (d *Dispatcher) readRetroBeads(ctx context.Context, bl RetroBacklog, now time.Time) ([]pipeline.RetroBead, time.Time, error) {
	list, err := listSource(ctx, bl, beadtype.Retro, pipeline.RetroLabel)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("retro beads: %w", err)
	}
	comments := map[string][]beads.Note{}
	for _, b := range list {
		if !pipeline.RetroComments(b, now) {
			continue
		}
		if comments[b.ID], err = bl.Comments(ctx, b.ID); err != nil {
			return nil, time.Time{}, fmt.Errorf("%s comments: %w", b.ID, err)
		}
	}
	rbs, last := pipeline.RetroBeads(list, comments)
	return rbs, last, nil
}

// runRetro reads the retro's beads, and if the last retro is RetroEvery
// old, reads the event logs, asks the model about the friction since and
// files what it finds. It returns when to look again.
func (d *Dispatcher) runRetro(ctx context.Context) (time.Time, error) {
	target, slug, err := d.retroTarget(ctx)
	if err != nil {
		return time.Time{}, err
	}
	bl := d.retroBacklog(target)
	if acts := d.retro.pending; len(acts) > 0 {
		d.retro.pending = nil
		_, err := d.fileRetro(ctx, bl, acts)
		return d.Now().Add(pipeline.RetroEvery), err
	}
	now := d.Now()
	rbs, last, err := d.readRetroBeads(ctx, bl, now)
	if err != nil {
		return time.Time{}, err
	}
	if !pipeline.RetroDue(last, now) {
		return last.Add(pipeline.RetroEvery), nil
	}
	// Without a marker yet, read the whole window; after one, the
	// window still gives context but only what came since is new.
	since := now.Add(-pipeline.RetroWindow)
	var repos []pipeline.RetroRepo
	for _, r := range d.Repos {
		evs, err := r.Log.Read()
		if err != nil {
			return time.Time{}, fmt.Errorf("%s events: %w", r.Name, err)
		}
		repos = append(repos, pipeline.RetroRepo{Name: r.Name, Public: r == target, Events: evs})
	}
	d.trackImprovements(ctx, target, rbs, repos, now)
	items := pipeline.RetroItems(repos, since, last)
	next := now.Add(pipeline.RetroEvery)
	if !pipeline.AnyNew(items) {
		d.logf("retro: no new friction")
		return next, nil
	}
	ctrl, err := d.Control.Load()
	if err != nil {
		return time.Time{}, fmt.Errorf("control state: %w", err)
	}
	if ctrl.Paused {
		return now, nil
	}
	model, limited := d.pickModel(ctrl, target.Config().Models.Retro, d.lastStartsOf(events.RetroStarted))
	if limited {
		return time.Time{}, errors.New("every retro model is at a usage limit")
	}
	dir, err := os.MkdirTemp("", "factory-retro-")
	if err != nil {
		return time.Time{}, err
	}
	defer os.RemoveAll(dir)
	prompt, err := retroPrompt(items, rbs, now)
	if err != nil {
		return time.Time{}, err
	}
	for _, r := range repos {
		if !r.Public {
			continue
		}
		if checks := pipeline.ImprovementChecks(r.Events, since, now); len(checks) > 0 {
			prompt += "\n## Recent improvement checks (context only, not evidence to cite)\n" + strings.Join(checks, "\n")
		}
	}
	q := agent.Query{Dir: dir, Prompt: prompt, JSONSchema: pipeline.RetroSchema}
	answer, err := d.ask(ctx, target, model, events.RetroStarted, events.RetroEnded, q)
	if err != nil {
		return time.Time{}, err
	}
	acts, dropped, err := pipeline.PlanRetro(answer, items, rbs, slug, now)
	if err != nil {
		return time.Time{}, err
	}
	for _, why := range dropped {
		d.logf("retro: dropped %s", why)
	}
	out, err := d.fileRetro(ctx, bl, acts)
	d.logf("retro: %d new, %d updated", len(out.New), len(out.Updated))
	if err != nil {
		return time.Time{}, err
	}
	return next, nil
}

// fileRetro files the actions, in order, until one fails; that one and the
// rest wait in pending for the retry.
func (d *Dispatcher) fileRetro(ctx context.Context, bl RetroBacklog, acts []pipeline.RetroAction) (retroOutcome, error) {
	var out retroOutcome
	for i, a := range acts {
		if a.Bead != "" {
			if err := bl.Comment(ctx, a.Bead, pipeline.ActorRetro, a.Body); err != nil {
				d.retro.pending = acts[i:]
				return out, fmt.Errorf("comment on %s: %w", a.Bead, err)
			}
			out.Updated = append(out.Updated, a)
			continue
		}
		if _, err := bl.File(ctx, pipeline.ActorRetro, a.Spec()); err != nil {
			d.retro.pending = acts[i:]
			return out, fmt.Errorf("bead %q: %w", a.Title, err)
		}
		out.New = append(out.New, a)
	}
	return out, nil
}

// trackImprovements runs even on a quiet day when there is no model call.
func (d *Dispatcher) trackImprovements(ctx context.Context, target *Repo, beads []pipeline.RetroBead, repos []pipeline.RetroRepo, now time.Time) {
	for _, r := range repos {
		if !r.Public {
			continue
		}
		for _, c := range pipeline.Improvements(beads, r.Events) {
			versions := map[string]bool{}
			for _, v := range c.Versions(repos, events.Build, now) {
				ok, err := target.Git.IsAncestor(ctx, c.Commit, v)
				if err != nil {
					d.logf("retro: verify %s in %s: %v", c.ID, v, err)
					continue
				}
				if ok {
					versions[v] = true
				}
			}
			if e, ok := c.Check(repos, versions, now); ok {
				if _, err := target.Log.Once(e); err != nil {
					d.logf("retro: record %s: %v", c.ID, err)
				}
			}
		}
	}
}
