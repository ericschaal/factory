package pipeline

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/events"
)

func TestReadLastAudit(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	merged := func(m int, bead string) events.Event {
		return events.Event{Time: at(m), Event: events.PRMerged, Bead: bead, Detail: "sha"}
	}
	for _, c := range []struct {
		name   string
		evs    []events.Event
		commit string
		ok     bool
		merged []string
	}{
		{"none yet: every merge counts", []events.Event{merged(1, "a"), merged(2, "b")}, "", false, []string{"a", "b"}},
		{"after a success: only later merges", []events.Event{
			merged(1, "a"), {Time: at(2), Event: events.AuditStarted}, {Time: at(3), Event: events.AuditEnded, Detail: "abc123"}, merged(4, "b"),
		}, "abc123", true, []string{"b"}},
		{"a merge during the run counts toward the next", []events.Event{
			merged(1, "a"), {Time: at(2), Event: events.AuditStarted}, merged(3, "b"), {Time: at(4), Event: events.AuditEnded, Detail: "abc123"}, merged(5, "c"),
		}, "abc123", true, []string{"b", "c"}},
		{"a merge during a failed run, then a success", []events.Event{
			merged(1, "a"), {Time: at(2), Event: events.AuditStarted}, merged(3, "b"), {Time: at(4), Event: events.AuditEnded, Detail: AuditFailedDetail("x")},
			{Time: at(65), Event: events.AuditStarted}, merged(66, "c"), {Time: at(67), Event: events.AuditEnded, Detail: "def456"},
		}, "def456", true, []string{"c"}},
		{"a failure keeps the count and the commit", []events.Event{
			{Time: at(2), Event: events.AuditStarted}, {Time: at(3), Event: events.AuditEnded, Detail: "abc123"}, merged(4, "b"),
			{Time: at(5), Event: events.AuditStarted}, {Time: at(6), Event: events.AuditEnded, Detail: AuditFailedDetail("no result")}, merged(7, "c"),
		}, "abc123", false, []string{"b", "c"}},
		{"one that never ended is not ok", []events.Event{
			{Time: at(2), Event: events.AuditStarted}, {Time: at(3), Event: events.AuditEnded, Detail: "abc123"}, {Time: at(5), Event: events.AuditStarted},
		}, "abc123", false, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := ReadLastAudit(c.evs)
			if l.Commit != c.commit || l.OK != c.ok || !slices.Equal(l.Merged, c.merged) {
				t.Errorf("got commit %q ok %v merged %v, want %q %v %v", l.Commit, l.OK, l.Merged, c.commit, c.ok, c.merged)
			}
		})
	}
}

func TestAuditNowShouldList(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name           string
		merges         int
		forced         bool
		failedRecently bool
		want           bool
	}{
		{"forced below threshold", AuditMerges - 1, true, false, true},
		{"below threshold", AuditMerges - 1, false, false, false},
		{"at threshold", AuditMerges, false, false, true},
		{"above threshold", AuditMerges + 1, false, false, true},
		{"waiting after failure", AuditMerges, false, true, false},
		{"forced while waiting after failure", AuditMerges, true, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := AuditNow{Fetched: true, FreeSlot: true, Forced: c.forced, Now: now}
			n.Last.Merged = make([]string, c.merges)
			if c.failedRecently {
				n.Last.Started = now.Add(-AuditRetry + time.Minute)
			}
			if got := n.ShouldList(); got != c.want {
				t.Errorf("ShouldList = %v, want %v", got, c.want)
			}
		})
	}
}

func TestAuditDue(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	many := func(n int, prefix string) []string {
		var out []string
		for i := range n {
			out = append(out, fmt.Sprintf("%s-%d", prefix, i))
		}
		return out
	}
	enough := LastAudit{Commit: "abc", OK: true, Started: now.Add(-24 * time.Hour), Merged: many(AuditMerges, "m")}
	ready := AuditNow{Fetched: true, FreeSlot: true, Last: enough, Now: now}
	with := func(f func(*AuditNow)) AuditNow { n := ready; f(&n); return n }
	closed := func(id string) beadtype.Bead {
		return beadtype.Bead{ID: id, Status: beadtype.StatusClosed, Labels: []string{AuditLabel}}
	}
	for _, c := range []struct {
		name string
		n    AuditNow
		own  []beadtype.Bead
		want bool
	}{
		{"enough merges", ready, nil, true},
		{"one merge short", with(func(n *AuditNow) { n.Last.Merged = many(AuditMerges-1, "m") }), nil, false},
		{"the first audit counts every merge", with(func(n *AuditNow) { n.Last = LastAudit{Merged: many(AuditMerges, "m")} }), nil, true},
		{"its own fixes do not count", with(func(n *AuditNow) { n.Last.Merged = append(many(AuditMerges-1, "m"), "own-1") }), []beadtype.Bead{closed("own-1")}, false},
		{"one of its beads is open", ready, []beadtype.Bead{{ID: "own-1", Status: beadtype.StatusOpen}}, false},
		{"one in progress", ready, []beadtype.Bead{{ID: "own-1", Status: beadtype.StatusInProgress}}, false},
		{"one deferred", ready, []beadtype.Bead{{ID: "own-1", Status: beadtype.StatusDeferred}}, false},
		{"the lead set it aside", ready, []beadtype.Bead{{ID: "own-1", Status: beadtype.StatusDeferred, Labels: []string{beadtype.SetAside}}}, true},
		{"all closed", ready, []beadtype.Bead{closed("own-1")}, true},
		{"fetch failed", with(func(n *AuditNow) { n.Fetched = false }), nil, false},
		{"paused", with(func(n *AuditNow) { n.Paused = true }), nil, false},
		{"no free slot", with(func(n *AuditNow) { n.FreeSlot = false }), nil, false},
		{"a planning round holds the repo", with(func(n *AuditNow) { n.Planning = true }), nil, false},
		{"failed within the hour", with(func(n *AuditNow) { n.Last.OK, n.Last.Started = false, now.Add(-AuditRetry+time.Minute) }), nil, false},
		{"forced with few merges", with(func(n *AuditNow) { n.Forced, n.Last.Merged = true, many(1, "m") }), nil, true},
		{"forced while paused", with(func(n *AuditNow) { n.Forced, n.Paused, n.Last.Merged = true, true, nil }), nil, false},
		{"forced with one of its beads open", with(func(n *AuditNow) { n.Forced, n.Last.Merged = true, nil }), []beadtype.Bead{{ID: "own-1", Status: beadtype.StatusOpen}}, false},
		{"unforced with few merges", with(func(n *AuditNow) { n.Last.Merged = many(1, "m") }), nil, false},
		{"failed an hour ago", with(func(n *AuditNow) { n.Last.OK, n.Last.Started = false, now.Add(-AuditRetry) }), nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := AuditDue(c.n, c.own); got != c.want {
				t.Errorf("AuditDue = %v, want %v", got, c.want)
			}
		})
	}
}

func TestPlanAudit(t *testing.T) {
	finding := func(title string) string {
		return fmt.Sprintf(`{"title":%q,"type":"chore","problem":"p @eric","evidence":["a.go:3 dead","abc1234 added it"],"proposal":"delete it"}`, title)
	}
	for _, c := range []struct {
		name    string
		answer  string
		titles  []string
		dropped int
		err     bool
	}{
		{"none", `{"findings":[]}`, nil, 0, false},
		{"one", `{"findings":[` + finding("Dead helper") + `]}`, []string{"Dead helper"}, 0, false},
		{"no evidence", `{"findings":[{"title":"x","type":"bug","problem":"p","evidence":[],"proposal":"q"}]}`, nil, 0, true},
		{"no proposal", `{"findings":[{"title":"x","type":"bug","problem":"p","evidence":["a.go:1"],"proposal":" "}]}`, nil, 1, false},
		{"not the schema", `{"findings":"no"}`, nil, 0, true},
		{"more than AuditMax", `{"findings":[` + strings.Repeat(finding("t")+",", AuditMax) + finding("t") + `]}`, nil, 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			specs, dropped, err := PlanAudit([]byte(c.answer), "old", "new")
			if (err != nil) != c.err {
				t.Fatalf("err %v, want error %v", err, c.err)
			}
			var titles []string
			for _, s := range specs {
				titles = append(titles, s.Title)
				if s.Source != beadtype.Audit || s.Status != "" {
					t.Errorf("%q: labels %v status %q, want an unready bead labelled %s", s.Title, s.Labels, s.Status, AuditLabel)
				}
				if !strings.Contains(s.Description, "- a.go:3 dead") || !strings.HasSuffix(s.Description, "Audited: old..new") || strings.Contains(s.Description, "@eric") {
					t.Errorf("description:\n%s", s.Description)
				}
			}
			if !slices.Equal(titles, c.titles) || len(dropped) != c.dropped {
				t.Errorf("filed %v, dropped %v; want %v and %d dropped", titles, dropped, c.titles, c.dropped)
			}
		})
	}
}

// The first audit has no commit to start from: its range is the head alone.
func TestPlanAuditFirstRange(t *testing.T) {
	specs, _, err := PlanAudit([]byte(`{"findings":[{"title":"t","type":"task","problem":"p","evidence":["a.go:1"],"proposal":"q"}]}`), "", "head")
	if err != nil || len(specs) != 1 || !strings.HasSuffix(specs[0].Description, "\n\nAudited: head") {
		t.Fatalf("specs %+v, err %v", specs, err)
	}
}
