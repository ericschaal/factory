package dispatch

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/pipeline"
)

func TestActionUpdate(t *testing.T) {
	cases := []struct {
		name string
		act  pipeline.Action
		want beads.Update
	}{
		{
			name: "move",
			act:  pipeline.Move{From: beads.StageImplement, To: beads.StageCI},
			want: beads.Update{Status: "open", Remove: []string{beads.StageImplement}, Add: []string{beads.StageCI}},
		},
		{
			name: "escalate",
			act:  pipeline.Escalate{},
			want: beads.Update{Status: "blocked", Add: []string{beads.NeedsHuman}},
		},
		{
			name: "hand up",
			act:  pipeline.HandUp{Stage: beads.StageImplement},
			want: beads.Update{Status: "open", Add: []string{beads.TierAdvanced}},
		},
		{
			name: "reshape",
			act:  pipeline.Reshape{Stage: beads.StageImplement, Reason: "spec is stale"},
			want: beads.Update{Status: "open", Remove: append([]string{beads.StageImplement, pipeline.Refined}, beads.Settled()...)},
		},
		{
			name: "wait",
			act:  pipeline.Wait{},
			want: beads.Update{Status: "open"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// The bead as an implement run claimed it.
			b := &beads.Bead{Status: beads.StatusInProgress, Assignee: "run-1", Labels: []string{beads.StageImplement, pipeline.Refined}}
			got, err := actionUpdate(b, pipeline.State{}, c.act)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("actionUpdate(%T) = %+v, want %+v", c.act, got, c.want)
			}
		})
	}
}

func TestWriteRunFiles(t *testing.T) {
	r := &Repo{Name: "demo", Path: t.TempDir()}
	want := map[string]string{
		"brief.md": "# Brief\nhello\n",
		"job.json": `{"skill":"implement-bead"}`,
	}
	if err := writeRunFiles(r, "run-1", want); err != nil {
		t.Fatalf("writeRunFiles: %v", err)
	}
	for name, body := range want {
		got, err := os.ReadFile(filepath.Join(runDir(r, "run-1"), name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if string(got) != body {
			t.Errorf("%s = %q, want %q", name, got, body)
		}
	}
}
