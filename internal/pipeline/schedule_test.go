package pipeline

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/runrec"
)

func TestSchedule(t *testing.T) {
	impl := func(id, area string, prio int) Candidate {
		b := bead(id, beadtype.StageImplement, "area:"+area)
		b.Priority = prio
		return Candidate{Bead: b, Start: Start{Mode: "new"}}
	}
	rev := Candidate{Bead: bead("r", beadtype.StageReview, "area:ui"), Start: Start{Mode: "review"}}
	got := Schedule([]Candidate{impl("i1", "ui", 0), impl("i2", "api", 1), impl("i3", "db", 2), rev}, map[string]string{"db": "d1"}, Slots{Global: 3, Repo: 3})
	var ids []string
	for _, c := range got {
		ids = append(ids, c.Bead.ID)
	}
	// review first; i1 shares the review's area; i3's area is busy.
	if strings.Join(ids, ",") != "r,i2" {
		t.Fatalf("got %v", ids)
	}
	if len(Schedule([]Candidate{rev}, nil, Slots{Global: 0, Repo: 3})) != 0 {
		t.Fatal("global cap")
	}
}

// Refinement's beads fill free slots when nothing else waits, and keep one
// run going while the lead's work waits.
func TestScheduleRefined(t *testing.T) {
	cand := func(id string, prio int, labels ...string) Candidate {
		b := bead(id, beadtype.StageImplement, labels...)
		b.Priority = prio
		return Candidate{Bead: b, Start: Start{Mode: "new"}}
	}
	ids := func(cs []Candidate) string {
		var out []string
		for _, c := range cs {
			out = append(out, c.Bead.ID)
		}
		return strings.Join(out, ",")
	}
	r1, r2, r3 := cand("r1", 1, Refined), cand("r2", 1, Refined), cand("r3", 1, Refined)
	lead := cand("lead", 2)
	cases := []struct {
		name  string
		cands []Candidate
		slots Slots
		want  string
	}{
		{"idle: every slot", []Candidate{r1, r2, r3}, Slots{Global: 3, Repo: 3}, "r1,r2,r3"},
		{"the lead waits: one refined", []Candidate{r1, r2, lead}, Slots{Global: 3, Repo: 3}, "r1,lead"},
		{"the lead waits, one refined running: none", []Candidate{r1, lead}, Slots{Global: 3, Repo: 3, Refined: 1}, "lead"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ids(Schedule(c.cands, nil, c.slots)); got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
		})
	}
}

func TestBusyAreas(t *testing.T) {
	mk := func(id, stage, status, area string) beadtype.Bead {
		b := bead(id, stage, "area:"+area)
		b.Status = status
		return *b
	}
	bs := []beadtype.Bead{
		mk("open-ci", beadtype.StageCI, "open", "ci"),
		mk("blocked-review", beadtype.StageReview, "blocked", "lead"),
		mk("held-merge", beadtype.StageMerge, "in_progress", "held"),
		mk("blocked-changes", beadtype.StageChanges, "blocked", "changes"),
		mk("z-two", beadtype.StageCI, "open", "two"),
		mk("a-two", beadtype.StageReview, "blocked", "two"),
		mk("blocked-implement", beadtype.StageImplement, "blocked", "noPR"),
		mk("open-implement", beadtype.StageImplement, "open", "queued"),
		mk("closed-merge", beadtype.StageMerge, "closed", "done"),
		mk("unstaged", "", "blocked", "unplanned"),
		{ID: "no-area", Status: "blocked", Labels: []string{beadtype.StageReview}},
	}
	want := map[string]string{"ci": "open-ci", "lead": "blocked-review", "held": "held-merge", "changes": "blocked-changes", "two": "a-two"}
	got := BusyAreas(bs)
	if !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	for _, c := range []struct {
		name string
		b    beadtype.Bead
		want string
	}{
		{"a working run holds its area", beadtype.Bead{ID: "run-impl", Status: "in_progress", Assignee: runrec.RunPrefix + "7", Labels: []string{beadtype.StageImplement, "area:queued"}}, "run-impl"},
		{"held by hand at implement holds nothing", beadtype.Bead{ID: "hand-impl", Status: "in_progress", Assignee: "eric", Labels: []string{beadtype.StageImplement, "area:queued"}}, ""},
		{"a working run keeps the lowest holder", beadtype.Bead{ID: "zz-run", Status: "in_progress", Assignee: runrec.RunPrefix + "7", Labels: []string{beadtype.StageImplement, "area:two"}}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := AreaHolders(append(slices.Clone(bs), c.b))
			w := maps.Clone(want)
			if c.want != "" {
				w[c.b.Area()] = c.want
			}
			if !maps.Equal(got, w) {
				t.Errorf("got %v, want %v", got, w)
			}
		})
	}
}

func TestAreaWait(t *testing.T) {
	holders := map[string]string{"ui": "f-held"}
	for _, c := range []struct {
		name string
		b    *beadtype.Bead
		want string
	}{
		{"new work in a held area", bead("f-new", beadtype.StageImplement, "area:ui"), "f-held"},
		{"new work in a free area", bead("f-new", beadtype.StageImplement, "area:api"), ""},
		{"no area", bead("f-new", beadtype.StageImplement), ""},
		{"the holder itself", bead("f-held", beadtype.StageImplement, "area:ui"), ""},
		{"a review keeps its own PR going", bead("f-rev", beadtype.StageReview, "area:ui"), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := AreaWait(c.b, holders); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// New work starts in queue order: lowest place first, whatever its
// priority; a bead with no place yet goes after the placed ones.
func TestScheduleQueueOrder(t *testing.T) {
	cand := func(id string, prio int, tag int64) Candidate {
		b := bead(id, beadtype.StageImplement)
		b.Priority = prio
		if tag > 0 {
			raw, _ := json.Marshal(State{V: StateVersion, Place: &runrec.Place{Tag: tag, Priority: prio}})
			b.Metadata = map[string]json.RawMessage{beadtype.MetaKey: raw}
		}
		return Candidate{Bead: b, Start: Start{Mode: "new"}}
	}
	got := Schedule([]Candidate{cand("p0", 0, 9), cand("none", 0, 0), cand("p4", 4, 4), cand("p2", 2, 9)}, nil, Slots{Global: 4, Repo: 4})
	var ids []string
	for _, c := range got {
		ids = append(ids, c.Bead.ID)
	}
	if strings.Join(ids, ",") != "p4,p0,p2,none" {
		t.Errorf("got %v, want p4,p0,p2,none", ids)
	}
}
