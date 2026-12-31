package dispatch

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

func TestLoadJob(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body         string
		directory, wantErr bool
		skill, model       string
	}{
		{name: "missing"},
		{name: "unreadable", directory: true, wantErr: true},
		{name: "invalid JSON", body: `{`, wantErr: true},
		{name: "no job", body: `{"model":"other:x"}`, wantErr: true},
		{name: "implement", body: `{"model":"other:x","implement":{"input":{"worktree":"tree"}}}`, skill: runrec.SkillImplement, model: "other:x"},
		{name: "review", body: `{"model":"other:y","review":{"input":{"worktree":"tree"}}}`, skill: runrec.SkillReview, model: "other:y"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := NewRepo(t.TempDir(), nil)
			path := jobPath(r, "run")
			if tc.directory {
				if err := os.MkdirAll(path, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if tc.body != "" {
				writeFile(t, path, tc.body)
			}
			j, model, err := loadJob(r, "run")
			if (err != nil) != tc.wantErr || model != tc.model {
				t.Errorf("model %q, error %v, want model %q, wantErr %v", model, err, tc.model, tc.wantErr)
			}
			if tc.skill == "" {
				if j != nil {
					t.Errorf("unexpected job: %+v", j)
				}
			} else if j == nil || j.skill() != tc.skill || j.workdir() != "tree" {
				t.Errorf("got %+v, want %s job in tree", j, tc.skill)
			}
		})
	}
}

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
			want: beads.Update{Status: "open", Remove: append([]string{beads.StageImplement, pipeline.Refined}, beadtype.Settled()...)},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// The bead as an implement run claimed it.
			b := &beads.Bead{Status: beads.StatusInProgress, Assignee: "run-1", Labels: []string{beads.StageImplement, pipeline.Refined}}
			got, _, err := actionUpdate(b, pipeline.State{}, c.act)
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
