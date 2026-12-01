package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/notify"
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

const digestPrompt = `You write the factory's daily digest for %s, from its event log for %s only.
Write one page of Markdown with these sections, in this order, and nothing else:

## Shipped
Merged PRs and closed epics, with links.
## Waiting on Eric
Open escalations, oldest first.
## Stuck
Beads with repeated failures or no progress in 24 hours, and why.
## In flight
What is being worked on now.
## Numbers
Beads closed, runs, escalation rate, time paused by usage limits.

Use only what the events show; never guess. A section with nothing in it says "None."

Events (JSON lines):
%s`

func (d *Dispatcher) writeDigest(ctx context.Context, r *Repo, day time.Time) {
	evs, err := events.Read(events.Path(r.Path))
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
	text, err := d.Backend.Ask(ctx, r.Path, r.Cfg.Models.Helper,
		fmt.Sprintf(digestPrompt, r.Name, day.Format("Mon Jan 2 2006"), strings.Join(lines, "\n")))
	if err != nil {
		d.logf("%s digest: %v", r.Name, err)
		return
	}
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
	d.send(ctx, notify.Message{Text: oneLine(text, 4000)})
}
