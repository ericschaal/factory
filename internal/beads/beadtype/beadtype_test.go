package beadtype

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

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

func TestMetadataString(t *testing.T) {
	b := &Bead{Metadata: map[string]json.RawMessage{
		"text":   json.RawMessage(`"value"`),
		"object": json.RawMessage(`{"a":1}`),
	}}
	for key, want := range map[string]string{"text": "value", "object": "", "absent": ""} {
		if got := b.MetadataString(key); got != want {
			t.Errorf("MetadataString(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestAdopts(t *testing.T) {
	if got := (&Bead{Labels: []string{"area:cli", Ready, AdoptLabel("feat/x")}}).Adopts(); got != "feat/x" {
		t.Errorf("Adopts() = %q", got)
	}
	if got := (&Bead{}).Adopts(); got != "" {
		t.Errorf("no branch: Adopts() = %q", got)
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

// TestDepUnmarshal decodes a dependency in each shape bd gives one: bd list
// gives the link, bd show the bead depended on.
func TestDepUnmarshal(t *testing.T) {
	cases := []struct {
		name, in string
		want     Dep
	}{
		{name: "bd list link", in: `{"issue_id":"t-b","depends_on_id":"t-a","type":"blocks","created_at":"2026-12-10T12:14:29Z","metadata":"{}"}`, want: Dep{DependsOn: "t-a", Type: "blocks"}},
		{name: "bd show bead", in: `{"id":"t-a","title":"A","status":"open","priority":2,"issue_type":"task","dependency_type":"blocks"}`, want: Dep{DependsOn: "t-a", Type: "blocks"}},
		{name: "link wins over bead fields", in: `{"id":"t-x","depends_on_id":"t-a","type":"parent-child","dependency_type":"blocks"}`, want: Dep{DependsOn: "t-a", Type: "parent-child"}},
		{name: "empty", in: `{}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var got Dep
			if err := json.Unmarshal([]byte(c.in), &got); err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Errorf("Dep = %+v, want %+v", got, c.want)
			}
		})
	}
}

// TestDepMarshal keeps the link shape bd list gives.
func TestDepMarshal(t *testing.T) {
	out, err := json.Marshal(Dep{DependsOn: "t-a", Type: "blocks"})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"depends_on_id":"t-a","type":"blocks"}`; string(out) != want {
		t.Errorf("Marshal = %s, want %s", out, want)
	}
}

func TestStatusAll(t *testing.T) {
	got := strings.Split(StatusAll, ",")
	want := []string{StatusOpen, StatusInProgress, StatusBlocked, StatusDeferred, StatusClosed}
	if !slices.Equal(got, want) {
		t.Errorf("StatusAll = %q, want each status once: %q", StatusAll, want)
	}
}
