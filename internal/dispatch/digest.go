package dispatch

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
)

// DigestPath is the digest file for a day.
func DigestPath(r *Repo, day time.Time) string {
	return filepath.Join(r.Path, ".factory", "digests", day.Format("2006-01-02")+".md")
}

// maybeDigest writes today's digest for each repo when pipeline.DigestDue
// allows it, then sends the lead one notice for all the repos written. The
// file is the only marker, so a restart neither skips nor repeats a digest.
func (d *Dispatcher) maybeDigest(ctx context.Context) {
	now := d.Now()
	at, enabled := d.Global().DigestTime(now.Local())
	base := pipeline.DigestNow{Enabled: enabled, At: at, Now: now}
	if !base.Scheduled() {
		return
	}
	var due []*Repo
	for _, r := range d.Repos {
		_, err := os.Stat(DigestPath(r, now.Local()))
		check := base
		check.Exists = err == nil
		check.Last = d.digestAt[r.Name]
		if !pipeline.DigestDue(check) {
			continue
		}
		d.digestAt[r.Name] = now
		due = append(due, r)
	}
	if len(due) == 0 {
		return
	}
	d.startHelper(ctx, func(ctx context.Context) {
		got := make([]*pipeline.Digest, len(due))
		var wg sync.WaitGroup
		for i, r := range due {
			wg.Go(func() { got[i] = d.writeDigest(ctx, r, now.Local()) })
		}
		wg.Wait()
		var ds []repoDigest
		for i, r := range due {
			if got[i] != nil {
				ds = append(ds, repoDigest{r.Name, *got[i]})
			}
		}
		if len(ds) > 0 {
			d.send(ctx, digestNotice(ds, d.Now()).Message())
		}
	})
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
// waiting and stuck lists. A bead whose state cannot be read is kept with
// StateErr set and no PR lookup.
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
		db := pipeline.DigestBead{Bead: b, Required: r.RequiredChecks()}
		s, err := r.state(ctx, &b)
		if err != nil {
			d.logf("%s digest: %s: %v", r.Name, b.ID, err)
			db.StateErr = err.Error()
			out = append(out, db)
			continue
		}
		db.State = s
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
	evs, err := r.Log.Read()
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
			e.Usage, e.Pricing = nil, nil // numbers are code's: the prose never states them
			b, _ := json.Marshal(e)
			lines = append(lines, string(b))
		}
	}
	if len(lines) == 0 {
		lines = append(lines, "(no events today)")
	}
	// The limits only steer the choice of model, as for the retro.
	ctrl, err := d.Control.Load()
	if err != nil {
		d.logf("%s digest: control state: %v", r.Name, err)
		ctrl = &config.Control{}
	}
	model, limited := d.pickModel(ctrl, r.Config().Models.Helper, nil)
	if limited {
		d.logf("%s digest: every helper model is at a usage limit", r.Name)
		return nil
	}
	prompt := fmt.Sprintf(digestPrompt, r.Name, day.Format("Mon Jan 2 2006"), strings.Join(lines, "\n"))
	prose, err := d.ask(ctx, r, model, events.DigestStarted, events.DigestEnded, agent.Query{Dir: r.Path, Prompt: prompt})
	if err != nil {
		d.logf("%s digest: %v", r.Name, err)
		return nil
	}
	// Include the helper's own run, which would otherwise miss both days.
	if latest, err := r.Log.Read(); err == nil {
		evs = latest
	} else {
		d.logf("%s digest: refresh usage: %v", r.Name, err)
	}
	dg := pipeline.BuildDigest(open, evs, day, now)
	dg.BeadsErr = beadsErr
	text := dg.Markdown(prose, now)
	text = fmt.Sprintf("# %s digest, %s\n\n%s\n", r.Name, day.Format("Mon Jan 2 2006"), strings.TrimSpace(text))
	if err := publishDigest(DigestPath(r, day), text); err != nil {
		d.logf("%s digest: %v", r.Name, err)
		return nil
	}
	return &dg
}

func publishDigest(path, text string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// Preserve the digest's creation mode and the caller's umask.
	tmp := path + ".tmp-" + rand.Text()
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	_, writeErr := f.WriteString(text)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// digestListed is how many waiting or stuck beads the digest notice names.
const digestListed = 3

type repoDigest struct {
	repo string
	pipeline.Digest
}

// digestNotice is the day in a few lines: a count line per repo, then the
// first few beads that wait on the lead or are stuck. The full digests stay
// in their files.
func digestNotice(ds []repoDigest, now time.Time) notify.Notice {
	n := notify.Notice{Kind: notify.Digest}
	var items []string
	for _, d := range ds {
		line := fmt.Sprintf("%s: %d closed", d.repo, d.Closed)
		if usd := d.Spend.USD; usd > 0 {
			line += fmt.Sprintf(", $%.2f in tokens", usd)
			if d.Usage.Estimated > 0 {
				line += fmt.Sprintf(" ($%.2f estimated)", d.Usage.Estimated)
			}
			if d.Usage.Unknown > 0 {
				line += ", partial"
			}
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
	return n
}
