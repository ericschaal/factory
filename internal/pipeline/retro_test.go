package pipeline

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github/ghtype"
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

func issue(n int, state, author string, body string, comments ...ghtype.IssueComment) ghtype.Issue {
	return ghtype.Issue{Number: n, Title: "Issue", State: state, Author: ghtype.Login{Login: author}, Body: body, Comments: comments,
		URL: "https://github.com/o/f/issues/" + string(rune('0'+n))}
}

func TestRetroIssues(t *testing.T) {
	day1, day2, day3 := retroNow.Add(-72*time.Hour), retroNow.Add(-48*time.Hour), retroNow.Add(-24*time.Hour)
	list := []ghtype.Issue{
		issue(1, "OPEN", "me", "body\nItems: f-1, f-2\n"+marker("review-loops", day1),
			ghtype.IssueComment{Author: ghtype.Login{Login: "me"}, Body: "more\n" + marker("review-loops", day2)},
			ghtype.IssueComment{Author: ghtype.Login{Login: "someone"}, Body: marker("review-loops", retroNow)}),
		issue(2, "CLOSED", "me", marker("red-ci", day3)),
		issue(3, "OPEN", "me", "labelled by hand"),
	}
	got, last := RetroIssues(list)
	if len(got) != 2 || got[0].Key != "review-loops" || !got[0].Last.Equal(day2) || got[1].Open || !got[0].Cited["f-2"] || got[0].Cited["f-3"] {
		t.Errorf("issues %+v", got)
	}
	if !last.Equal(day3) {
		t.Errorf("last = %v, want %v: another account's marker does not count", last, day3)
	}
	if RetroDue(last, retroNow.Add(-time.Hour)) || !RetroDue(last, retroNow) || !RetroDue(time.Time{}, retroNow) {
		t.Error("RetroDue")
	}
	if s := RetroSince(got, day1); len(s) != 2 || s[0].Number != 2 {
		t.Errorf("RetroSince %+v", s)
	}
}

func TestPlanRetro(t *testing.T) {
	items := []RetroItem{{ID: "f-1", New: true, Versions: []string{"0123abcd+dirty", "unknown"}}, {ID: "f-2"}, {ID: "f-3", New: true}, {ID: "f:main.red", New: true, Repowide: true}}
	issues := []RetroIssue{
		{Number: 7, Key: "review-loops", Open: true, Title: "Review loops", URL: "u7", Cited: map[string]bool{"f-1": true, "f:main.red": true}},
		{Number: 8, Key: "red-ci", ClosedAt: retroNow.Add(-48 * time.Hour)},
		{Number: 9, Key: "old-thing", ClosedAt: retroNow.Add(-30 * 24 * time.Hour)},
	}
	for _, tc := range []struct {
		name, answer string
		want         []string // "#N" for a comment, "new <key>" for an issue
		dropped      int
		err          bool
	}{
		{"new issue", `{"findings":[{"key":"slow-ci","title":"CI is slow","problem":"p","check":"k","items":["f-1","f-2"]}]}`, []string{"new slow-ci"}, 0, false},
		{"none", `{"findings":[]}`, nil, 0, false},
		{"prose", `Here is what I found`, nil, 0, true},
		{"comment", `{"findings":[{"key":"x-y-z","issue":7,"title":"ignored","items":["f-3"]}]}`, []string{"#7"}, 0, false},
		{"known key becomes a comment", `{"findings":[{"key":"review-loops","title":"t","problem":"p","check":"k","items":["f-1","f-3"]}]}`, []string{"#7"}, 0, false},
		{"nothing the issue does not name", `{"findings":[{"key":"review-loops","issue":7,"items":["f-1","f-2"]}]}`, nil, 1, false},
		{"a repo-wide item recurs", `{"findings":[{"key":"review-loops","issue":7,"items":["f:main.red"]}]}`, []string{"#7"}, 0, false},
		{"closed lately", `{"findings":[{"key":"red-ci","title":"t","problem":"p","check":"k","items":["f-1"]}]}`, nil, 1, false},
		{"closed long ago is filed again", `{"findings":[{"key":"old-thing","title":"t","problem":"p","check":"k","items":["f-1"]}]}`, []string{"new old-thing"}, 0, false},
		{"made-up issue", `{"findings":[{"key":"abc","issue":42,"problem":"p","check":"k","items":["f-1"]}]}`, nil, 1, false},
		{"closed issue", `{"findings":[{"key":"abc","issue":8,"problem":"p","check":"k","items":["f-1"]}]}`, nil, 1, false},
		{"only old items", `{"findings":[{"key":"abc","title":"t","problem":"p","check":"k","items":["f-2"]}]}`, nil, 1, false},
		{"unknown items", `{"findings":[{"key":"abc","title":"t","problem":"p","check":"k","items":["zz"]}]}`, nil, 1, false},
		{"bad key", `{"findings":[{"key":"Bad Key","title":"t","problem":"p","check":"k","items":["f-1"]}]}`, nil, 0, true},
		{"no check", `{"findings":[{"key":"abc","title":"t","problem":"p","items":["f-1"]}]}`, nil, 1, false},
		{"no title", `{"findings":[{"key":"abc","problem":"p","check":"k","items":["f-1"]}]}`, nil, 1, false},
		{"same pattern twice", `{"findings":[{"key":"abc","title":"t","problem":"p","check":"k","items":["f-1"]},{"key":"abc","title":"t","problem":"p","check":"k","items":["f-3"]}]}`, []string{"new abc"}, 1, false},
		{"at most three", `{"findings":[{"key":"aaa","title":"t","problem":"p","check":"k","items":["f-1"]},{"key":"bbb","title":"t","problem":"p","check":"k","items":["f-1"]},{"key":"ccc","title":"t","problem":"p","check":"k","items":["f-1"]},{"key":"ddd","title":"t","problem":"p","check":"k","items":["f-1"]}]}`, nil, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			acts, dropped, err := PlanRetro(tc.answer, items, issues, "o/f", retroNow)
			if (err != nil) != tc.err {
				t.Fatalf("err = %v", err)
			}
			var got []string
			for _, a := range acts {
				if a.Issue != 0 {
					got = append(got, "#"+strings.TrimPrefix(a.IssueURL, "u"))
				} else {
					got = append(got, "new "+a.Key)
				}
				if slices.Contains(a.Items, "f-1") && !strings.Contains(a.Body, "Factory commits: [0123abcd+dirty](https://github.com/o/f/tree/0123abcd), unknown\n") {
					t.Errorf("body does not name the versions: %q", a.Body)
				}
				if a.Issue == 0 && (!strings.Contains(a.Body, "## Problem\np\n\n## Evidence\n- f-") || !strings.Contains(a.Body, "## Check\nk")) {
					t.Errorf("issue body is not the A3: %q", a.Body)
				}
				if !strings.HasSuffix(a.Body, marker(a.Key, retroNow)) {
					t.Errorf("body has no marker: %q", a.Body)
				}
				if a.Issue != 0 && (strings.Contains(a.Body, "again\"") || strings.Contains(a.Body, "f-1") || !strings.Contains(a.Body, "- f-3") && !strings.Contains(a.Body, "- f:main.red")) {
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
			it.recordUsage(tc.ev, last)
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

func TestRetroIssueScanText(t *testing.T) {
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
			var ri RetroIssue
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

func TestParseRetroIssue(t *testing.T) {
	day1, day2 := retroNow.Add(-48*time.Hour), retroNow.Add(-24*time.Hour)
	for _, tc := range []struct {
		name      string
		issue     ghtype.Issue
		wantOK    bool
		wantOpen  bool
		wantLast  time.Time
		wantCited string
		skipCited string
	}{
		{
			name:   "hand-labelled without marker is excluded",
			issue:  issue(1, "OPEN", "me", "no marker here"),
			wantOK: false,
		},
		{
			name: "only author comments are scanned",
			issue: issue(2, "OPEN", "bot", "Items: f-1\n"+marker("loops", day1),
				ghtype.IssueComment{Author: ghtype.Login{Login: "bot"}, Body: "Items: f-2\n" + marker("loops", day2)},
				ghtype.IssueComment{Author: ghtype.Login{Login: "other"}, Body: "Items: f-3\n" + marker("loops", retroNow)},
			),
			wantOK:    true,
			wantOpen:  true,
			wantLast:  day2,
			wantCited: "f-2",
			skipCited: "f-3",
		},
		{
			name:     "closed issue sets Open false",
			issue:    issue(3, "CLOSED", "me", marker("red-ci", day1)),
			wantOK:   true,
			wantOpen: false,
			wantLast: day1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ri, ok := parseRetroIssue(tc.issue)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if ri.Open != tc.wantOpen || !ri.Last.Equal(tc.wantLast) {
				t.Errorf("got Open=%v Last=%v, want Open=%v Last=%v", ri.Open, ri.Last, tc.wantOpen, tc.wantLast)
			}
			if tc.wantCited != "" && !ri.Cited[tc.wantCited] {
				t.Errorf("expected cited %q in %v", tc.wantCited, ri.Cited)
			}
			if tc.skipCited != "" && ri.Cited[tc.skipCited] {
				t.Errorf("unexpected cited %q in %v", tc.skipCited, ri.Cited)
			}
		})
	}
}

func TestNewRetroPlanIndex(t *testing.T) {
	for _, tc := range []struct {
		name       string
		issues     []RetroIssue
		wantNumber int
	}{
		{
			name: "open replaces earlier closed with same key",
			issues: []RetroIssue{
				{Number: 1, Key: "k", Open: false},
				{Number: 2, Key: "k", Open: true},
			},
			wantNumber: 2,
		},
		{
			name: "closed does not replace earlier open with same key",
			issues: []RetroIssue{
				{Number: 1, Key: "k", Open: true},
				{Number: 2, Key: "k", Open: false},
			},
			wantNumber: 1,
		},
		{
			name: "first wins when state matches",
			issues: []RetroIssue{
				{Number: 1, Key: "k", Open: false},
				{Number: 2, Key: "k", Open: false},
			},
			wantNumber: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			idx := newRetroPlanIndex(nil, tc.issues)
			if got := idx.byKey["k"].Number; got != tc.wantNumber {
				t.Errorf("byKey[k].Number = %d, want %d", got, tc.wantNumber)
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

func TestMatchRetroIssue(t *testing.T) {
	byKey := map[string]RetroIssue{
		"open-key":   {Number: 7, Key: "open-key", Open: true},
		"recent-key": {Number: 8, Key: "recent-key", ClosedAt: retroNow.Add(-RetroKeepClosed + time.Hour)},
		"stale-key":  {Number: 9, Key: "stale-key", ClosedAt: retroNow.Add(-RetroKeepClosed)},
	}
	for _, tc := range []struct {
		name      string
		finding   RetroFinding
		wantIssue int
		wantDrop  string
	}{
		{"explicit issue preserved", RetroFinding{Key: "recent-key", Issue: 42}, 42, ""},
		{"unknown key stays new issue", RetroFinding{Key: "brand-new"}, 0, ""},
		{"open key reroutes to issue", RetroFinding{Key: "open-key"}, 7, ""},
		{"closed within RetroKeepClosed drops", RetroFinding{Key: "recent-key"}, 0, "#8 tracked it and was closed lately"},
		{"closed at RetroKeepClosed boundary files anew", RetroFinding{Key: "stale-key"}, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotIssue, gotDrop := matchRetroIssue(tc.finding, byKey, retroNow)
			if gotIssue != tc.wantIssue || gotDrop != tc.wantDrop {
				t.Errorf("got (%d, %q), want (%d, %q)", gotIssue, gotDrop, tc.wantIssue, tc.wantDrop)
			}
		})
	}
}

func TestPlanCommentAction(t *testing.T) {
	byNumber := map[int]RetroIssue{
		7: {Number: 7, Key: "loops", Open: true, Title: "Loops", URL: "u7", Cited: map[string]bool{"f-1": true, "r:main.red": true}},
		8: {Number: 8, Key: "closed", Open: false},
	}
	for _, tc := range []struct {
		name     string
		issueNum int
		cited    []RetroItem
		wantIDs  []string
		wantDrop string
	}{
		{"unknown issue", 99, []RetroItem{{ID: "f-2", New: true}}, nil, "#99 is not an open retro issue"},
		{"closed issue", 8, []RetroItem{{ID: "f-2", New: true}}, nil, "#8 is not an open retro issue"},
		{"only old or already cited bead drops", 7, []RetroItem{{ID: "f-1", New: true}, {ID: "f-2", New: false}}, nil, "nothing #7 does not already name"},
		{"keeps uncited new bead and recurring repowide item", 7, []RetroItem{
			{ID: "f-1", New: true},
			{ID: "f-2", New: false},
			{ID: "f-3", New: true},
			{ID: "r:main.red", New: true, Repowide: true},
		}, []string{"f-3", "r:main.red"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			act, kept, drop := planCommentAction(tc.issueNum, byNumber, tc.cited)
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
			if drop == "" && (act.Issue != 7 || act.Key != "loops" || act.IssueTitle != "Loops" || act.IssueURL != "u7") {
				t.Errorf("action = %+v", act)
			}
		})
	}
}

func TestPlanNewIssueAction(t *testing.T) {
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
			act, drop := planNewIssueAction(tc.finding)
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
		[]RetroIssue{{Number: 7, Key: "canonical-key", Open: true, Title: "Canonical", URL: "u7"}},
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
			finding:  RetroFinding{Key: "alias-key", Issue: 7, Items: []string{"f-1"}},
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
			finding:  RetroFinding{Key: "alias-key", Issue: 7, Items: []string{"f-2"}},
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
			} else if tc.finding.Issue == 7 {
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
			name:       "new issue without versions omits commits line",
			action:     RetroAction{Key: "slow-ci", Title: "Slow"},
			finding:    RetroFinding{Key: "slow-ci", Problem: "prob", Check: "chk"},
			cited:      []RetroItem{{ID: "f-1", New: true}},
			wantSubstr: []string{"## Problem\nprob", "## Check\nchk", "\nItems: f-1\n\n" + marker("slow-ci", retroNow)},
			wantNoSub:  "Factory commits:",
			wantItems:  []string{"f-1"},
		},
		{
			name:   "comment deduplicates and sorts versions",
			action: RetroAction{Issue: 7, Key: "loops"},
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
