package dispatch

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/pipeline"
)

// linePath is where repo's merge line snapshot is kept, beside its event log.
func linePath(repo string) string {
	return filepath.Join(filepath.Dir(events.Path(repo)), "mergeline.json")
}

// loadLine reads repo's merge line snapshot; nil when there is none, it
// cannot be read, or it is not a whole snapshot of this version.
func loadLine(repo string) *pipeline.LineSnapshot {
	b, err := os.ReadFile(linePath(repo))
	if err != nil {
		return nil
	}
	var s pipeline.LineSnapshot
	if json.Unmarshal(b, &s) != nil || !s.Valid() {
		return nil
	}
	return &s
}

// saveLine stores s as repo's merge line snapshot, atomically, when it is
// due (pipeline.LineSnapshotDue).
func saveLine(repo string, s pipeline.LineSnapshot) error {
	if !pipeline.LineSnapshotDue(loadLine(repo), s) {
		return nil
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	path := linePath(repo)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
