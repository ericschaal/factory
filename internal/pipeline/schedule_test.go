package pipeline

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/runrec"
)

func TestResolveTart(t *testing.T) {
	images := map[string]string{"xcode-26": "factory-ios-26", "xcode-27": "factory-ios-27"}
	for _, tt := range []struct {
		alias, local string
		bad          bool
	}{
		{"", "", false}, {"xcode-26", "factory-ios-26", false}, {"xcode-27", "factory-ios-27", false},
		{"factory-ios-26", "", true}, {"personal-mac", "", true}, {"registry/project:tag", "", true},
	} {
		got, err := ResolveTart(tt.alias, images)
		if got != tt.local || (err != nil) != tt.bad {
			t.Errorf("alias %q resolved to %q, err=%v", tt.alias, got, err)
		}
	}
}

func TestTartRouting(t *testing.T) {
	for _, tt := range []struct {
		image, skill string
		want         bool
	}{
		{"", runrec.SkillImplement, false}, {"", runrec.SkillReview, false},
		{"factory-ios-27", runrec.SkillImplement, true}, {"factory-ios-27", runrec.SkillReview, true},
		{"factory-ios-27", runrec.SkillPlan, false}, {"factory-ios-27", "refine-backlog", false},
		{"factory-ios-27", "audit", false}, {"factory-ios-27", "", false},
	} {
		if got := UsesTart(tt.image, tt.skill); got != tt.want {
			t.Errorf("uses Tart for (%q, %q) = %v", tt.image, tt.skill, got)
		}
	}
}

func TestTartCapacity(t *testing.T) {
	build := Candidate{Bead: bead("b", beadtype.StageImplement, "area:a"), Start: Start{Mode: contract.ModeNew}}
	review := Candidate{Bead: bead("r", beadtype.StageReview, "area:b"), Start: Start{Mode: contract.ModeReview}}
	for _, tt := range []struct {
		name  string
		slots Slots
		want  int
	}{
		{"Docker", Slots{Global: 2, Repo: 2}, 2},
		{"one Mac", Slots{Global: 2, Repo: 2, TartCap: 1}, 1},
		{"Mac busy elsewhere", Slots{Global: 2, Repo: 2, TartCap: 1, TartBusy: 1}, 0},
		{"global binds", Slots{Global: 1, Repo: 2, TartCap: 2}, 1},
		{"repo binds", Slots{Global: 2, Repo: 1, TartCap: 2}, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, paths := range []bool{false, true} {
				got := PickStarts(Tick{Candidates: []Candidate{build, review}, Ready: map[string]bool{"b": true, "r": true}, Slots: tt.slots, Paths: paths})
				if len(got.Picks) != tt.want || tt.want > 0 && got.Picks[0].Bead.ID != "r" {
					t.Errorf("paths=%v, got %v", paths, got.Picks)
				}
			}
		})
	}
}

func TestSchedule(t *testing.T) {
	impl := func(id, area string, prio int) Candidate {
		b := bead(id, beadtype.StageImplement, "area:"+area)
		b.Priority = prio
		return Candidate{Bead: b, Start: Start{Mode: "new"}}
	}
	rev := Candidate{Bead: bead("r", beadtype.StageReview, "area:ui"), Start: Start{Mode: "review"}}
	got := Schedule([]Candidate{impl("i1", "ui", 0), impl("i2", "api", 1), impl("i3", "db", 2), rev}, map[string]string{"area:db": "d1"}, Slots{Global: 3, Repo: 3})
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

func TestBusyWork(t *testing.T) {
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
	want := map[string]string{"area:ci": "open-ci", "area:lead": "blocked-review", "area:held": "held-merge", "area:changes": "blocked-changes", "area:two": "a-two"}
	got := BusyWork(bs)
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
			got := WorkHolders(append(slices.Clone(bs), c.b))
			w := maps.Clone(want)
			if c.want != "" {
				w["area:"+c.b.Area()] = c.want
			}
			if !maps.Equal(got, w) {
				t.Errorf("got %v, want %v", got, w)
			}
		})
	}
}

func TestWorkWait(t *testing.T) {
	holders := map[string]string{"area:ui": "f-held"}
	for _, c := range []struct {
		name string
		b    *beadtype.Bead
		want string
	}{
		{"new work in a held area", bead("f-new", beadtype.StageImplement, "area:ui"), "f-held"},
		{"new work in a free area", bead("f-new", beadtype.StageImplement, "area:api"), ""},
		{"no area", bead("f-new", beadtype.StageImplement), ""},
		{"the holder itself", bead("f-held", beadtype.StageImplement, "area:ui"), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := workWait(c.b, holders, false).Holder; got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// New work starts in the order it was filed, whatever its priority: fair
// share is decided when it joins the queue.
func TestScheduleQueueOrder(t *testing.T) {
	cand := func(id string, prio, filed int) Candidate {
		b := bead(id, beadtype.StageImplement)
		b.Priority, b.CreatedAt = prio, time.Date(2026, 12, 1, filed, 0, 0, 0, time.UTC)
		return Candidate{Bead: b, Start: Start{Mode: "new"}}
	}
	got := Schedule([]Candidate{cand("p0", 0, 3), cand("p4", 4, 1), cand("p2", 2, 2)}, nil, Slots{Global: 4, Repo: 4})
	var ids []string
	for _, c := range got {
		ids = append(ids, c.Bead.ID)
	}
	if strings.Join(ids, ",") != "p4,p2,p0" {
		t.Errorf("got %v, want p4,p2,p0", ids)
	}
}

func TestStartOrder(t *testing.T) {
	at := func(h int) time.Time { return time.Date(2026, 12, 1, h, 0, 0, 0, time.UTC) }
	b := func(id, stage string, prio, filed int) *beadtype.Bead {
		x := bead(id, stage)
		x.Priority, x.CreatedAt = prio, at(filed)
		return x
	}
	for _, tt := range []struct {
		name string
		a, b *beadtype.Bead
		want int
	}{
		{"a review before changes", b("r", beadtype.StageReview, 4, 5), b("c", beadtype.StageChanges, 0, 1), -1},
		{"changes before new work", b("c", beadtype.StageChanges, 4, 5), b("n", beadtype.StageImplement, 0, 1), -1},
		{"new work in the order it was filed, whatever its priority", b("n1", beadtype.StageImplement, 4, 1), b("n2", beadtype.StageImplement, 0, 2), -1},
		{"filed later starts later", b("n2", beadtype.StageImplement, 0, 2), b("n1", beadtype.StageImplement, 4, 1), 1},
		{"filed together: by id", b("n-a", beadtype.StageImplement, 2, 1), b("n-b", beadtype.StageImplement, 2, 1), -1},
		{"the same bead", b("n", beadtype.StageImplement, 2, 1), b("n", beadtype.StageImplement, 2, 1), 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := StartOrder(tt.a, tt.b); got != tt.want {
				t.Errorf("StartOrder = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestSchedulePaths(t *testing.T) {
	candidate := func(id, stage, area, mode string, paths ...string) Candidate {
		b := bead(id, stage, "area:"+area)
		raw, err := json.Marshal(State{V: StateVersion, WritePaths: paths})
		if err != nil {
			t.Fatal(err)
		}
		b.Metadata = map[string]json.RawMessage{beadtype.MetaKey: raw}
		return Candidate{Bead: b, Start: Start{Mode: mode}}
	}
	holder := candidate("held", beadtype.StageReview, "web", "review", "shared.go")
	holder.Bead.Status = beadtype.StatusBlocked
	same := candidate("same", beadtype.StageImplement, "go", "new", "shared.go")
	work := candidate("work", beadtype.StageImplement, "board", "new", "board.go")
	next := candidate("next", beadtype.StageImplement, "other", "new", "board.go")
	next.Bead.CreatedAt = work.Bead.CreatedAt.Add(time.Second)
	legacy := candidate("legacy", beadtype.StageImplement, "web", "new")
	for _, c := range []struct {
		name      string
		cands     []Candidate
		holders   map[string]string
		pathAware bool
		want      []string
		waits     map[string]WorkWait
	}{
		{name: "human wait keeps its paths while disjoint work starts", cands: []Candidate{same, work, legacy},
			holders: BusyWork([]beadtype.Bead{*holder.Bead}), pathAware: true, want: []string{"work"},
			waits: map[string]WorkWait{"same": {Resource: "path:shared.go", Holder: "held"}}},
		{name: "shadow leaves area-only scheduling in effect", cands: []Candidate{same, work, legacy},
			holders: BusyWork([]beadtype.Bead{*holder.Bead}), want: []string{"same", "work"}},
		{name: "closed work releases the reservation", cands: []Candidate{same, work}, pathAware: true,
			holders: BusyWork([]beadtype.Bead{{ID: holder.Bead.ID, Status: beadtype.StatusClosed, Labels: holder.Bead.Labels, Metadata: holder.Bead.Metadata}}),
			want:    []string{"same", "work"}},
		{name: "picks in the same tick reserve their files", cands: []Candidate{work, next}, pathAware: true, want: []string{"work"},
			waits: map[string]WorkWait{"next": {Resource: "path:board.go", Holder: "work"}}},
		{name: "review can make progress on an existing PR", cands: []Candidate{holder, same}, pathAware: true, want: []string{"held"},
			waits: map[string]WorkWait{"same": {Resource: "path:shared.go", Holder: "held"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			slots := Slots{Global: 3, Repo: 2}
			var picks []Candidate
			var waits map[string]WorkWait
			if c.pathAware {
				picks, waits = SchedulePaths(c.cands, c.holders, slots)
			} else {
				picks = Schedule(c.cands, c.holders, slots)
			}
			var ids []string
			for _, p := range picks {
				ids = append(ids, p.Bead.ID)
			}
			if !slices.Equal(ids, c.want) || !maps.Equal(waits, c.waits) {
				t.Fatalf("picks %v waits %v, want %v and %v", ids, waits, c.want, c.waits)
			}
		})
	}
}

func TestWorkPaths(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state State
		want  []string
	}{
		{name: "estimated", state: State{WritePaths: []string{"planned.go"}}, want: []string{"planned.go"}},
		{name: "observed", state: State{ObservedPaths: []string{"actual.go"}}, want: []string{"actual.go"}},
		{
			name: "combined",
			state: State{
				WritePaths:    []string{"planned.go", "both.go"},
				ObservedPaths: []string{"actual.go", "both.go"},
			},
			want: []string{"planned.go", "actual.go", "both.go"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &beadtype.Bead{ID: "work", Metadata: stateMeta(tc.state)}
			held := map[string]string{}
			holdWork(held, b, true)
			want := map[string]string{}
			for _, path := range tc.want {
				key := "path:" + path
				want[key] = b.ID
				other := map[string]string{key: "other"}
				wait := WorkWait{Resource: key, Holder: "other"}
				if got := workWait(b, other, true); got != wait {
					t.Errorf("wait for %s = %+v, want %+v", path, got, wait)
				}
				if got := workWait(b, other, false); got != (WorkWait{}) {
					t.Errorf("paths disabled, got wait %+v", got)
				}
			}
			if !maps.Equal(held, want) {
				t.Errorf("held %v, want %v", held, want)
			}
			if got := workWait(b, held, true); got != (WorkWait{}) {
				t.Errorf("waited on own paths: %+v", got)
			}
			clear(held)
			holdWork(held, b, false)
			if len(held) != 0 {
				t.Errorf("paths disabled, held %v", held)
			}
		})
	}
}

func TestPickStarts(t *testing.T) {
	build := func(id string, paths ...string) Candidate {
		b := bead(id, beadtype.StageImplement, "area:"+id)
		raw, err := json.Marshal(State{V: StateVersion, WritePaths: paths})
		if err != nil {
			t.Fatal(err)
		}
		b.Metadata = map[string]json.RawMessage{beadtype.MetaKey: raw}
		return Candidate{Bead: b, Start: Start{Mode: contract.ModeNew}}
	}
	// a, b and d write x.go; c writes y.go, which work in flight holds.
	a, b, c, d := build("a", "x.go"), build("b", "x.go"), build("c", "y.go"), build("d", "x.go")
	e, f, g := build("e"), build("f"), build("g")
	review := Candidate{Bead: bead("r", beadtype.StageReview, "area:r"), Start: Start{Mode: contract.ModeReview}}
	changes := Candidate{Bead: bead("s", beadtype.StageChanges, "area:s"), Start: Start{Mode: contract.ModeChanges}}
	held := map[string]string{"path:y.go": "held"}
	type want struct {
		picks []string
		turn  SlotTurn
	}
	for _, tc := range []struct {
		name      string
		cands     []Candidate
		unready   []string
		slots     Slots
		due, room bool
		last      SlotTurn
		areas     want  // path scheduling off
		paths     *want // path scheduling on; nil when the same as off
		overlaps  []string
	}{
		{name: "unmet dependencies wait", cands: []Candidate{e, f, g}, unready: []string{"e", "g"}, slots: Slots{Global: 3, Repo: 3},
			areas: want{picks: []string{"f"}}},
		{name: "nothing ready", cands: []Candidate{e, review}, unready: []string{"e", "r"}, slots: Slots{Global: 3, Repo: 3}},
		{name: "global cap", cands: []Candidate{e, f, g}, slots: Slots{Global: 1, Repo: 3},
			areas: want{picks: []string{"e"}}},
		{name: "repo cap", cands: []Candidate{e, f, g}, slots: Slots{Global: 3, Repo: 2},
			areas: want{picks: []string{"e", "f"}}},
		{name: "global cap reached", cands: []Candidate{e, review}, slots: Slots{Global: 0, Repo: 3}},
		{name: "repo cap reached", cands: []Candidate{e, review}, slots: Slots{Global: 3, Repo: 0}},
		{name: "an unready bead leaves its slot to the next", cands: []Candidate{e, f, g}, unready: []string{"e"}, slots: Slots{Global: 2, Repo: 2},
			areas: want{picks: []string{"f", "g"}}},

		{name: "overlaps follow the area picks in both modes", cands: []Candidate{d, c, b, a}, slots: Slots{Global: 4, Repo: 4},
			areas: want{picks: []string{"a", "b", "c", "d"}}, paths: &want{picks: []string{"a"}},
			overlaps: []string{"b path:x.go a", "c path:y.go held", "d path:x.go a"}},
		{name: "a build the round displaces from the area picks reports no overlap", cands: []Candidate{d, c, b, a}, slots: Slots{Global: 4, Repo: 4},
			due: true, room: true, last: TurnBuild,
			areas: want{picks: []string{"a", "b", "c"}, turn: TurnRefine}, paths: &want{picks: []string{"a"}},
			overlaps: []string{"b path:x.go a", "c path:y.go held"}},
		{name: "the last slot is contested only where a build would take it", cands: []Candidate{a, b}, slots: Slots{Global: 2, Repo: 2},
			due: true, room: true, last: TurnBuild,
			areas: want{picks: []string{"a"}, turn: TurnRefine}, paths: &want{picks: []string{"a"}}},
		{name: "an unready holder reserves nothing", cands: []Candidate{a, b}, unready: []string{"a"}, slots: Slots{Global: 2, Repo: 2},
			areas: want{picks: []string{"b"}}},

		{name: "last slot, no round due", cands: []Candidate{e, f}, slots: Slots{Global: 1, Repo: 1}, room: true, last: TurnBuild,
			areas: want{picks: []string{"e"}}},
		{name: "last slot, a due round with no room", cands: []Candidate{e, f}, slots: Slots{Global: 1, Repo: 1}, due: true, last: TurnBuild,
			areas: want{picks: []string{"e"}}},
		{name: "last slot, neither took a turn yet", cands: []Candidate{e, f}, slots: Slots{Global: 1, Repo: 1}, due: true, room: true,
			areas: want{picks: []string{"e"}, turn: TurnBuild}},
		{name: "last slot, the round went last", cands: []Candidate{e, f}, slots: Slots{Global: 1, Repo: 1}, due: true, room: true, last: TurnRefine,
			areas: want{picks: []string{"e"}, turn: TurnBuild}},
		{name: "last slot, a build went last", cands: []Candidate{e, f}, slots: Slots{Global: 1, Repo: 1}, due: true, room: true, last: TurnBuild,
			areas: want{turn: TurnRefine}},
		{name: "last slot, a review keeps it", cands: []Candidate{e, review}, slots: Slots{Global: 1, Repo: 1}, due: true, room: true, last: TurnBuild,
			areas: want{picks: []string{"r"}}},
		{name: "last slot, changes keep it", cands: []Candidate{e, changes}, slots: Slots{Global: 1, Repo: 1}, due: true, room: true, last: TurnBuild,
			areas: want{picks: []string{"s"}}},
		{name: "open PRs keep their slots on the round's turn", cands: []Candidate{e, changes, review}, slots: Slots{Global: 3, Repo: 3}, due: true, room: true, last: TurnBuild,
			areas: want{picks: []string{"r", "s"}, turn: TurnRefine}},
		{name: "the dependency check decides whether the slot is contested", cands: []Candidate{e}, unready: []string{"e"}, slots: Slots{Global: 1, Repo: 1}, due: true, room: true, last: TurnRefine},
	} {
		ready := map[string]bool{}
		for _, c := range tc.cands {
			ready[c.Bead.ID] = !slices.Contains(tc.unready, c.Bead.ID)
		}
		for _, paths := range []bool{false, true} {
			w := tc.areas
			if paths && tc.paths != nil {
				w = *tc.paths
			}
			t.Run(fmt.Sprintf("%s/paths=%v", tc.name, paths), func(t *testing.T) {
				got := PickStarts(Tick{Candidates: tc.cands, Ready: ready, Held: held, Slots: tc.slots,
					RefineDue: tc.due, RefineRoom: tc.room, LastTurn: tc.last, Paths: paths})
				var picks, overlaps []string
				for _, p := range got.Picks {
					picks = append(picks, p.Bead.ID)
				}
				for _, o := range got.Overlaps {
					overlaps = append(overlaps, o.Bead.ID+" "+o.Resource+" "+o.Holder)
				}
				if !slices.Equal(picks, w.picks) || got.Turn != w.turn {
					t.Errorf("picks %v, turn %q; want %v, turn %q", picks, got.Turn, w.picks, w.turn)
				}
				if !slices.Equal(overlaps, tc.overlaps) {
					t.Errorf("overlaps %v, want %v", overlaps, tc.overlaps)
				}
			})
		}
	}
}
