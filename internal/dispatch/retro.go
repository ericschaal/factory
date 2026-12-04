package dispatch

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	factory "github.com/ericschaal/factory"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/pipeline"
)

// Tracker is what the retro needs from GitHub: the issues on the factory's
// repo, and which registered repo is that repo. *github.Client implements
// all but Slug; tests use a fake.
type Tracker interface {
	Slug(ctx context.Context, dir string) (string, error)
	Issues(ctx context.Context, repo, label string) ([]github.Issue, error)
	EnsureLabel(ctx context.Context, repo, label, description string) error
	CreateIssue(ctx context.Context, repo, label, title, body string) (string, error)
	CommentIssue(ctx context.Context, repo string, number int, body string) (string, error)
}

// ghTracker is the Tracker over the gh CLI.
type ghTracker struct{ github.Client }

func (*ghTracker) Slug(ctx context.Context, dir string) (string, error) {
	return (&github.Client{Dir: dir}).Slug(ctx)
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

// maybeRetro starts the daily retro when retro_issues is set and the last one
// is RetroEvery old. The newest retro marker on GitHub says when that was.
func (d *Dispatcher) maybeRetro(ctx context.Context) {
	if d.Global.RetroIssues == "" {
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
	return &ghTracker{}
}

// retroPrompt is the retro skill's text with the day's data under it. The
// run has no tools, so the skill comes in the prompt.
func retroPrompt(items []pipeline.RetroItem, issues []pipeline.RetroIssue, now time.Time) (string, error) {
	b, err := factory.Plugin.ReadFile("skills/retro/SKILL.md")
	if err != nil {
		return "", err
	}
	skill := string(b)
	if _, body, ok := strings.Cut(strings.TrimPrefix(skill, "---\n"), "\n---\n"); ok {
		skill = body
	}
	return fmt.Sprintf("%s\n---\n\n## Friction\n\n%s\n## Retro issues\n\n%s", strings.TrimSpace(skill),
		pipeline.RetroSummary(items), pipeline.RetroIssuesSummary(issues, now)), nil
}

// retroOutcome is what one retro filed.
type retroOutcome struct {
	New, Updated []pipeline.RetroAction
	URLs         map[string]string // by key: the new issue's or the comment's URL
}

// runRetro reads the retro's issues, and if the last retro is RetroEvery old,
// reads the event logs, asks the model about the friction since and files
// what it finds. It returns when to look again.
func (d *Dispatcher) runRetro(ctx context.Context) (time.Time, error) {
	target, tr := d.Global.RetroIssues, d.tracker()
	if acts := d.retro.pending; len(acts) > 0 {
		d.retro.pending = nil
		_, err := d.fileRetro(ctx, tr, target, acts)
		return d.Now().Add(pipeline.RetroEvery), err
	}
	list, err := tr.Issues(ctx, target, pipeline.RetroLabel)
	if err != nil {
		return time.Time{}, fmt.Errorf("issues on %s: %w", target, err)
	}
	issues, last := pipeline.RetroIssues(list)
	now := d.Now()
	if !pipeline.RetroDue(last, now) {
		return last.Add(pipeline.RetroEvery), nil
	}
	// Without a marker yet, read the whole window; after one, the
	// window still gives context but only what came since is new.
	since := now.Add(-pipeline.RetroWindow)
	var repos []pipeline.RetroRepo
	var model string
	for _, r := range d.Repos {
		evs, err := events.Read(events.Path(r.Path))
		if err != nil {
			return time.Time{}, fmt.Errorf("%s events: %w", r.Name, err)
		}
		slug, err := tr.Slug(ctx, r.Path)
		if err != nil {
			return time.Time{}, fmt.Errorf("%s slug: %w", r.Name, err)
		}
		public := strings.EqualFold(slug, target)
		if public || model == "" {
			model = r.Cfg.Models.Plan.First()
		}
		repos = append(repos, pipeline.RetroRepo{Name: r.Name, Public: public, Events: evs})
	}
	items := pipeline.RetroItems(repos, since, last)
	next := now.Add(pipeline.RetroEvery)
	if !pipeline.AnyNew(items) {
		d.logf("retro: no new friction")
		return next, nil
	}
	be, id, err := d.backend(model)
	if err != nil {
		return time.Time{}, err
	}
	dir, err := os.MkdirTemp("", "factory-retro-")
	if err != nil {
		return time.Time{}, err
	}
	defer os.RemoveAll(dir)
	prompt, err := retroPrompt(items, issues, now)
	if err != nil {
		return time.Time{}, err
	}
	answer, err := be.Ask(ctx, dir, id, prompt, pipeline.RetroSchema)
	if err != nil {
		return time.Time{}, err
	}
	acts, dropped, err := pipeline.PlanRetro(answer, items, issues, target, now)
	if err != nil {
		return time.Time{}, err
	}
	for _, why := range dropped {
		d.logf("retro: dropped %s", why)
	}
	out, err := d.fileRetro(ctx, tr, target, acts)
	d.logf("retro: %d new, %d updated", len(out.New), len(out.Updated))
	if err != nil {
		return time.Time{}, err
	}
	return next, nil
}

// fileRetro files the actions, in order, until one fails; that one and the
// rest wait in pending for the retry.
func (d *Dispatcher) fileRetro(ctx context.Context, tr Tracker, target string, acts []pipeline.RetroAction) (retroOutcome, error) {
	out := retroOutcome{URLs: map[string]string{}}
	labelled := false
	for i, a := range acts {
		if a.Issue != 0 {
			u, err := tr.CommentIssue(ctx, target, a.Issue, a.Body)
			if err != nil {
				d.retro.pending = acts[i:]
				return out, fmt.Errorf("comment on #%d: %w", a.Issue, err)
			}
			out.Updated, out.URLs[a.Key] = append(out.Updated, a), u
			continue
		}
		if !labelled {
			if err := tr.EnsureLabel(ctx, target, pipeline.RetroLabel, "Friction the factory's daily retro found"); err != nil {
				d.retro.pending = acts[i:]
				return out, fmt.Errorf("label: %w", err)
			}
			labelled = true
		}
		u, err := tr.CreateIssue(ctx, target, pipeline.RetroLabel, a.Title, a.Body)
		if err != nil {
			d.retro.pending = acts[i:]
			return out, fmt.Errorf("issue %q: %w", a.Title, err)
		}
		out.New, out.URLs[a.Key] = append(out.New, a), u
	}
	return out, nil
}
