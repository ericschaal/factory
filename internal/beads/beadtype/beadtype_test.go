package beadtype

import "testing"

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

func TestRisks(t *testing.T) {
	for _, c := range []struct {
		name   string
		labels []string
		want   int
	}{
		{"none", []string{"size:s"}, 0},
		{"ci workflows is the workflow allowance", []string{AllowWorkflows}, 1},
		{"two", []string{RiskLabel("stored-data"), RiskLabel("security")}, 2},
		{"unknown risk label ignored", []string{"risk:other"}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := RiskWords(c.labels); len(got) != c.want {
				t.Errorf("RiskWords(%v) = %v, want %d", c.labels, got, c.want)
			}
		})
	}
	if RiskLabel("ci-workflows") != AllowWorkflows || RiskLabel("security") != "risk:security" {
		t.Errorf("RiskLabel: %s %s", RiskLabel("ci-workflows"), RiskLabel("security"))
	}
}
