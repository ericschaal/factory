package beads

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestShowNotFound runs Show on a stand-in bd that replays recorded output.
// testdata/show-not-found.json is the stdout of `bd show <unknown id> --json`
// at bd v1.3.4, which exits 1.
func TestShowNotFound(t *testing.T) {
	notFound, err := filepath.Abs("testdata/show-not-found.json")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name     string
		script   string
		notFound bool
		wantErr  bool
	}{
		{name: "bd reports an unknown id", script: "cat '" + notFound + "'; echo 'Issue t-x not found' >&2; exit 1", notFound: true, wantErr: true},
		{name: "empty result", script: "echo '[]'", notFound: true, wantErr: true},
		{name: "bd fails otherwise", script: "echo 'database is locked' >&2; exit 1", wantErr: true},
		{name: "bd fails with other json", script: `echo '{"error": "database is locked"}'; exit 1`, wantErr: true},
		{name: "bead exists", script: `echo '[{"id": "t-x"}]'`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "bd")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+c.script+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			b, err := (&Client{Bin: bin}).Show(t.Context(), "t-x")
			if (err != nil) != c.wantErr {
				t.Fatalf("Show = %v, %v; want error %v", b, err, c.wantErr)
			}
			if got := errors.Is(err, ErrNotFound); got != c.notFound {
				t.Errorf("Show error %v: errors.Is(ErrNotFound) = %v, want %v", err, got, c.notFound)
			}
		})
	}
}

// TestShowNotFoundRealBD checks the recorded output still matches the
// installed bd.
func TestShowNotFoundRealBD(t *testing.T) {
	for _, tool := range []string{"git", "bd"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " not on PATH")
		}
	}
	dir := t.TempDir()
	for _, args := range [][]string{{"git", "init", "-q"}, {"bd", "init", "--prefix", "t", "--quiet"}} {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	t.Cleanup(func() {
		cmd := exec.Command("bd", "dolt", "stop")
		cmd.Dir = dir
		cmd.Run()
	})
	if _, err := (&Client{Dir: dir}).Show(t.Context(), "t-nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Show(unknown id) error = %v, want ErrNotFound", err)
	}
}

func TestLabelGetters(t *testing.T) {
	cases := []struct {
		name   string
		labels []string
		stage  string
		area   string
		model  string
	}{
		{name: "no labels"},
		{
			name:   "stage among others",
			labels: []string{"area:cli", StageReview, "needs-human"},
			stage:  StageReview,
			area:   "cli",
		},
		{
			name:   "area value",
			labels: []string{"area:x"},
			area:   "x",
		},
		{
			name:   "model value",
			labels: []string{"model:opus"},
			model:  "opus",
		},
		{
			name:   "prefix text later in label is not matched",
			labels: []string{"x-stage:y", "x-area:y", "x-model:y"},
		},
		{
			name:   "first matching label wins",
			labels: []string{"model:opus", "model:sonnet"},
			model:  "opus",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := &Bead{Labels: c.labels}
			if got := b.Stage(); got != c.stage {
				t.Errorf("Stage() = %q, want %q", got, c.stage)
			}
			if got := b.Area(); got != c.area {
				t.Errorf("Area() = %q, want %q", got, c.area)
			}
			if got := b.ModelOverride(); got != c.model {
				t.Errorf("ModelOverride() = %q, want %q", got, c.model)
			}
		})
	}
}

func TestHas(t *testing.T) {
	cases := []struct {
		name   string
		labels []string
		label  string
		want   bool
	}{
		{name: "no labels", label: NeedsHuman, want: false},
		{name: "exact match", labels: []string{"area:cli", NeedsHuman}, label: NeedsHuman, want: true},
		{name: "prefix of a label", labels: []string{"stage:implement"}, label: "stage:", want: false},
		{name: "label is a prefix of the query", labels: []string{"stage"}, label: "stage:implement", want: false},
		{name: "substring of a label", labels: []string{"x-needs-human"}, label: NeedsHuman, want: false},
		{name: "case differs", labels: []string{"Needs-Human"}, label: NeedsHuman, want: false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := &Bead{Labels: c.labels}
			if got := b.Has(c.label); got != c.want {
				t.Errorf("Has(%q) with labels %q = %v, want %v", c.label, c.labels, got, c.want)
			}
		})
	}
}

func TestDraftLabels(t *testing.T) {
	b := &Bead{Labels: []string{"area:cli", Draft, DraftOf("c1"), DraftTo(StageCI), DraftFiled, DraftBranch("feat/x")}}
	if got := b.DraftBranch(); got != "feat/x" {
		t.Errorf("DraftBranch() = %q", got)
	}
	if got := b.DraftLabels(); len(got) != 5 || got[4] != DraftBranch("feat/x") {
		t.Errorf("DraftLabels() = %v", got)
	}
	if got := (&Bead{}).DraftBranch(); got != "" {
		t.Errorf("no draft: DraftBranch() = %q", got)
	}
}

func TestInPipeline(t *testing.T) {
	cases := []struct {
		name  string
		label string
		want  bool
	}{
		{"implement", StageImplement, true},
		{"ci", StageCI, true},
		{"review", StageReview, true},
		{"changes", StageChanges, true},
		{"merge", StageMerge, true},
		{"empty", "", false},
		{"needs-human", NeedsHuman, false},
		{"unknown stage", "stage:shipped", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := InPipeline(c.label); got != c.want {
				t.Errorf("InPipeline(%q) = %v, want %v", c.label, got, c.want)
			}
		})
	}
}
