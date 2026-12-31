package dispatch

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/pipeline"
)

func TestCloseOutWaitingReadFailures(t *testing.T) {
	var out bytes.Buffer
	gh := &digestPRGitHub{
		errs: map[string]error{"42": errors.New("github offline")},
		prs:  map[string]*github.PR{"43": {State: github.PROpen}},
	}
	r := &Repo{Name: "demo", GH: gh}
	d := &Dispatcher{Out: &out}
	waiting := func(id, pr string) beads.Bead {
		raw, err := json.Marshal(pipeline.State{V: pipeline.StateVersion, PR: pr})
		if err != nil {
			t.Fatal(err)
		}
		return beads.Bead{ID: id, Labels: []string{beads.StageCI}, Metadata: map[string]json.RawMessage{beads.MetaKey: raw}}
	}
	bad := waiting("t-1", "41")
	bad.Metadata[beads.MetaKey] = json.RawMessage(`"bad"`)
	d.closeOutWaiting(t.Context(), r, []beads.Bead{bad, waiting("t-2", "42"), waiting("t-3", ""), waiting("t-4", "43")})
	if !slices.Equal(gh.prCalls, []string{"42", "43"}) {
		t.Errorf("PR reads = %v, want [42 43]", gh.prCalls)
	}
	log := out.String()
	if !strings.Contains(log, "demo t-1: waiting PR state:") || !strings.Contains(log, pipeline.ErrStateUnreadable.Error()) ||
		!strings.Contains(log, "demo t-2: read waiting PR 42: github offline") || strings.Count(log, "\n") != 2 {
		t.Errorf("want only the two failed reads logged, got:\n%s", log)
	}
}
