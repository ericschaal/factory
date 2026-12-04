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
		{"fenced", "```json\n" + `{"findings":[{"key":"slow-ci","title":"t","problem":"p","check":"k","items":["f-1"]}]}` + "\n```", []string{"new slow-ci"}, 0, false},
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
		{"bad key", `{"findings":[{"key":"Bad Key","title":"t","problem":"p","check":"k","items":["f-1"]}]}`, nil, 1, false},
		{"no check", `{"findings":[{"key":"abc","title":"t","problem":"p","items":["f-1"]}]}`, nil, 1, false},
		{"no title", `{"findings":[{"key":"abc","problem":"p","check":"k","items":["f-1"]}]}`, nil, 1, false},
		{"same pattern twice", `{"findings":[{"key":"abc","title":"t","problem":"p","check":"k","items":["f-1"]},{"key":"abc","title":"t","problem":"p","check":"k","items":["f-3"]}]}`, []string{"new abc"}, 1, false},
		{"at most three", `{"findings":[{"key":"aaa","title":"t","problem":"p","check":"k","items":["f-1"]},{"key":"bbb","title":"t","problem":"p","check":"k","items":["f-1"]},{"key":"ccc","title":"t","problem":"p","check":"k","items":["f-1"]},{"key":"ddd","title":"t","problem":"p","check":"k","items":["f-1"]}]}`, []string{"new aaa", "new bbb", "new ccc"}, 1, false},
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
