package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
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
	charter, _ := os.ReadFile(charterPath(r.Path))
	b := contract.Brief{Purpose: strings.TrimSpace(string(charter)), Goals: []contract.Goal{}}
	if b.Purpose == "" {
		return b, nil
	}
	if err := storeBrief(ctx, r, b); err != nil {
		return contract.Brief{}, err
	}
	_ = r.Log.Add(events.Event{Event: events.BriefMigrated, Detail: filepath.Join(".factory", "charter.md")})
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
	_ = r.Log.Add(events.Event{Event: events.BriefUpdated, Detail: string(out)})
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
