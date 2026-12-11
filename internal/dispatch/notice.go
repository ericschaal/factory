package dispatch

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/notify"
)

type pendingNotice struct {
	Event    events.Event     `json:"event"`
	Message  notify.Message   `json:"message"`
	Question *pendingQuestion `json:"question,omitempty"`
}

type pendingQuestion struct {
	Stage string `json:"stage"`
	ID    string `json:"id"`
	Asked bool   `json:"asked"`
}

func noticeDir(r *Repo) string { return filepath.Join(runsDir(r), "notices") }

func noticePath(r *Repo, ev events.Event) string {
	key := sha256.Sum256([]byte(ev.DedupKey()))
	return filepath.Join(noticeDir(r), fmt.Sprintf("%x.json", key))
}

// noticeOnce saves the message before recording the event. The event keeps
// its existing identity across upgrades, and a pending file carries delivery
// across dispatcher restarts.
func (d *Dispatcher) noticeOnce(ctx context.Context, r *Repo, ev events.Event, n notify.Notice) {
	if r.Log.Seen(ev.Bead, ev.Event, ev.Detail) {
		return
	}
	d.queueNotice(ctx, r, pendingNotice{Event: ev, Message: n.Message()})
}

func (d *Dispatcher) queueNotice(ctx context.Context, r *Repo, notice pendingNotice) {
	ev := notice.Event
	if _, disabled := d.Notifier.(notify.Noop); disabled {
		if _, err := r.Log.Once(ev); err != nil {
			d.logf("%s: record notice %s: %v", r.Name, ev.Event, err)
		}
		return
	}

	path := noticePath(r, ev)
	if _, err := os.Stat(path); err == nil {
		return // retryNotices will also record the event if the dispatcher stopped before it could.
	} else if !errors.Is(err, os.ErrNotExist) {
		d.logf("%s: read notice %s: %v", r.Name, ev.Event, err)
		return
	}
	if err := saveNotice(path, notice); err != nil {
		d.logf("%s: save notice %s: %v", r.Name, ev.Event, err)
		return
	}
	d.deliverNotice(ctx, r, path, notice, false)
}

func saveNotice(path string, n pendingNotice) error {
	body, err := json.Marshal(n)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".pending-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(body)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func (d *Dispatcher) deliverNotice(ctx context.Context, r *Repo, path string, n pendingNotice, retry bool) {
	if _, err := r.Log.Once(n.Event); err != nil {
		d.logf("%s: record notice %s: %v", r.Name, n.Event.Event, err)
		return
	}
	deliver := true
	if retry && n.Question != nil {
		var err error
		deliver, err = questionStillWaiting(ctx, r, n.Event, *n.Question)
		if err != nil {
			d.logf("%s: check question for notice %s: %v", r.Name, n.Event.Bead, err)
			return
		}
	}
	if deliver {
		if err := d.Notifier.Send(ctx, n.Message); err != nil {
			d.logf("%s: send notice %s: %v", r.Name, n.Event.Event, err)
			return
		}
	}
	if err := os.Remove(path); err != nil {
		d.logf("%s: acknowledge notice %s: %v", r.Name, n.Event.Event, err)
	}
}

func questionStillWaiting(ctx context.Context, r *Repo, ev events.Event, q pendingQuestion) (bool, error) {
	b, err := r.BD.Show(ctx, ev.Bead)
	if errors.Is(err, beads.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if b.Status != beads.StatusBlocked || !b.Has(beads.NeedsHuman) || b.Has(beads.DropRequested) || b.Stage() != q.Stage {
		return false, nil
	}
	s, err := r.state(ctx, b)
	if err != nil {
		return false, err
	}
	if s.QuestionID() != q.ID {
		return false, nil
	}
	if q.Asked && q.ID != "" && s.AnsweredQuestion == q.ID {
		return false, nil
	}
	// A questionless escalation leaves the most recent question in place.
	// Use the latest recorded move to tell whether this notice was superseded.
	return q.Asked || !s.Updated.After(ev.Time), nil
}

// retryNotices gives retries one shared budget per tick so a Telegram outage
// does not stall the dispatcher as the queue grows.
func (d *Dispatcher) retryNotices(ctx context.Context) {
	if _, disabled := d.Notifier.(notify.Noop); disabled {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for _, r := range d.Repos {
		items, err := os.ReadDir(noticeDir(r))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			d.logf("%s: read pending notices: %v", r.Name, err)
			continue
		}
		for _, item := range items {
			if ctx.Err() != nil {
				return
			}
			if !strings.HasSuffix(item.Name(), ".json") {
				continue
			}
			path := filepath.Join(noticeDir(r), item.Name())
			body, err := os.ReadFile(path)
			var n pendingNotice
			if err == nil {
				err = json.Unmarshal(body, &n)
			}
			if err != nil {
				d.logf("%s: read pending notice %s: %v", r.Name, item.Name(), err)
				continue
			}
			d.deliverNotice(ctx, r, path, n, true)
		}
	}
}
