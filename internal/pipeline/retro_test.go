package pipeline

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/events"
)

var retroNow = time.Date(2026, 12, 4, 18, 0, 0, 0, time.UTC)

func retroEv(hoursAgo int, bead, title, name, detail string) events.Event {
	return events.Event{Time: retroNow.Add(-time.Duration(hoursAgo) * time.Hour), Bead: bead, Title: title, Event: name, Detail: detail}
}

func TestRetroItems(t *testing.T) {
	since, last := retroNow.Add(-RetroWindow), retroNow.Add(-24*time.Hour)
	costly := retroEv(30, "f-3", "Costly", events.RunEnded, "done after 40m")
	costly.Usage = &agentrun.Usage{CostUSD: 6}
	versioned := retroEv(2, "f-1", "Escalates", events.RunRetried, "timeout, failure 1 → retry")
	versioned.Version = "abc123"
	public := RetroRepo{Name: "factory", Public: true, Events: []events.Event{
		retroEv(400, "f-old", "Too old", events.Escalated, "out of the window"),
		retroEv(50, "f-1", "Escalates", events.Escalated, "I'll keep the old endpoint"),
		versioned,
		retroEv(30, "f-2", "Reviewed", events.ReviewVerdict, "changes (round 1)"),
		retroEv(29, "f-2", "Reviewed", events.ReviewVerdict, "merge (round 2)"),
		retroEv(30, "f-4", "Smooth", events.ReviewVerdict, "merge (round 1)"),
		costly,
		retroEv(3, "", "", events.MainRed, "abc"),
	}}
	private := RetroRepo{Name: "prysm", Events: []events.Event{
		retroEv(5, "p-9", "Secret plan", events.Escalated, "secret detail"),
		retroEv(4, "p-9", "Secret plan", events.CIFailed, "→ changes"),
	}}
	items := RetroItems([]RetroRepo{public, private}, since, last)
	privID := "private-" + pseudonym("prysm") + "/" + pseudonym("prysm\x00p-9")
	byID := map[string]RetroItem{}
	var ids []string
	for _, it := range items {
		byID[it.ID] = it
		ids = append(ids, it.ID)
	}
	for _, tc := range []struct {
		name string
		ok   bool
	}{
		{"f-old", false}, {"f-4", false}, {"f-1", true}, {"f-2", true}, {"f-3", true}, {"factory:main.red", true}, {privID, true}, {"p-9", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, ok := byID[tc.name]; ok != tc.ok {
				t.Errorf("item %s listed: %v, want %v (items %v)", tc.name, ok, tc.ok, ids)
			}
		})
	}
	if it := byID["f-1"]; !slices.Equal(it.Versions, []string{"abc123", "unknown"}) || !it.New || it.Counts[events.Escalated] != 1 || len(it.Notes) != 2 || it.Title != "Escalates" {
		t.Errorf("f-1 = %+v", it)
	}
	if it := byID["f-2"]; it.New || it.Rounds != 1 {
		t.Errorf("f-2: a changes round a day before the last retro is old friction, got %+v", it)
	}
	if it := byID[privID]; it.Title != "" || len(it.Notes) != 0 || it.Repo != "private-"+pseudonym("prysm") {
		t.Errorf("a private repo leaks text: %+v", it)
	}
	if s := RetroSummary(items); strings.Contains(s, "prysm") || strings.Contains(s, "ecret") {
		t.Errorf("the summary names the private repo:\n%s", s)
	}
	if !items[0].New || items[len(items)-1].New {
		t.Errorf("new items do not come first: %v", ids)
	}
	if it := byID["f-3"]; it.New || it.Last.IsZero() {
		t.Errorf("a costly bead spent before the last retro is dated and not new: %+v", it)
	}
	if it := RetroItems([]RetroRepo{public}, since, retroNow.Add(-40*time.Hour)); !slices.ContainsFunc(it, func(i RetroItem) bool { return i.ID == "f-3" && i.New }) {
		t.Errorf("a costly bead spent since the last retro is not new: %+v", it)
	}
	// An id does not depend on what else is in the window, so an issue's
	// citations still mean the same beads tomorrow.
	later := RetroItems([]RetroRepo{private}, retroNow.Add(-4*time.Hour-30*time.Minute), last)
	if len(later) != 1 || later[0].ID != privID {
		t.Errorf("a private bead's id changed with the window: %+v", later)
	}
	if !AnyNew(items) || AnyNew(nil) {
		t.Error("AnyNew")
	}
}

func retroBead(id, status, desc string) beadtype.Bead {
	return beadtype.Bead{ID: id, Title: "Bead " + id, Status: status, Description: desc, Labels: []string{RetroLabel}}
}

func TestRetroBeads(t *testing.T) {
	day1, day2, day3 := retroNow.Add(-72*time.Hour), retroNow.Add(-48*time.Hour), retroNow.Add(-24*time.Hour)
	list := []beadtype.Bead{
		retroBead("f-r1", "open", "body\nItems: f-1, f-2\n"+marker("review-loops", day1)),
		retroBead("f-r2", "closed", marker("red-ci", day3)),
		retroBead("f-r3", "open", "labelled by hand"),
	}
	comments := map[string][]beadtype.Note{"f-r1": {
		{Author: ActorRetro, Text: "more\n" + marker("review-loops", day2)},
		{Author: "someone", Text: marker("review-loops", retroNow)},
	}}
	got, last := RetroBeads(list, comments)
	if len(got) != 2 || got[0].Key != "review-loops" || !got[0].Last.Equal(day2) || got[1].Open || !got[0].Cited["f-2"] || got[0].Cited["f-3"] {
		t.Errorf("beads %+v", got)
	}
	if !last.Equal(day3) {
		t.Errorf("last = %v, want %v: another author's marker does not count", last, day3)
	}
	if RetroDue(last, retroNow.Add(-time.Hour)) || !RetroDue(last, retroNow) || !RetroDue(time.Time{}, retroNow) {
		t.Error("RetroDue")
	}
}

func TestKeepRetroTrail(t *testing.T) {
	m := marker("review-loops", retroNow)
	old := "## Problem\np\n\n## Evidence\n- f-1\n\nItems: f-1, f-2\n\n" + m
	for _, tc := range []struct {
		name, old, new, want string
	}{
		{"carried over a reshape", old, "You get: x.\n", "You get: x.\n\nItems: f-1, f-2\n" + m},
		{"a bead with no trail", "You get: y.", "You get: z.", "You get: z."},
		{"the new text keeps it already", old, "You get: x.\n\nItems: f-1, f-2\n\n" + m, "You get: x.\n\nItems: f-1, f-2\n\n" + m},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := KeepRetroTrail(tc.old, tc.new); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
	// A reshaped bead still reads back as the retro's, with its key and items.
	got, last := RetroBeads([]beadtype.Bead{retroBead("f-r1", "open", KeepRetroTrail(old, "You get: x."))}, nil)
	if len(got) != 1 || got[0].Key != "review-loops" || !got[0].Cited["f-2"] || !last.Equal(retroNow.Truncate(time.Second)) {
		t.Errorf("reshaped bead read back as %+v, last %v", got, last)
	}
}

func TestRetroComments(t *testing.T) {
	for _, tc := range []struct {
		name string
		b    beadtype.Bead
		want bool
	}{
		{"open", beadtype.Bead{Status: "open"}, true},
		{"closed within the window", beadtype.Bead{Status: "closed", ClosedAt: retroNow.Add(-RetroWindow + time.Hour)}, true},
		{"closed before the window", beadtype.Bead{Status: "closed", ClosedAt: retroNow.Add(-RetroWindow)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := RetroComments(tc.b, retroNow); got != tc.want {
				t.Errorf("RetroComments = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRetroBeadsSummary(t *testing.T) {
	rbs := []RetroBead{
		{ID: "f-r1", Key: "loops", Open: true, Title: "Loops", Description: "## Problem\nx\n" + marker("loops", retroNow)},
		{ID: "f-r2", Key: "red-ci", Title: "Red", ClosedAt: retroNow.Add(-48 * time.Hour)},
		{ID: "f-r3", Key: "old", Title: "Old", ClosedAt: retroNow.Add(-RetroWindow)},
	}
	got := RetroBeadsSummary(rbs, retroNow)
	if !strings.Contains(got, "- f-r1 open key=loops \"Loops\"\n    ## Problem\nx") || strings.Contains(got, "factory-retro key") ||
		!strings.Contains(got, "- f-r2 closed 2026-") || strings.Contains(got, "f-r3") {
		t.Errorf("summary:\n%s", got)
	}
	if RetroBeadsSummary(nil, retroNow) != "(none)\n" {
		t.Error("an empty summary")
	}
}

func TestRetroActionSpec(t *testing.T) {
	for _, tc := range []struct {
		name     string
		a        RetroAction
		wantDeps []string
	}{
		{"new pattern", RetroAction{Key: "k", Title: "T", Body: "b"}, nil},
		{"after a closed bead", RetroAction{Key: "k", Title: "T", Body: "b", Related: "f-r2"}, []string{"related:f-r2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.a.Spec()
			if s.Title != "T" || s.Description != "b" || s.Type != "task" || s.Priority != 3 || s.Status != "" ||
				s.Source != beadtype.Retro || !slices.Equal(s.Deps, tc.wantDeps) || s.Design != "" || s.Acceptance != "" {
				t.Errorf("spec %+v", s)
			}
		})
	}
}

func TestPlanRetro(t *testing.T) {
	items := []RetroItem{
		{ID: "f-1", New: true, Last: retroNow.Add(-2 * time.Hour), Versions: []string{"0123abcd+dirty", "unknown"}},
		{ID: "f-2", Last: retroNow.Add(-100 * time.Hour)},
		{ID: "f-3", New: true, Last: retroNow.Add(-10 * time.Hour)},
		{ID: "f-4", New: true, Last: retroNow.Add(-30 * time.Hour)},
		{ID: "f:main.red", New: true, Repowide: true, Last: retroNow.Add(-time.Hour)},
	}
	rbs := []RetroBead{
		{ID: "f-r7", Key: "review-loops", Open: true, Title: "Review loops", Cited: map[string]bool{"f-1": true, "f:main.red": true}},
		{ID: "f-r8", Key: "red-ci", ClosedAt: retroNow.Add(-24 * time.Hour)},
		{ID: "f-r9", Key: "old-thing", ClosedAt: retroNow.Add(-30 * 24 * time.Hour)},
	}
	for _, tc := range []struct {
		name, answer string
		want         []string // "+<id>" for a comment, "new <key>" for a bead, "new <key> related <id>" for one after a closed bead
		dropped      int
		err          bool
	}{
		{"new bead", `{"findings":[{"key":"slow-ci","title":"CI is slow","problem":"p","check":"k","items":["f-1","f-2"]}]}`, []string{"new slow-ci"}, 0, false},
		{"none", `{"findings":[]}`, nil, 0, false},
		{"prose", `Here is what I found`, nil, 0, true},
		{"comment", `{"findings":[{"key":"x-y-z","bead":"f-r7","title":"ignored","items":["f-3"]}]}`, []string{"+f-r7"}, 0, false},
		{"known key becomes a comment", `{"findings":[{"key":"review-loops","title":"t","problem":"p","check":"k","items":["f-1","f-3"]}]}`, []string{"+f-r7"}, 0, false},
		{"nothing the bead does not name", `{"findings":[{"key":"review-loops","bead":"f-r7","items":["f-1","f-2"]}]}`, nil, 1, false},
		{"a repo-wide item recurs", `{"findings":[{"key":"review-loops","bead":"f-r7","items":["f:main.red"]}]}`, []string{"+f-r7"}, 0, false},
		{"closed after all its friction", `{"findings":[{"key":"red-ci","title":"t","problem":"p","check":"k","items":["f-4","f-2"]}]}`, nil, 1, false},
		{"friction after the close is filed again", `{"findings":[{"key":"red-ci","title":"t","problem":"p","check":"k","items":["f-4","f-3"]}]}`, []string{"new red-ci related f-r8"}, 0, false},
		{"closed long ago is filed again", `{"findings":[{"key":"old-thing","title":"t","problem":"p","check":"k","items":["f-1"]}]}`, []string{"new old-thing related f-r9"}, 0, false},
		{"made-up bead", `{"findings":[{"key":"abc","bead":"f-r42","problem":"p","check":"k","items":["f-1"]}]}`, nil, 1, false},
		{"closed bead", `{"findings":[{"key":"abc","bead":"f-r8","problem":"p","check":"k","items":["f-1"]}]}`, nil, 1, false},
		{"only old items", `{"findings":[{"key":"abc","title":"t","problem":"p","check":"k","items":["f-2"]}]}`, nil, 1, false},
		{"unknown items", `{"findings":[{"key":"abc","title":"t","problem":"p","check":"k","items":["zz"]}]}`, nil, 1, false},
		{"bad key", `{"findings":[{"key":"Bad Key","title":"t","problem":"p","check":"k","items":["f-1"]}]}`, nil, 0, true},
		{"no check", `{"findings":[{"key":"abc","title":"t","problem":"p","items":["f-1"]}]}`, nil, 1, false},
		{"no title", `{"findings":[{"key":"abc","problem":"p","check":"k","items":["f-1"]}]}`, nil, 1, false},
		{"same pattern twice", `{"findings":[{"key":"abc","title":"t","problem":"p","check":"k","items":["f-1"]},{"key":"abc","title":"t","problem":"p","check":"k","items":["f-3"]}]}`, []string{"new abc"}, 1, false},
		{"three", `{"findings":[{"key":"aaa","title":"t","problem":"p","check":"k","items":["f-1"]},{"key":"bbb","title":"t","problem":"p","check":"k","items":["f-1"]},{"key":"ccc","title":"t","problem":"p","check":"k","items":["f-1"]}]}`, []string{"new aaa", "new bbb", "new ccc"}, 0, false},
		{"more than three files none", `{"findings":[{"key":"aaa","title":"t","problem":"p","check":"k","items":["f-1"]},{"key":"bbb","title":"t","problem":"p","check":"k","items":["f-1"]},{"key":"ccc","title":"t","problem":"p","check":"k","items":["f-1"]},{"key":"ddd","title":"t","problem":"p","check":"k","items":["f-1"]}]}`, nil, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			acts, dropped, err := PlanRetro(tc.answer, items, rbs, "o/f", retroNow)
			if (err != nil) != tc.err {
				t.Fatalf("err = %v", err)
			}
			var got []string
			for _, a := range acts {
				switch {
				case a.Bead != "":
					got = append(got, "+"+a.Bead)
				case a.Related != "":
					got = append(got, "new "+a.Key+" related "+a.Related)
				default:
					got = append(got, "new "+a.Key)
				}
				if slices.Contains(a.Items, "f-1") && !strings.Contains(a.Body, "Factory commits: [0123abcd+dirty](https://github.com/o/f/tree/0123abcd), unknown\n") {
					t.Errorf("body does not name the versions: %q", a.Body)
				}
				if a.Bead == "" && (!strings.Contains(a.Body, "## Problem\np\n\n## Evidence\n- f-") || !strings.Contains(a.Body, "## Check\nk")) {
					t.Errorf("bead description is not the A3: %q", a.Body)
				}
				if !strings.HasSuffix(a.Body, marker(a.Key, retroNow)) {
					t.Errorf("body has no marker: %q", a.Body)
				}
				if a.Bead != "" && (strings.Contains(a.Body, "again\"") || strings.Contains(a.Body, "f-1") || !strings.Contains(a.Body, "- f-3") && !strings.Contains(a.Body, "- f:main.red")) {
					t.Errorf("a comment is not the new items alone: %q", a.Body)
				}
			}
			if !slices.Equal(got, tc.want) || len(dropped) != tc.dropped {
				t.Errorf("got %v dropped %v, want %v and %d dropped", got, dropped, tc.want, tc.dropped)
			}
		})
	}
}

func TestDefang(t *testing.T) {
	for in, want := range map[string]string{
		"ping @ericschaal":                        "ping @\u200bericschaal",
		"mail a@b.c":                              "mail a@\u200bb.c",
		"<!-- factory-retro key=x at=y -->":       "&lt;!-- factory-retro key=x at=y --&gt;",
		"plain text, #12 and an email-less @ end": "plain text, #12 and an email-less @ end",
	} {
		t.Run(in, func(t *testing.T) {
			if got := Defang(in); got != want {
				t.Errorf("Defang(%q) = %q, want %q", in, got, want)
			}
		})
	}
}

func TestRetroRepoName(t *testing.T) {
	for _, tc := range []struct {
		name string
		repo RetroRepo
		want string
	}{
		{"public", RetroRepo{Name: "factory", Public: true}, "factory"},
		{"private", RetroRepo{Name: "prysm", Public: false}, "private-" + pseudonym("prysm")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := retroRepoName(tc.repo); got != tc.want {
				t.Errorf("retroRepoName(%+v) = %q, want %q", tc.repo, got, tc.want)
			}
		})
	}
}

func TestRetroItemID(t *testing.T) {
	privRepo := RetroRepo{Name: "prysm", Public: false}
	privName := retroRepoName(privRepo)
	pubRepo := RetroRepo{Name: "factory", Public: true}

	for _, tc := range []struct {
		name     string
		repo     RetroRepo
		repoName string
		event    events.Event
		want     string
	}{
		{"public bead", pubRepo, "factory", events.Event{Bead: "f-1", Event: events.Escalated}, "f-1"},
		{"public repowide", pubRepo, "factory", events.Event{Event: events.MainRed}, "factory:main.red"},
		{"private bead", privRepo, privName, events.Event{Bead: "p-9", Event: events.Escalated}, privName + "/" + pseudonym("prysm\x00p-9")},
		{"private repowide", privRepo, privName, events.Event{Event: events.MainRed}, privName + ":main.red"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := retroItemID(tc.repo, tc.repoName, tc.event); got != tc.want {
				t.Errorf("retroItemID = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestIsChangesVerdict(t *testing.T) {
	for _, tc := range []struct {
		name  string
		event events.Event
		want  bool
	}{
		{"changes prefix", events.Event{Event: events.ReviewVerdict, Detail: "changes (round 1)"}, true},
		{"exact changes", events.Event{Event: events.ReviewVerdict, Detail: "changes"}, true},
		{"merge verdict", events.Event{Event: events.ReviewVerdict, Detail: "merge (round 1)"}, false},
		{"empty detail", events.Event{Event: events.ReviewVerdict}, false},
		{"other event with changes detail", events.Event{Event: events.CIFailed, Detail: "changes"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isChangesVerdict(tc.event); got != tc.want {
				t.Errorf("isChangesVerdict(%+v) = %v, want %v", tc.event, got, tc.want)
			}
		})
	}
}

func TestRetroItemRecordUsage(t *testing.T) {
	last := retroNow.Add(-24 * time.Hour)
	for _, tc := range []struct {
		name         string
		initial      RetroItem
		ev           events.Event
		wantUSD      float64
		wantSpentNew bool
		wantLast     time.Time
	}{
		{
			name:         "usage before last",
			initial:      RetroItem{USD: 1.5},
			ev:           events.Event{Time: retroNow.Add(-30 * time.Hour), Usage: &agentrun.Usage{CostUSD: 2.5}},
			wantUSD:      4.0,
			wantSpentNew: false,
			wantLast:     retroNow.Add(-30 * time.Hour),
		},
		{
			name:         "usage after last marks spentNew",
			initial:      RetroItem{USD: 1.0, Last: retroNow.Add(-48 * time.Hour)},
			ev:           events.Event{Time: retroNow.Add(-2 * time.Hour), Usage: &agentrun.Usage{CostUSD: 3.0}},
			wantUSD:      4.0,
			wantSpentNew: true,
			wantLast:     retroNow.Add(-2 * time.Hour),
		},
		{
			name:         "older event keeps newer Last and spentNew",
			initial:      RetroItem{USD: 2.0, spentNew: true, Last: retroNow.Add(-1 * time.Hour)},
			ev:           events.Event{Time: retroNow.Add(-30 * time.Hour), Usage: &agentrun.Usage{CostUSD: 1.0}},
			wantUSD:      3.0,
			wantSpentNew: true,
			wantLast:     retroNow.Add(-1 * time.Hour),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := tc.initial
			tc.ev.Event = events.RunEnded
			it.recordUsage(UsageRuns([]events.Event{tc.ev})[0], last)
			if it.USD != tc.wantUSD || it.spentNew != tc.wantSpentNew || !it.Last.Equal(tc.wantLast) {
				t.Errorf("got USD=%v spentNew=%v Last=%v, want USD=%v spentNew=%v Last=%v",
					it.USD, it.spentNew, it.Last, tc.wantUSD, tc.wantSpentNew, tc.wantLast)
			}
		})
	}
}

func TestRetroItemRecordFriction(t *testing.T) {
	last := retroNow.Add(-24 * time.Hour)
	longDetail := strings.Repeat("x", 210)
	for _, tc := range []struct {
		name         string
		initial      RetroItem
		ev           events.Event
		public       bool
		wantRounds   int
		wantCountKey string
		wantCount    int
		wantNew      bool
		wantVersions []string
		wantNotes    []string
	}{
		{
			name:         "changes verdict increments rounds",
			ev:           events.Event{Time: retroNow.Add(-2 * time.Hour), Event: events.ReviewVerdict, Detail: "changes (round 1)", Version: "v2"},
			public:       true,
			wantRounds:   1,
			wantNew:      true,
			wantVersions: []string{"v2"},
		},
		{
			name:         "public noted event clips detail and sorts versions",
			initial:      RetroItem{Versions: []string{"v2"}},
			ev:           events.Event{Time: retroNow.Add(-30 * time.Hour), Event: events.Escalated, Detail: longDetail, Version: "v1"},
			public:       true,
			wantCountKey: events.Escalated,
			wantCount:    1,
			wantNew:      false,
			wantVersions: []string{"v1", "v2"},
			wantNotes:    []string{events.Escalated + ": " + strings.Repeat("x", 200) + "…"},
		},
		{
			name:         "private repo drops notes and defaults empty version to unknown",
			ev:           events.Event{Time: retroNow.Add(-1 * time.Hour), Event: events.Escalated, Detail: "secret"},
			public:       false,
			wantCountKey: events.Escalated,
			wantCount:    1,
			wantNew:      true,
			wantVersions: []string{"unknown"},
		},
		{
			name:         "notes cap at three",
			initial:      RetroItem{Notes: []string{"a", "b", "c"}, Versions: []string{"v1"}},
			ev:           events.Event{Time: retroNow.Add(-1 * time.Hour), Event: events.RunRetried, Detail: "fourth", Version: "v1"},
			public:       true,
			wantCountKey: events.RunRetried,
			wantCount:    1,
			wantNew:      true,
			wantVersions: []string{"v1"},
			wantNotes:    []string{"a", "b", "c"},
		},
		{
			name:         "unnoted friction event does not add note",
			ev:           events.Event{Time: retroNow.Add(-1 * time.Hour), Event: events.CIFailed, Detail: "red", Version: "v1"},
			public:       true,
			wantCountKey: events.CIFailed,
			wantCount:    1,
			wantNew:      true,
			wantVersions: []string{"v1"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := tc.initial
			it.recordFriction(tc.ev, last, tc.public)
			if it.Rounds != tc.wantRounds {
				t.Errorf("Rounds = %d, want %d", it.Rounds, tc.wantRounds)
			}
			if tc.wantCountKey != "" && it.Counts[tc.wantCountKey] != tc.wantCount {
				t.Errorf("Counts[%q] = %d, want %d", tc.wantCountKey, it.Counts[tc.wantCountKey], tc.wantCount)
			}
			if it.New != tc.wantNew {
				t.Errorf("New = %v, want %v", it.New, tc.wantNew)
			}
			if !slices.Equal(it.Versions, tc.wantVersions) {
				t.Errorf("Versions = %v, want %v", it.Versions, tc.wantVersions)
			}
			if !slices.Equal(it.Notes, tc.wantNotes) {
				t.Errorf("Notes = %v, want %v", it.Notes, tc.wantNotes)
			}
		})
	}
}

func TestRetroItemQualify(t *testing.T) {
	for _, tc := range []struct {
		name    string
		item    RetroItem
		wantOK  bool
		wantNew bool
	}{
		{"neither friction nor costly", RetroItem{USD: RetroCostly - 0.01, spentNew: true}, false, false},
		{"costly without new spend", RetroItem{USD: RetroCostly, spentNew: false}, true, false},
		{"costly with new spend becomes new", RetroItem{USD: RetroCostly, spentNew: true}, true, true},
		{"friction below costly stays old despite spentNew", RetroItem{Rounds: 1, USD: RetroCostly - 0.01, spentNew: true}, true, false},
		{"old friction plus costly new spend becomes new", RetroItem{Rounds: 1, USD: RetroCostly, spentNew: true}, true, true},
		{"new friction stays new", RetroItem{Counts: map[string]int{events.CIFailed: 1}, New: true}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := tc.item
			if ok := it.qualify(); ok != tc.wantOK || it.New != tc.wantNew {
				t.Errorf("qualify() = %v (New=%v), want %v (New=%v)", ok, it.New, tc.wantOK, tc.wantNew)
			}
		})
	}
}

func TestCompareRetroItems(t *testing.T) {
	for _, tc := range []struct {
		name string
		a, b RetroItem
		want int
	}{
		{"new before old", RetroItem{New: true}, RetroItem{New: false, Rounds: 5}, -1},
		{"old after new", RetroItem{New: false, Rounds: 5}, RetroItem{New: true}, 1},
		{"heavier weight first", RetroItem{New: true, Rounds: 3}, RetroItem{New: true, Rounds: 1, USD: 100}, -1},
		{"higher USD breaks weight tie", RetroItem{Rounds: 1, USD: 10}, RetroItem{Rounds: 1, USD: 5}, -1},
		{"equal", RetroItem{New: true, Rounds: 2, USD: 5}, RetroItem{New: true, Rounds: 2, USD: 5}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := compareRetroItems(tc.a, tc.b); got != tc.want {
				t.Errorf("compareRetroItems = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestRepoRetroItems(t *testing.T) {
	since, last := retroNow.Add(-48*time.Hour), retroNow.Add(-24*time.Hour)
	for _, tc := range []struct {
		name      string
		repo      RetroRepo
		wantIDs   []string
		wantTitle string
	}{
		{
			name: "window boundary includes events at since and skips older",
			repo: RetroRepo{Name: "factory", Public: true, Events: []events.Event{
				{Time: since.Add(-time.Second), Bead: "f-before", Event: events.Escalated},
				{Time: since, Bead: "f-at", Title: "At since", Event: events.Escalated},
			}},
			wantIDs:   []string{"f-at"},
			wantTitle: "At since",
		},
		{
			name: "usage without bead is ignored",
			repo: RetroRepo{Name: "factory", Public: true, Events: []events.Event{
				{Time: retroNow, Event: events.RunEnded, Usage: &agentrun.Usage{CostUSD: 20}},
			}},
			wantIDs: nil,
		},
		{
			name: "later empty title preserves earlier public title",
			repo: RetroRepo{Name: "factory", Public: true, Events: []events.Event{
				{Time: retroNow.Add(-2 * time.Hour), Bead: "f-1", Title: "First", Event: events.CIFailed},
				{Time: retroNow.Add(-1 * time.Hour), Bead: "f-1", Title: "", Event: events.CIFailed},
			}},
			wantIDs:   []string{"f-1"},
			wantTitle: "First",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := repoRetroItems(tc.repo, since, last)
			var ids []string
			for _, it := range got {
				ids = append(ids, it.ID)
			}
			if !slices.Equal(ids, tc.wantIDs) {
				t.Fatalf("ids = %v, want %v", ids, tc.wantIDs)
			}
			if len(got) > 0 && got[0].Title != tc.wantTitle {
				t.Errorf("title = %q, want %q", got[0].Title, tc.wantTitle)
			}
		})
	}
}

func TestRetroBeadScanText(t *testing.T) {
	day1, day2 := retroNow.Add(-48*time.Hour), retroNow.Add(-24*time.Hour)
	for _, tc := range []struct {
		name      string
		texts     []string
		wantKey   string
		wantLast  time.Time
		wantCited []string
	}{
		{
			name:      "citations and first valid marker",
			texts:     []string{"Items: f-1,  f-2 \n" + marker("red-ci", day1)},
			wantKey:   "red-ci",
			wantLast:  day1,
			wantCited: []string{"f-1", "f-2"},
		},
		{
			name:     "invalid marker timestamp is ignored",
			texts:    []string{"<!-- factory-retro key=bad at=not-a-time -->\n" + marker("good-key", day1)},
			wantKey:  "good-key",
			wantLast: day1,
		},
		{
			name:     "first valid key wins while newest timestamp wins",
			texts:    []string{marker("first-key", day2), marker("second-key", day1), marker("third-key", retroNow)},
			wantKey:  "first-key",
			wantLast: retroNow,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ri RetroBead
			for _, s := range tc.texts {
				ri.scanText(s)
			}
			if ri.Key != tc.wantKey || !ri.Last.Equal(tc.wantLast) {
				t.Errorf("got Key=%q Last=%v, want Key=%q Last=%v", ri.Key, ri.Last, tc.wantKey, tc.wantLast)
			}
			for _, id := range tc.wantCited {
				if !ri.Cited[id] {
					t.Errorf("missing cited id %q in %v", id, ri.Cited)
				}
			}
		})
	}
}

func TestParseRetroBead(t *testing.T) {
	day1, day2 := retroNow.Add(-48*time.Hour), retroNow.Add(-24*time.Hour)
	for _, tc := range []struct {
		name      string
		bead      beadtype.Bead
		notes     []beadtype.Note
		wantOK    bool
		wantOpen  bool
		wantLast  time.Time
		wantCited string
		skipCited string
	}{
		{
			name:   "hand-labelled without marker is excluded",
			bead:   retroBead("f-1", "open", "no marker here"),
			wantOK: false,
		},
		{
			name: "only the retro's comments are scanned",
			bead: retroBead("f-2", "open", "Items: f-1\n"+marker("loops", day1)),
			notes: []beadtype.Note{
				{Author: ActorRetro, Text: "Items: f-2\n" + marker("loops", day2)},
				{Author: "other", Text: "Items: f-3\n" + marker("loops", retroNow)},
			},
			wantOK:    true,
			wantOpen:  true,
			wantLast:  day2,
			wantCited: "f-2",
			skipCited: "f-3",
		},
		{
			name:     "closed bead sets Open false",
			bead:     retroBead("f-3", "closed", marker("red-ci", day1)),
			wantOK:   true,
			wantOpen: false,
			wantLast: day1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rb, ok := parseRetroBead(tc.bead, tc.notes)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if rb.Open != tc.wantOpen || !rb.Last.Equal(tc.wantLast) {
				t.Errorf("got Open=%v Last=%v, want Open=%v Last=%v", rb.Open, rb.Last, tc.wantOpen, tc.wantLast)
			}
			if tc.wantCited != "" && !rb.Cited[tc.wantCited] {
				t.Errorf("expected cited %q in %v", tc.wantCited, rb.Cited)
			}
			if tc.skipCited != "" && rb.Cited[tc.skipCited] {
				t.Errorf("unexpected cited %q in %v", tc.skipCited, rb.Cited)
			}
		})
	}
}

func TestNewRetroPlanIndex(t *testing.T) {
	early, late := retroNow.Add(-48*time.Hour), retroNow.Add(-24*time.Hour)
	for _, tc := range []struct {
		name   string
		rbs    []RetroBead
		wantID string
	}{
		{
			name:   "open replaces earlier closed with same key",
			rbs:    []RetroBead{{ID: "b-1", Key: "k", ClosedAt: late}, {ID: "b-2", Key: "k", Open: true}},
			wantID: "b-2",
		},
		{
			name:   "closed does not replace earlier open with same key",
			rbs:    []RetroBead{{ID: "b-1", Key: "k", Open: true}, {ID: "b-2", Key: "k", ClosedAt: late}},
			wantID: "b-1",
		},
		{
			name:   "the one closed last wins among closed",
			rbs:    []RetroBead{{ID: "b-1", Key: "k", ClosedAt: late}, {ID: "b-2", Key: "k", ClosedAt: early}, {ID: "b-3", Key: "k", ClosedAt: early}},
			wantID: "b-1",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			idx := newRetroPlanIndex(nil, tc.rbs)
			if got := idx.byKey["k"].ID; got != tc.wantID {
				t.Errorf("byKey[k].ID = %q, want %q", got, tc.wantID)
			}
		})
	}
}

func TestCitedRetroItems(t *testing.T) {
	byItem := map[string]RetroItem{
		"old": {ID: "old", New: false},
		"new": {ID: "new", New: true},
	}
	for _, tc := range []struct {
		name      string
		ids       []string
		wantIDs   []string
		wantFresh bool
	}{
		{"unknown skipped and duplicates kept once in order", []string{"missing", "old", "new", "old"}, []string{"old", "new"}, true},
		{"only old items is not fresh", []string{"old"}, []string{"old"}, false},
		{"all unknown", []string{"missing"}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cited, fresh := citedRetroItems(tc.ids, byItem)
			var ids []string
			for _, it := range cited {
				ids = append(ids, it.ID)
			}
			if !slices.Equal(ids, tc.wantIDs) || fresh != tc.wantFresh {
				t.Errorf("got ids=%v fresh=%v, want ids=%v fresh=%v", ids, fresh, tc.wantIDs, tc.wantFresh)
			}
		})
	}
}

func TestMatchRetroBead(t *testing.T) {
	closed := retroNow.Add(-24 * time.Hour)
	byKey := map[string]RetroBead{
		"open-key":   {ID: "b-7", Key: "open-key", Open: true},
		"closed-key": {ID: "b-8", Key: "closed-key", ClosedAt: closed},
	}
	before := RetroItem{ID: "f-1", New: true, Last: closed.Add(-time.Hour)}
	after := RetroItem{ID: "f-2", New: true, Last: closed.Add(time.Hour)}
	oldAfter := RetroItem{ID: "f-3", Last: closed.Add(time.Hour)} // not new: no news
	for _, tc := range []struct {
		name        string
		finding     RetroFinding
		cited       []RetroItem
		wantTarget  string
		wantRelated string
		wantDrop    string
	}{
		{"explicit bead preserved", RetroFinding{Key: "closed-key", Bead: "b-42"}, []RetroItem{before}, "b-42", "", ""},
		{"unknown key stays a new bead", RetroFinding{Key: "brand-new"}, []RetroItem{before}, "", "", ""},
		{"open key reroutes to its bead", RetroFinding{Key: "open-key"}, []RetroItem{before}, "b-7", "", ""},
		{"closed after the friction drops", RetroFinding{Key: "closed-key"}, []RetroItem{before, oldAfter}, "", "", "b-8 tracked it and was closed after this friction"},
		{"friction after the close is new and related", RetroFinding{Key: "closed-key"}, []RetroItem{before, after}, "", "b-8", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target, related, why := matchRetroBead(tc.finding, byKey, tc.cited)
			if target != tc.wantTarget || related != tc.wantRelated || why != tc.wantDrop {
				t.Errorf("got (%q, %q, %q), want (%q, %q, %q)", target, related, why, tc.wantTarget, tc.wantRelated, tc.wantDrop)
			}
		})
	}
}

func TestPlanCommentAction(t *testing.T) {
	byID := map[string]RetroBead{
		"b-7": {ID: "b-7", Key: "loops", Open: true, Title: "Loops", Cited: map[string]bool{"f-1": true, "r:main.red": true}},
		"b-8": {ID: "b-8", Key: "closed", Open: false},
	}
	for _, tc := range []struct {
		name     string
		id       string
		cited    []RetroItem
		wantIDs  []string
		wantDrop string
	}{
		{"unknown bead", "b-99", []RetroItem{{ID: "f-2", New: true}}, nil, "b-99 is not an open retro bead"},
		{"closed bead", "b-8", []RetroItem{{ID: "f-2", New: true}}, nil, "b-8 is not an open retro bead"},
		{"only old or already cited bead drops", "b-7", []RetroItem{{ID: "f-1", New: true}, {ID: "f-2", New: false}}, nil, "nothing b-7 does not already name"},
		{"keeps uncited new bead and recurring repowide item", "b-7", []RetroItem{
			{ID: "f-1", New: true},
			{ID: "f-2", New: false},
			{ID: "f-3", New: true},
			{ID: "r:main.red", New: true, Repowide: true},
		}, []string{"f-3", "r:main.red"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			act, kept, drop := planCommentAction(tc.id, byID, tc.cited)
			if drop != tc.wantDrop {
				t.Fatalf("drop = %q, want %q", drop, tc.wantDrop)
			}
			var ids []string
			for _, it := range kept {
				ids = append(ids, it.ID)
			}
			if !slices.Equal(ids, tc.wantIDs) {
				t.Errorf("kept = %v, want %v", ids, tc.wantIDs)
			}
			if drop == "" && (act.Bead != "b-7" || act.Key != "loops" || act.Title != "Loops") {
				t.Errorf("action = %+v", act)
			}
		})
	}
}

func TestPlanNewBeadAction(t *testing.T) {
	longTitle := "@user " + strings.Repeat("a", 120)
	for _, tc := range []struct {
		name      string
		finding   RetroFinding
		wantTitle string
		wantDrop  string
	}{
		{"missing title", RetroFinding{Key: "k", Problem: "p", Check: "c"}, "", "no title"},
		{"missing problem", RetroFinding{Key: "k", Title: "t", Check: "c"}, "", "no problem"},
		{"missing check", RetroFinding{Key: "k", Title: "t", Problem: "p"}, "", "no check"},
		{"valid title defanged and clipped", RetroFinding{Key: "k", Title: longTitle, Problem: "p", Check: "c"}, clip(Defang(longTitle), 100), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			act, drop := planNewBeadAction(tc.finding)
			if drop != tc.wantDrop {
				t.Fatalf("drop = %q, want %q", drop, tc.wantDrop)
			}
			if drop == "" && (act.Key != tc.finding.Key || act.Title != tc.wantTitle) {
				t.Errorf("got Key=%q Title=%q, want Key=%q Title=%q", act.Key, act.Title, tc.finding.Key, tc.wantTitle)
			}
		})
	}
}

func TestPlanRetroFinding(t *testing.T) {
	idx := newRetroPlanIndex(
		[]RetroItem{{ID: "f-1", New: true}, {ID: "f-2", New: true}},
		[]RetroBead{{ID: "b-7", Key: "canonical-key", Open: true, Title: "Canonical"}},
	)
	for _, tc := range []struct {
		name     string
		doneInit map[string]bool
		finding  RetroFinding
		wantDrop string
		wantDone bool
	}{
		{
			name:     "duplicate checked on canonical issue key",
			doneInit: map[string]bool{"canonical-key": true},
			finding:  RetroFinding{Key: "alias-key", Bead: "b-7", Items: []string{"f-1"}},
			wantDrop: "a second finding on the same pattern",
			wantDone: true,
		},
		{
			name:     "dropped incomplete finding does not mark done",
			doneInit: map[string]bool{},
			finding:  RetroFinding{Key: "fresh-key", Title: "t", Items: []string{"f-1"}},
			wantDrop: "no problem",
			wantDone: false,
		},
		{
			name:     "accepted comment marks canonical issue key done",
			doneInit: map[string]bool{},
			finding:  RetroFinding{Key: "alias-key", Bead: "b-7", Items: []string{"f-2"}},
			wantDrop: "",
			wantDone: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			done := map[string]bool{}
			for k, v := range tc.doneInit {
				done[k] = v
			}
			a, drop := planRetroFinding(tc.finding, idx, done, "o/f", retroNow)
			if drop != tc.wantDrop {
				t.Fatalf("drop = %q, want %q", drop, tc.wantDrop)
			}
			key := tc.finding.Key
			if a.Key != "" {
				key = a.Key
			} else if tc.finding.Bead == "b-7" {
				key = "canonical-key"
			}
			if done[key] != tc.wantDone {
				t.Errorf("done[%q] = %v, want %v", key, done[key], tc.wantDone)
			}
		})
	}
}

func TestFormatRetroAction(t *testing.T) {
	for _, tc := range []struct {
		name       string
		action     RetroAction
		finding    RetroFinding
		cited      []RetroItem
		wantSubstr []string
		wantNoSub  string
		wantItems  []string
	}{
		{
			name:       "new bead without versions omits commits line",
			action:     RetroAction{Key: "slow-ci", Title: "Slow"},
			finding:    RetroFinding{Key: "slow-ci", Problem: "prob", Check: "chk"},
			cited:      []RetroItem{{ID: "f-1", New: true}},
			wantSubstr: []string{"## Problem\nprob", "## Check\nchk", "\nItems: f-1\n\n" + marker("slow-ci", retroNow)},
			wantNoSub:  "Factory commits:",
			wantItems:  []string{"f-1"},
		},
		{
			name:   "comment deduplicates and sorts versions",
			action: RetroAction{Bead: "b-7", Key: "loops"},
			cited: []RetroItem{
				{ID: "f-1", New: true, Versions: []string{"unknown", "0123abcd"}},
				{ID: "f-2", New: true, Versions: []string{"0123abcd"}},
			},
			wantSubstr: []string{
				"Seen again since the last retro:\n\n",
				"Factory commits: [0123abcd](https://github.com/o/f/tree/0123abcd), unknown\n",
				"\nItems: f-1, f-2\n\n" + marker("loops", retroNow),
			},
			wantItems: []string{"f-1", "f-2"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := tc.action
			formatRetroAction(&a, tc.finding, tc.cited, "o/f", retroNow)
			if !slices.Equal(a.Items, tc.wantItems) {
				t.Errorf("Items = %v, want %v", a.Items, tc.wantItems)
			}
			for _, sub := range tc.wantSubstr {
				if !strings.Contains(a.Body, sub) {
					t.Errorf("Body missing %q:\n%s", sub, a.Body)
				}
			}
			if tc.wantNoSub != "" && strings.Contains(a.Body, tc.wantNoSub) {
				t.Errorf("Body unexpectedly contains %q:\n%s", tc.wantNoSub, a.Body)
			}
		})
	}
}
