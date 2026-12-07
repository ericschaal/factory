package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
)

// DigestPath is the digest file for a day.
func DigestPath(r *Repo, day time.Time) string {
	return filepath.Join(r.Path, ".factory", "digests", day.Format("2006-01-02")+".md")
}

// maybeDigest writes today's digest for each repo once the digest time has
// passed and the file does not exist yet, then sends the lead one notice for
// all the repos written. The file is the only marker, so a restart neither
// skips nor repeats a digest. A failed attempt waits an hour.
func (d *Dispatcher) maybeDigest(ctx context.Context) {
	now := d.Now()
	at, ok := d.Global.DigestTime(now.Local())
	if !ok || now.Before(at) {
		return
	}
	var due []*Repo
	for _, r := range d.Repos {
		if _, err := os.Stat(DigestPath(r, now.Local())); err == nil {
			continue
		}
		if last := d.digestAt[r.Name]; !last.IsZero() && now.Sub(last) < time.Hour {
			continue
		}
		d.digestAt[r.Name] = now
		due = append(due, r)
	}
	if len(due) == 0 {
		return
	}
	go func() {
		got := make([]*pipeline.Digest, len(due))
		var wg sync.WaitGroup
		for i, r := range due {
			wg.Add(1)
			go func() { defer wg.Done(); got[i] = d.writeDigest(ctx, r, now.Local()) }()
		}
		wg.Wait()
		var ds []repoDigest
		for i, r := range due {
			if got[i] != nil {
				ds = append(ds, repoDigest{r.Name, *got[i]})
			}
		}
		if len(ds) > 0 {
			d.send(ctx, digestNotice(ds, d.retroToday(ctx), d.Now()).Message())
		}
	}()
}

const digestPrompt = `You write the prose of the factory's daily digest for %s, from its event log for %s only.
Write Markdown with exactly these two sections, in this order, and nothing else:

## Shipped
Merged PRs and closed epics, with links.
## In flight
What is being worked on now.

Use only what the events show; never guess. A section with nothing in it says "None."
Do not write about waiting, stuck beads or numbers: code adds those.

Events (JSON lines):
%s`

// digestBeads reads every open bead's current state, for the digest's
// waiting and stuck lists. A bead whose records cannot be read is skipped.
func (d *Dispatcher) digestBeads(ctx context.Context, r *Repo, now time.Time) ([]pipeline.DigestBead, error) {
	bs, err := r.BD.List(ctx, "", "")
	if err != nil {
		return nil, err
	}
	var out []pipeline.DigestBead
	for _, b := range bs {
		if b.Status == beads.StatusClosed {
			continue
		}
		s, err := r.state(ctx, &b)
		if err != nil {
			d.logf("%s digest: %s: %v", r.Name, b.ID, err)
			continue
		}
		db := pipeline.DigestBead{Bead: b, State: s, Required: r.Cfg.Repo.RequiredChecks}
		if b.Stage() == beads.StageCI && pipeline.DigestStuck(b, s, now) {
			if db.PR, err = r.findPR(ctx, &b, db.State.PR); err != nil {
				d.logf("%s digest: %s: PR: %v", r.Name, b.ID, err)
				db.PR, db.PRErr = nil, err.Error()
			}
		}
		out = append(out, db)
	}
	return out, nil
}

// writeDigest writes a repo's digest file and returns the digest, or nil if
// it could not.
func (d *Dispatcher) writeDigest(ctx context.Context, r *Repo, day time.Time) *pipeline.Digest {
	evs, err := events.Read(events.Path(r.Path))
	if err != nil {
		d.logf("%s digest: %v", r.Name, err)
		return nil
	}
	now := d.Now()
	open, err := d.digestBeads(ctx, r, now)
	var beadsErr string
	if err != nil {
		d.logf("%s digest: %v", r.Name, err)
		beadsErr = err.Error()
	}
	var lines []string
	for _, e := range evs {
		if e.Time.Local().Format("2006-01-02") == day.Format("2006-01-02") {
			e.Usage = nil // numbers are code's: the prose never states them
			b, _ := json.Marshal(e)
			lines = append(lines, string(b))
		}
	}
	if len(lines) == 0 {
		lines = append(lines, "(no events today)")
	}
	be, model, err := d.backend(r.Cfg.Models.Helper.First())
	var prose string
	if err == nil {
		prose, err = be.Ask(ctx, r.Path, model, fmt.Sprintf(digestPrompt, r.Name, day.Format("Mon Jan 2 2006"), strings.Join(lines, "\n")), "")
	}
	if err != nil {
		d.logf("%s digest: %v", r.Name, err)
		return nil
	}
	dg := pipeline.BuildDigest(open, evs, day, now)
	dg.BeadsErr = beadsErr
	text := dg.Markdown(prose, now)
	text = fmt.Sprintf("# %s digest, %s\n\n%s\n", r.Name, day.Format("Mon Jan 2 2006"), strings.TrimSpace(text))
	p := DigestPath(r, day)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		d.logf("%s digest: %v", r.Name, err)
		return nil
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		d.logf("%s digest: %v", r.Name, err)
		return nil
	}
	return &dg
}

// retroToday is the retro issues filed or added to in the last day, for the
// digest to link; none when the retro is off or GitHub cannot be read.
func (d *Dispatcher) retroToday(ctx context.Context) []pipeline.RetroIssue {
	if d.Global.RetroIssues == "" {
		return nil
	}
	list, err := d.tracker().Issues(ctx, d.Global.RetroIssues, pipeline.RetroLabel)
	if err != nil {
		d.logf("digest: retro issues: %v", err)
		return nil
	}
	issues, _ := pipeline.RetroIssues(list)
	return pipeline.RetroSince(issues, d.Now().Add(-pipeline.RetroEvery))
}

// digestListed is how many waiting or stuck beads the digest notice names.
const digestListed = 3

type repoDigest struct {
	repo string
	pipeline.Digest
}

// digestNotice is the day in a few lines: a count line per repo, then the
// first few beads that wait on the lead or are stuck, then the retro's issues
// of the day. The full digests stay in their files.
func digestNotice(ds []repoDigest, retro []pipeline.RetroIssue, now time.Time) notify.Notice {
	n := notify.Notice{Kind: notify.Digest}
	var items []string
	for _, d := range ds {
		line := fmt.Sprintf("%s: %d closed", d.repo, d.Closed)
		if usd := d.Spend.USD; usd > 0 {
			line += fmt.Sprintf(", $%.2f in tokens", usd)
		}
		if d.BeadsErr != "" {
			n.Body = append(n.Body, line+", could not read beads")
			continue
		}
		if w := len(d.Waiting); w > 0 {
			line += fmt.Sprintf(", %d waiting on you", w)
		}
		if s := len(d.Stuck); s > 0 {
			line += fmt.Sprintf(", %d stuck", s)
		}
		n.Body = append(n.Body, line)
		for _, w := range d.Waiting {
			items = append(items, fmt.Sprintf("Waiting on you %s: %s (%s)", pipeline.Age(now.Sub(w.Since)), w.Title, w.ID))
		}
		for _, s := range d.Stuck {
			items = append(items, fmt.Sprintf("Stuck %s: %s (%s)", pipeline.Age(now.Sub(s.Since)), s.Title, s.ID))
		}
	}
	if more := len(items) - digestListed; more > 0 {
		items = append(items[:digestListed], fmt.Sprintf("and %d more", more))
	}
	n.Body = append(n.Body, items...)
	for _, is := range retro {
		n.Body = append(n.Body, fmt.Sprintf("Retro: %s %s", is.Title, is.URL))
	}
	return n
}
