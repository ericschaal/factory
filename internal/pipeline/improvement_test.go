package pipeline

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/events"
)

func TestImprovementTrail(t *testing.T) {
	t.Parallel()
	day := retroNow
	items := []RetroItem{{ID: "f-1", New: true, Counts: map[string]int{events.Escalated: 1}, Rounds: 1}}
	for _, tc := range []struct{ name, metric, want string }{
		{name: "observed", metric: events.Escalated, want: events.Escalated},
		{name: "unobserved", metric: "arbitrary", want: "changes-requested"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := fmt.Sprintf(`{"findings":[{"key":"asks","title":"Fewer questions","problem":"Asks","check":"Less","metric":%q,"items":["f-1"]}]}`, tc.metric)
			acts, _, err := PlanRetro(raw, items, nil, "org/factory", day)
			if err != nil || len(acts) != 1 {
				t.Fatalf("actions %v err %v", acts, err)
			}
			shaped := KeepRetroTrail(acts[0].Body, "rewritten")
			b, ok := parseRetroBead(retroBead("f-2", "closed", shaped), nil)
			if !ok || b.Metric != tc.want || !b.Cited["f-1"] {
				t.Fatalf("lost signal: %s", shaped)
			}
		})
	}
}

func TestImprovementMergeIDs(t *testing.T) {
	t.Parallel()
	beads := []RetroBead{{ID: "fix", Metric: "rework"}}
	for _, tc := range []struct {
		id string
		ok bool
	}{
		{strings.Repeat("a", 40), true},
		{strings.Repeat("b", 64), true},
		{strings.Repeat("a", 65), false},
		{"123abcd+dirty", false},
		{"--all", false},
	} {
		log := []events.Event{{Event: events.PRMerged, Bead: "fix", Detail: tc.id}}
		if got := Improvements(beads, log); (len(got) == 1) != tc.ok {
			t.Errorf("merge id %q yielded %+v", tc.id, got)
		}
	}
}

func TestImprovementDeployment(t *testing.T) {
	t.Parallel()
	day := retroNow
	beads := []RetroBead{{ID: "fix", Metric: events.Escalated, Key: "fewer", Cited: map[string]bool{"f-1": true}}}
	log := []events.Event{{Event: events.PRMerged, Detail: "aaaaaaa", Bead: "fix", Time: day}}
	c := Improvements(beads, log)[0]
	if versions := c.Versions(nil, "bbbbbbb+dirty", day); len(versions) > 0 {
		t.Fatal("dirty build counts as deployed")
	}
	if _, ok := c.Check(nil, map[string]bool{"bbbbbbb": false}, day); ok {
		t.Fatal("a merge alone was a deployment")
	}
	deployed, ok := c.Check(nil, map[string]bool{"bbbbbbb": true}, day.Add(time.Hour))
	if !ok || deployed.Event != events.ImprovementDeployed {
		t.Fatal(deployed)
	}
	log = append(log, deployed)
	c = Improvements(beads, log)[0]
	if _, ok := c.Check(nil, nil, day.Add(RetroWindow)); ok {
		t.Fatal("too soon")
	}
	if _, ok := c.Check(nil, nil, c.Deployed.Add(RetroWindow)); ok {
		t.Fatal("insufficient sample")
	}
	late := c.Deployed.Add(4 * RetroWindow)
	inconclusive, ok := c.Check(nil, nil, late)
	if !ok || !strings.Contains(inconclusive.Detail, "inconclusive") {
		t.Fatal(inconclusive)
	}

	r := RetroRepo{Public: true, Name: "factory"}
	for i := range 10 {
		for _, v := range []string{"aaaaaaa", "bbbbbbb", "ccccccc"} {
			at := day.Add(-time.Hour)
			if v != "aaaaaaa" {
				at = c.Deployed.Add(time.Hour)
			}
			r.Events = append(r.Events, events.Event{Event: events.RunEnded, Bead: "f-1", Run: fmt.Sprintf("%s%d", v, i), Version: v, Time: at})
			if i == 0 || v != "bbbbbbb" {
				r.Events = append(r.Events, events.Event{Event: events.Escalated, Version: v, Time: at})
			}
		}
	}
	repos := []RetroRepo{r, {Name: "unrelated", Events: r.Events}}
	if got := c.Versions(repos, "", late); !slices.Equal(got, []string{"bbbbbbb", "ccccccc"}) {
		t.Fatal(got)
	}
	result, ok := c.Check(repos, map[string]bool{"bbbbbbb": true}, late)
	if !ok || result.Event != events.ImprovementChecked || !strings.Contains(result.Detail, "100.0 per 100 runs (10 runs), after deployment 10.0 per 100 runs (10 runs)") {
		t.Fatal(result)
	}
	log = append(log, result)
	if len(Improvements(beads, log)) != 0 || len(ImprovementChecks(log, day, late.Add(time.Hour))) != 1 {
		t.Fatal("check repeated")
	}
}

func TestImprovementCostAndRework(t *testing.T) {
	t.Parallel()
	r := RetroRepo{Name: "private-repo"}
	for i := range 10 {
		for _, after := range []bool{false, true} {
			ev := events.Event{Time: retroNow.Add(-time.Hour), Run: fmt.Sprint(i, after), Bead: "secret", Event: events.RunEnded,
				Mode: "changes", Version: "abcdef0", Model: "codex:gpt-6.2-sol", Usage: &agentrun.Usage{Input: 1e6, NoPrice: true}}
			if after {
				ev.Time = retroNow.Add(time.Hour)
				ev.Usage.Input /= 2
				if i >= 2 {
					ev.Mode = "new"
				}
			}
			r.Events = append(r.Events, ev)
		}
	}
	c := Improvement{Merged: retroNow, Deployed: retroNow}
	c.Cited = map[string]bool{retroRepoName(r) + "/anon": true}
	for _, tc := range []struct{ metric, before, after string }{
		{"cost", "$2.000 API equivalent per run", "$1.000 API equivalent per run"},
		{"rework", "100.0 per 100 runs", "20.0 per 100 runs"},
	} {
		t.Run(tc.metric, func(t *testing.T) {
			c.Metric = tc.metric
			repos := []RetroRepo{r, {Name: "unrelated", Events: r.Events}}
			e, ok := c.Check(repos, map[string]bool{"abcdef0": true}, retroNow.Add(RetroWindow))
			if !ok || !strings.Contains(e.Detail, tc.before+" (10 runs)") || !strings.Contains(e.Detail, tc.after+" (10 runs)") ||
				strings.Contains(e.Detail, "secret") || strings.Contains(e.Detail, r.Name) {
				t.Fatal(e)
			}
		})
	}
	c.Metric = "cost"
	r.Events[0].Usage = nil
	if _, ok := c.Check([]RetroRepo{r}, map[string]bool{"abcdef0": true}, retroNow.Add(RetroWindow)); ok {
		t.Fatal("compared incomplete prices")
	}
}

func TestRetroRepeatedChanges(t *testing.T) {
	t.Parallel()
	last := retroNow.Add(-time.Hour)
	run := events.Event{Event: events.RunEnded, Mode: "changes", Bead: "f", Version: "abcdef0", Time: last}
	r := RetroRepo{Public: true, Events: []events.Event{run}}
	if items := RetroItems([]RetroRepo{r}, retroNow.Add(-RetroWindow), last); len(items) != 0 {
		t.Fatal("one change alone counted as recurring friction")
	}
	run.Time = retroNow
	r.Events = append(r.Events, run)
	items := RetroItems([]RetroRepo{r}, retroNow.Add(-RetroWindow), last)
	if len(items) != 1 || !items[0].New || items[0].Unknown != 2 || !slices.Equal(items[0].Versions, []string{"abcdef0"}) ||
		retroMetric("", items) != "rework" {
		t.Fatalf("repeated changes without usage: %+v", items)
	}
	if AnyNew(RetroItems([]RetroRepo{r}, retroNow.Add(-RetroWindow), retroNow)) {
		t.Fatal("same changes reported twice")
	}
}

func TestRetroUsage(t *testing.T) {
	t.Parallel()
	end := events.Event{Time: retroNow, Event: events.RunEnded, Run: "r", Bead: "secret", Version: "abcdef0"}
	end.Measure("codex:gpt-6.3-astra", agentrun.Result{Usage: agentrun.Usage{Input: 1e6, NoPrice: true}})
	r := RetroRepo{Name: "private-app", Events: []events.Event{
		{Event: events.RunStarted, Run: "r", Detail: "implement-bead changes", Time: retroNow.Add(-time.Hour)}, end, end,
	}}
	items := RetroItems([]RetroRepo{r}, retroNow.Add(-RetroWindow), time.Time{})
	if len(items) != 1 || items[0].Estimated != 8 || items[0].ReworkUSD != 8 || items[0].Changes != 1 {
		t.Fatalf("%+v", items)
	}
	if s := RetroSummary(items); strings.Contains(s, "secret") || !strings.Contains(s, "$8.00 estimated") {
		t.Fatal(s)
	}
}
