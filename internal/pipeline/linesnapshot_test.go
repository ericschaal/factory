package pipeline

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/github/ghtype"
)

// rowFacts is a row without its title and link, for comparing.
func rowFacts(rs []LineRow) []LineRow {
	out := []LineRow{}
	for _, r := range rs {
		r.Title, r.URL, r.PR = "", "", 0
		out = append(out, r)
	}
	return out
}

// A line of three: the head behind main is updated, the second waits for
// it, and the third, red as main is, waits outside the line.
func TestSnapshotLine(t *testing.T) {
	p := policy()
	p.AutoMerge = true
	a := line("a", "a1", "a1", t0, true)
	a.BaseAhead = true
	b := line("b", "b1", "b1", t0.Add(time.Minute), true)
	c := line("c", "c1", "c1", t0.Add(2*time.Minute), true)
	c.CI = ghtype.CI{State: "fail", Failed: []ghtype.Check{failed("FAILURE")}}
	c = onMain(c, macos)
	views := []View{c, b, a}
	s := SnapshotLine(views, nil, MergeLine(views, nil, p, t0), p, t0)

	if s.V != LineVersion || !s.Time.Equal(t0) || !s.AutoMerge || s.MergeQueue || s.Held != nil {
		t.Errorf("header = v%d %v auto %v queue %v held %v", s.V, s.Time, s.AutoMerge, s.MergeQueue, s.Held)
	}
	want := []LineRow{
		{ID: "a", Approved: true, Main: MainUpdating, CI: CIPassed, Next: StepUpdate},
		{ID: "b", Approved: true, Main: MainCurrent, CI: CIPassed, Next: StepBehind},
	}
	if got := rowFacts(s.Line); !slices.Equal(got, want) {
		t.Errorf("line =\n%+v\nwant\n%+v", got, want)
	}
	if s.Line[0].PR != 7 || s.Line[0].URL != "https://github.com/o/r/pull/a" || s.Line[0].Title != "a" {
		t.Errorf("head row link = %+v", s.Line[0])
	}
	if len(s.Outside) != 1 {
		t.Fatalf("outside = %+v", s.Outside)
	}
	if o := s.Outside[0]; o.ID != "c" || o.CI != CIMainRed || o.Next != StepOutside || o.Reason == "" {
		t.Errorf("outside row = %+v", o)
	}
}

// What the head row says next, by the decision.
func TestSnapshotLineHead(t *testing.T) {
	cases := []struct {
		name  string
		auto  bool
		queue bool
		ci    string
		want  string
	}{
		{"merges next", true, false, "pass", StepMerge},
		{"ready, merge it yourself", false, false, "pass", StepReady},
		{"CI running", true, false, "pending", StepCI},
		{"handed to the merge queue", true, true, "pass", StepQueue},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := policy()
			p.AutoMerge, p.MergeQueue = c.auto, c.queue
			a := line("a", "a1", "a1", t0, true)
			a.CI.State = c.ci
			views := []View{a}
			s := SnapshotLine(views, nil, MergeLine(views, nil, p, t0), p, t0)
			if len(s.Line) != 1 || s.Line[0].Next != c.want {
				t.Errorf("line = %+v, want next %s", s.Line, c.want)
			}
		})
	}
}

// A bead that could not be observed holds the line: every row is held, in
// line order, and the snapshot names the bead.
func TestSnapshotLineHeld(t *testing.T) {
	p := policy()
	p.AutoMerge = true
	a := line("a", "a1", "a1", t0, true)
	b := line("b", "b1", "b1", t0.Add(time.Minute), true)
	views := []View{b, a}
	s := SnapshotLine(views, []string{"x"}, MergeLine(views, []string{"x"}, p, t0), p, t0)
	if !slices.Equal(s.Held, []string{"x"}) {
		t.Errorf("held = %v", s.Held)
	}
	var ids, next []string
	for _, r := range s.Line {
		ids, next = append(ids, r.ID), append(next, r.Next)
	}
	if !slices.Equal(ids, []string{"a", "b"}) || !slices.Equal(next, []string{StepHeld, StepHeld}) {
		t.Errorf("line = %v %v", ids, next)
	}
}

func TestLineSnapshotDue(t *testing.T) {
	p := policy()
	last := SnapshotLine([]View{line("a", "a1", "a1", t0, true)}, nil, nil, p, t0)
	moved := last
	moved.Line = []LineRow{}
	cases := []struct {
		name string
		last *LineSnapshot
		next LineSnapshot
		want bool
	}{
		{"none stored", nil, last, true},
		{"same, seconds later", &last, at(last, t0.Add(30*time.Second)), false},
		{"same, a minute later", &last, at(last, t0.Add(time.Minute)), true},
		{"changed", &last, at(moved, t0.Add(time.Second)), true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := LineSnapshotDue(c.last, c.next); got != c.want {
				t.Errorf("due = %v, want %v", got, c.want)
			}
		})
	}
}

func at(s LineSnapshot, now time.Time) LineSnapshot { s.Time = now; return s }

// A PR red on a check main has not been seen failing waits outside the line
// as red, not as red on main too, with the dispatcher's reason.
func TestSnapshotLineOutside(t *testing.T) {
	running := func(v View) View {
		c := failed("FAILURE")
		c.Status, c.Conclusion = "IN_PROGRESS", ""
		v.Main = ghtype.CI{State: "pending", Pending: []ghtype.Check{c}}
		return v
	}
	cases := []struct {
		name   string
		main   func(View) View
		ci     string
		reason string
	}{
		{"red on main", func(v View) View { return onMain(v, macos) }, CIMainRed, "fail on main too"},
		{"still running on main", running, CIFailed, "still running on main"},
		{"main not read", func(v View) View { v.Main = ghtype.CI{}; return v }, CIFailed, "were not read"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := policy()
			v := line("c", "c1", "c1", t0, true)
			v.CI = ghtype.CI{State: "fail", Failed: []ghtype.Check{failed("FAILURE")}}
			v = c.main(v)
			views := []View{v}
			s := SnapshotLine(views, nil, MergeLine(views, nil, p, t0), p, t0)
			if len(s.Line) != 0 || len(s.Outside) != 1 {
				t.Fatalf("line %+v, outside %+v", s.Line, s.Outside)
			}
			if o := s.Outside[0]; o.CI != c.ci || o.Next != StepOutside || !strings.Contains(o.Reason, c.reason) {
				t.Errorf("outside row = %+v, want CI %s, reason with %q", o, c.ci, c.reason)
			}
		})
	}
}

// A clean update of the approved head shows as updating only while its
// checks run: once they finish, red or green, the branch holds main.
func TestSnapshotLineUpdatedHead(t *testing.T) {
	cases := []struct {
		name string
		ci   func(View) View
		want string
	}{
		{"checks running", func(v View) View { v.CI = ghtype.CI{State: "pending"}; return v }, MainUpdating},
		{"checks passed", func(v View) View { return v }, MainCurrent},
		{"red as main is", func(v View) View {
			v.CI = ghtype.CI{State: "fail", Failed: []ghtype.Check{failed("FAILURE")}}
			return onMain(v, macos)
		}, MainCurrent},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := policy()
			p.AutoMerge = true
			v := c.ci(line("a", "a2", "a1", t0, true)) // a2: a clean update of a1
			views := []View{v}
			s := SnapshotLine(views, nil, MergeLine(views, nil, p, t0), p, t0)
			rows := slices.Concat(s.Line, s.Outside)
			if len(rows) != 1 || rows[0].Main != c.want {
				t.Errorf("rows = %+v, want main %s", rows, c.want)
			}
		})
	}
}

// Checks that stopped reporting are restarted: by an update from main when
// it is ahead, which shows as updating, or else by an empty commit.
func TestSnapshotLineRestart(t *testing.T) {
	cases := []struct {
		name   string
		queue  bool
		behind bool
		next   string
		main   string
	}{
		{"behind, under the merge queue", true, true, StepUpdate, MainUpdating},
		{"up to date", false, false, StepRestart, MainCurrent},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := policy()
			p.AutoMerge, p.MergeQueue = true, c.queue
			v := line("a", "a1", "a1", t0, true)
			v.CI = ghtype.CI{State: "pending"}
			v.HeadAt, v.BaseAhead = t0, c.behind
			now := t0.Add(NoChecksAfter + time.Minute)
			views := []View{v}
			acts := MergeLine(views, nil, p, now)
			if _, ok := acts["a"].(RestartChecks); !ok {
				t.Fatalf("decided %#v, want RestartChecks", acts["a"])
			}
			s := SnapshotLine(views, nil, acts, p, now)
			if len(s.Line) != 1 || s.Line[0].Next != c.next || s.Line[0].Main != c.main {
				t.Errorf("line = %+v, want next %s, main %s", s.Line, c.next, c.main)
			}
		})
	}
}
