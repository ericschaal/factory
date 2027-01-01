package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/schema"
)

// BriefSchema is the JSON Schema of a product brief.
var BriefSchema = schema.For[contract.Brief]()

// BriefKey is where a repo's product brief is kept, in its beads' key-value
// store: outside the repo's tree, so no pull request can change it.
const BriefKey = "factory.brief"

// charterPath is where a repo kept its charter before the product brief. It
// is read once, into a brief that was never set, and never after.
func charterPath(repo string) string { return filepath.Join(repo, ".factory", "charter.md") }

// LoadBrief returns r's product brief. While none was ever set, a non-empty
// .factory/charter.md becomes its purpose, stored, so the charter is read
// once; a brief the lead cleared stays cleared.
func LoadBrief(ctx context.Context, r *Repo) (contract.Brief, error) {
	raw, found, err := r.BD.KVGet(ctx, BriefKey)
	if err != nil {
		return contract.Brief{}, fmt.Errorf("read the product brief: %w", err)
	}
	if found {
		var b contract.Brief
		if err := json.Unmarshal([]byte(raw), &b); err != nil {
			return contract.Brief{}, fmt.Errorf("the product brief: %w", err)
		}
		return b, nil
	}
	charter, err := os.ReadFile(charterPath(r.Path))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return contract.Brief{}, fmt.Errorf("read the legacy charter: %w", err)
	}
	b := contract.Brief{Purpose: strings.TrimSpace(string(charter)), Goals: []contract.Goal{}}
	if b.Purpose == "" {
		return b, nil
	}
	if err := storeBrief(ctx, r, b); err != nil {
		return contract.Brief{}, err
	}
	recordEvent(r.logf, r, events.Event{Event: events.BriefMigrated, Detail: filepath.Join(".factory", "charter.md")})
	return b, nil
}

// SaveBrief checks the brief and stores it as r's, saying what changed.
func SaveBrief(ctx context.Context, r *Repo, raw []byte) (string, error) {
	var b contract.Brief
	if err := json.Unmarshal(raw, &b); err != nil {
		return "", fmt.Errorf("the brief is not valid JSON: %w", err)
	}
	if b.Goals == nil {
		b.Goals = []contract.Goal{}
	}
	if err := b.Check(); err != nil {
		return "", fmt.Errorf("the brief was rejected; nothing was written. Fix every error and set it again:\n%w", err)
	}
	if err := storeBrief(ctx, r, b); err != nil {
		return "", err
	}
	out, _ := json.Marshal(b)
	recordEvent(r.logf, r, events.Event{Event: events.BriefUpdated, Detail: string(out)})
	return "Stored. Refinement reads it from its next round:\n\n" + b.Render(), nil
}

// briefPrint is the brief as the refinement fingerprint takes it.
func briefPrint(b contract.Brief) string {
	if b.Empty() {
		return ""
	}
	out, _ := json.Marshal(b)
	return string(out)
}

func storeBrief(ctx context.Context, r *Repo, b contract.Brief) error {
	out, err := json.Marshal(b)
	if err != nil {
		return err
	}
	if err := r.BD.KVSet(ctx, BriefKey, string(out)); err != nil {
		return fmt.Errorf("store the product brief: %w", err)
	}
	return nil
}

// NotYetKey is where the lead's Not yet answers on idle goals are kept, as
// the time of each by goal id, next to the brief.
const NotYetKey = "factory.goal-notyet"

// IdleGoals are r's goals the lead is asked about at now
// (pipeline.IdleGoals).
func IdleGoals(ctx context.Context, r *Repo, now time.Time) ([]contract.Goal, error) {
	brief, err := LoadBrief(ctx, r)
	if err != nil || len(brief.Goals) == 0 {
		return nil, err
	}
	all, err := r.BD.List(ctx, beads.StatusAll, "")
	if err != nil {
		return nil, err
	}
	notYet, err := loadNotYet(ctx, r)
	if err != nil {
		return nil, err
	}
	return pipeline.IdleGoals(all, brief, notYet, now), nil
}

// GoalDone is the lead's Done on idle goal id at now: it is removed from the
// stored brief, the other goals kept in order. A goal that is not idle any
// more is refused, so a late answer changes nothing.
func GoalDone(ctx context.Context, r *Repo, id string, now time.Time) (string, error) {
	g, err := idleGoal(ctx, r, id, now)
	if err != nil {
		return "", err
	}
	brief, err := LoadBrief(ctx, r)
	if err != nil {
		return "", err
	}
	brief, ok := pipeline.WithoutGoal(brief, g.ID)
	if !ok {
		return "", fmt.Errorf("the brief has no goal %s any more", id)
	}
	if err := storeBrief(ctx, r, brief); err != nil {
		return "", err
	}
	out, _ := json.Marshal(brief)
	recordEvent(r.logf, r, events.Event{Event: events.BriefUpdated, Detail: string(out)})
	return fmt.Sprintf("Goal %s is done: removed from the brief.", id), nil
}

// GoalNotYet is the lead's Not yet on idle goal id at now: they are asked
// again once it has been idle pipeline.GoalIdleFor more.
func GoalNotYet(ctx context.Context, r *Repo, id string, now time.Time) (string, error) {
	if _, err := idleGoal(ctx, r, id, now); err != nil {
		return "", err
	}
	notYet, err := loadNotYet(ctx, r)
	if err != nil {
		return "", err
	}
	notYet[id] = now
	out, _ := json.Marshal(notYet)
	if err := r.BD.KVSet(ctx, NotYetKey, string(out)); err != nil {
		return "", fmt.Errorf("store the answer: %w", err)
	}
	recordEvent(r.logf, r, events.Event{Event: events.GoalNotYet, Detail: id})
	return fmt.Sprintf("Goal %s stays; you are asked again in a week.", id), nil
}

// idleGoal is goal id, provided the lead is asked about it at now.
func idleGoal(ctx context.Context, r *Repo, id string, now time.Time) (contract.Goal, error) {
	idle, err := IdleGoals(ctx, r, now)
	if err != nil {
		return contract.Goal{}, err
	}
	for _, g := range idle {
		if g.ID == id {
			return g, nil
		}
	}
	return contract.Goal{}, fmt.Errorf("goal %s is not waiting on you: it has open work, closed work in the last week, an answer already, or is gone from the brief", id)
}

func loadNotYet(ctx context.Context, r *Repo) (map[string]time.Time, error) {
	notYet := map[string]time.Time{}
	raw, found, err := r.BD.KVGet(ctx, NotYetKey)
	if err != nil {
		return nil, fmt.Errorf("read the goal answers: %w", err)
	}
	if found {
		if err := json.Unmarshal([]byte(raw), &notYet); err != nil {
			return nil, fmt.Errorf("the goal answers: %w", err)
		}
	}
	return notYet, nil
}
