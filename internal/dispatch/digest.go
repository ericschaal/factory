package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
// passed and the file does not exist yet. The file is the only marker, so a
// restart neither skips nor repeats a digest. A failed attempt waits an hour.
func (d *Dispatcher) maybeDigest(ctx context.Context) {
	now := d.Now()
	at, ok := d.Global.DigestTime(now.Local())
	if !ok || now.Before(at) {
		return
	}
	for _, r := range d.Repos {
		if _, err := os.Stat(DigestPath(r, now.Local())); err == nil {
			continue
		}
		if last := d.digestAt[r.Name]; !last.IsZero() && now.Sub(last) < time.Hour {
			continue
		}
		d.digestAt[r.Name] = now
		go d.writeDigest(ctx, r, now.Local())
	}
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
func (d *Dispatcher) digestBeads(ctx context.Context, r *Repo) ([]pipeline.DigestBead, error) {
	bs, err := r.BD.List(ctx, "", "")
	if err != nil {
		return nil, err
	}
	var out []pipeline.DigestBead
	for _, b := range bs {
		if b.Status == "closed" {
			continue
		}
		s, err := r.state(ctx, &b)
		if err != nil {
			d.logf("%s digest: %s: %v", r.Name, b.ID, err)
			continue
		}
		db := pipeline.DigestBead{Bead: b, State: s, Required: r.Cfg.Repo.RequiredChecks}
		if b.Stage() == beads.StageCI {
			var err error
			if u := db.State.PR; u != "" {
				db.PR, err = r.GH.PR(ctx, u)
			} else {
				db.PR, err = r.GH.FindPR(ctx, "bead/"+b.ID)
			}
			if err != nil {
				d.logf("%s digest: %s: PR: %v", r.Name, b.ID, err)
				db.PR, db.PRErr = nil, err.Error()
			}
		}
		out = append(out, db)
	}
	return out, nil
}

func (d *Dispatcher) writeDigest(ctx context.Context, r *Repo, day time.Time) {
	evs, err := events.Read(events.Path(r.Path))
	if err != nil {
		d.logf("%s digest: %v", r.Name, err)
		return
	}
	open, err := d.digestBeads(ctx, r)
	if err != nil {
		d.logf("%s digest: %v", r.Name, err)
		return
	}
	var lines []string
	for _, e := range evs {
		if e.Time.Local().Format("2006-01-02") == day.Format("2006-01-02") {
			b, _ := json.Marshal(e)
			lines = append(lines, string(b))
		}
	}
	if len(lines) == 0 {
		lines = append(lines, "(no events today)")
	}
	prose, err := d.Backend.Ask(ctx, r.Path, r.Cfg.Models.Helper,
		fmt.Sprintf(digestPrompt, r.Name, day.Format("Mon Jan 2 2006"), strings.Join(lines, "\n")))
	if err != nil {
		d.logf("%s digest: %v", r.Name, err)
		return
	}
	dg := pipeline.BuildDigest(open, evs, day, d.Now())
	text := dg.Markdown(prose, d.Now())
	text = fmt.Sprintf("# %s digest, %s\n\n%s\n", r.Name, day.Format("Mon Jan 2 2006"), strings.TrimSpace(text))
	p := DigestPath(r, day)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		d.logf("%s digest: %v", r.Name, err)
		return
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		d.logf("%s digest: %v", r.Name, err)
		return
	}
	d.send(ctx, digestNotice(r.Name, dg, d.Now()).Message())
}

// digestListed is how many waiting or stuck beads the digest notice names.
const digestListed = 5

// digestNotice is the digest in a few lines: the counts, then what waits on
// the lead and what is stuck. The full digest stays in its file.
func digestNotice(repo string, dg pipeline.Digest, now time.Time) notify.Notice {
	n := notify.Notice{Kind: notify.Digest, Title: repo,
		Line: fmt.Sprintf("%d closed today, %d waiting on you, %d stuck.", dg.Closed, len(dg.Waiting), len(dg.Stuck))}
	for _, w := range dg.Waiting {
		n.Body = append(n.Body, fmt.Sprintf("Waiting on you %s: %s (%s)", pipeline.Age(now.Sub(w.Since)), w.Title, w.ID))
	}
	for _, s := range dg.Stuck {
		n.Body = append(n.Body, fmt.Sprintf("Stuck %s: %s (%s)", pipeline.Age(now.Sub(s.Since)), s.Title, s.ID))
	}
	if more := len(n.Body) - digestListed; more > 0 {
		n.Body = append(n.Body[:digestListed], fmt.Sprintf("and %d more", more))
	}
	return n
}
