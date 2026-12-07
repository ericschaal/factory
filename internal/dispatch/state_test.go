package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/pipeline"
)

func TestRepoRead(t *testing.T) {
	validState, err := json.Marshal(pipeline.State{V: pipeline.StateVersion, PR: "https://github.com/o/r/pull/7"})
	if err != nil {
		t.Fatal(err)
	}
	validBead, err := json.Marshal([]beads.Bead{{
		ID:       "t-1",
		Title:    "Test bead",
		Status:   "open",
		Metadata: map[string]json.RawMessage{beads.MetaKey: validState},
	}})
	if err != nil {
		t.Fatal(err)
	}
	corruptBead, err := json.Marshal([]beads.Bead{{
		ID:       "t-2",
		Title:    "Corrupt bead",
		Status:   "open",
		Metadata: map[string]json.RawMessage{beads.MetaKey: json.RawMessage(`"not-an-object"`)},
	}})
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name     string
		script   string
		wantPR   string
		wantErr  bool
		wantWrap error
	}{
		{
			name:   "valid",
			script: "#!/bin/sh\ncat <<'EOF'\n" + string(validBead) + "\nEOF\n",
			wantPR: "https://github.com/o/r/pull/7",
		},
		{
			name:    "show error",
			script:  "#!/bin/sh\necho broken >&2\nexit 1\n",
			wantErr: true,
		},
		{
			name:     "unreadable state",
			script:   "#!/bin/sh\ncat <<'EOF'\n" + string(corruptBead) + "\nEOF\n",
			wantErr:  true,
			wantWrap: pipeline.ErrStateUnreadable,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "bd")
			if err := os.WriteFile(bin, []byte(tc.script), 0o755); err != nil {
				t.Fatal(err)
			}
			r := &Repo{Name: "demo", Path: dir, BD: &beads.Client{Dir: dir, Bin: bin}}
			b, s, err := r.read(context.Background(), "t-1")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("read succeeded (%+v, %+v), want error", b, s)
				}
				if tc.wantWrap != nil && !errors.Is(err, tc.wantWrap) {
					t.Errorf("err = %v, want %v", err, tc.wantWrap)
				}
				return
			}
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if b.ID != "t-1" || s.PR != tc.wantPR {
				t.Errorf("read = (%+v, %+v), want id t-1 and PR %q", b, s, tc.wantPR)
			}
		})
	}
}
