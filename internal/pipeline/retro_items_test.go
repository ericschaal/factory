package pipeline

import (
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
)

func retroEv(hoursAgo int, bead, title, name, detail string) events.Event {
	return events.Event{Time: retroNow.Add(-time.Duration(hoursAgo) * time.Hour), Bead: bead, Title: title, Event: name, Detail: detail}
}

func noteLines(notes []RetroNote) []string {
	var lines []string
	for _, n := range notes {
		lines = append(lines, n.String())
	}
	return lines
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
		{"changes with detail", events.Event{Event: events.ReviewVerdict, Detail: "changes (round 1): bug — nil deref"}, true},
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
			name:         "changes verdict with reasons adds note for public repo",
			ev:           events.Event{Time: retroNow.Add(-2 * time.Hour), Event: events.ReviewVerdict, Detail: "changes (round 1): bug, tests — nil deref; missing test", Version: "v2"},
			public:       true,
			wantRounds:   1,
			wantNew:      true,
			wantVersions: []string{"v2"},
			wantNotes:    []string{events.ReviewVerdict + ": changes (round 1): bug, tests — nil deref; missing test"},
		},
		{
			name:         "changes verdict with reasons drops note for private repo",
			ev:           events.Event{Time: retroNow.Add(-2 * time.Hour), Event: events.ReviewVerdict, Detail: "changes (round 1): bug — secret detail", Version: "v2"},
			public:       false,
			wantRounds:   1,
			wantNew:      true,
			wantVersions: []string{"v2"},
		},
		{
			name:         "changes verdict respects note cap of three",
			initial:      RetroItem{Notes: []RetroNote{{Event: events.ReviewVerdict, Text: "a", New: true}, {Event: events.ReviewVerdict, Text: "b", New: true}, {Event: events.ReviewVerdict, Text: "c", New: true}}, Versions: []string{"v1"}},
			ev:           events.Event{Time: retroNow.Add(-1 * time.Hour), Event: events.ReviewVerdict, Detail: "changes (round 2): bug — fourth note", Version: "v1"},
			public:       true,
			wantRounds:   1,
			wantNew:      true,
			wantVersions: []string{"v1"},
			wantNotes:    []string{events.ReviewVerdict + ": a", events.ReviewVerdict + ": b", events.ReviewVerdict + ": c"},
		},
		{
			name: "noted event displaces review.verdict note when full",
			initial: RetroItem{
				Notes: []RetroNote{
					{Event: events.ReviewVerdict, Text: "changes (round 1): bug — one", New: true},
					{Event: events.ReviewVerdict, Text: "changes (round 2): tests — two", New: true},
					{Event: events.ReviewVerdict, Text: "changes (round 3): rules — three", New: true},
				},
				Versions: []string{"v1"},
			},
			ev:           events.Event{Time: retroNow.Add(-1 * time.Hour), Event: events.Escalated, Detail: "round limit reached", Version: "v1"},
			public:       true,
			wantCountKey: events.Escalated,
			wantCount:    1,
			wantNew:      true,
			wantVersions: []string{"v1"},
			wantNotes: []string{
				events.ReviewVerdict + ": changes (round 1): bug — one",
				events.ReviewVerdict + ": changes (round 2): tests — two",
				events.Escalated + ": round limit reached",
			},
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
			wantNotes:    []string{events.Escalated + " (before the last retro): " + strings.Repeat("x", 200) + "…"},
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
			initial:      RetroItem{Notes: []RetroNote{{Event: events.Escalated, Text: "a", New: true}, {Event: events.RunRetried, Text: "b", New: true}, {Event: events.RunCrashed, Text: "c", New: true}}, Versions: []string{"v1"}},
			ev:           events.Event{Time: retroNow.Add(-1 * time.Hour), Event: events.RunRetried, Detail: "fourth", Version: "v1"},
			public:       true,
			wantCountKey: events.RunRetried,
			wantCount:    1,
			wantNew:      true,
			wantVersions: []string{"v1"},
			wantNotes:    []string{events.Escalated + ": a", events.RunRetried + ": b", events.RunCrashed + ": c"},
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
			if got := noteLines(it.Notes); !slices.Equal(got, tc.wantNotes) {
				t.Errorf("Notes = %v, want %v", got, tc.wantNotes)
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

func TestRetroChangesVerdictSummary(t *testing.T) {
	since, last := retroNow.Add(-RetroWindow), retroNow.Add(-24*time.Hour)

	t.Run("public repo shows reasons indented and private repo shows counts only", func(t *testing.T) {
		pubDetail := ReviewVerdictDetail(contract.ReviewRecord{
			Verdict: contract.VerdictChanges, Round: 1,
			Items: []contract.Item{
				{N: 1, Change: contract.Change{Kind: "bug", Problem: "nil deref in parse"}},
				{N: 2, Change: contract.Change{Kind: "tests", Problem: "missing edge case"}},
			},
		})
		privDetail := ReviewVerdictDetail(contract.ReviewRecord{
			Verdict: contract.VerdictChanges, Round: 1,
			Items: []contract.Item{
				{N: 1, Change: contract.Change{Kind: "rules", Problem: "proprietary token handling"}},
			},
		})
		repos := []RetroRepo{
			{Name: "factory", Public: true, Events: []events.Event{
				retroEv(2, "f-1", "Parser fix", events.ReviewVerdict, pubDetail),
			}},
			{Name: "other", Public: false, Events: []events.Event{
				retroEv(2, "o-1", "Private task", events.ReviewVerdict, privDetail),
			}},
		}
		items := RetroItems(repos, since, last)
		summary := RetroSummary(items)

		wantNote := "    " + events.ReviewVerdict + ": " + pubDetail
		if !strings.Contains(summary, "- f-1 [factory] \"Parser fix\" changes-rounds×1") || !strings.Contains(summary, "\n"+wantNote+"\n") {
			t.Errorf("public summary missing indented review reasons:\n%s", summary)
		}
		privID := "private-" + pseudonym("other") + "/" + pseudonym("other\x00o-1")
		if !strings.Contains(summary, "- "+privID+" [private-"+pseudonym("other")+"] changes-rounds×1") {
			t.Errorf("private summary missing count line:\n%s", summary)
		}
		for _, leak := range []string{"other", "Private task", "proprietary", "token", "rules"} {
			if strings.Contains(summary, leak) {
				t.Errorf("summary leaks private word %q:\n%s", leak, summary)
			}
		}
		for _, it := range items {
			if it.ID == privID && len(it.Notes) != 0 {
				t.Errorf("private item has notes: %+v", it.Notes)
			}
		}
	})

	t.Run("older event with round only is counted without indented line", func(t *testing.T) {
		repos := []RetroRepo{
			{Name: "factory", Public: true, Events: []events.Event{
				retroEv(2, "f-old-fmt", "Old format", events.ReviewVerdict, "changes (round 1)"),
			}},
		}
		items := RetroItems(repos, since, last)
		if len(items) != 1 || items[0].Rounds != 1 || len(items[0].Notes) != 0 {
			t.Fatalf("items = %+v, want 1 round and no notes", items)
		}
		summary := RetroSummary(items)
		if !strings.Contains(summary, "changes-rounds×1") || strings.Contains(summary, "\n    ") {
			t.Errorf("summary = %q, want changes-rounds×1 with no indented line", summary)
		}
	})

	t.Run("long problems cut in both event and retro keep all kinds", func(t *testing.T) {
		allKinds := []string{"criterion", "scope", "structure", "bug", "tests", "rules"}
		var revItems []contract.Item
		for i, k := range allKinds {
			revItems = append(revItems, contract.Item{
				N: i + 1,
				Change: contract.Change{
					Kind:    k,
					Problem: k + " problem detail\n" + strings.Repeat("explanation ", 8),
				},
			})
		}
		detail := ReviewVerdictDetail(contract.ReviewRecord{
			Verdict: contract.VerdictChanges, Round: 1, Items: revItems,
		})
		if !strings.HasSuffix(detail, "…") || utf8.RuneCountInString(detail) != reviewDetailLimit+1 {
			t.Fatalf("event detail was not cut to %d runes: len=%d detail=%q", reviewDetailLimit, utf8.RuneCountInString(detail), detail)
		}
		for _, k := range allKinds {
			if !strings.Contains(detail, k) {
				t.Errorf("event detail lost kind %q: %q", k, detail)
			}
		}

		items := RetroItems([]RetroRepo{{Name: "factory", Public: true, Events: []events.Event{
			retroEv(2, "f-long", "Long review", events.ReviewVerdict, detail),
		}}}, since, last)
		if len(items) != 1 || len(items[0].Notes) != 1 {
			t.Fatalf("items = %+v, want 1 item with 1 note", items)
		}
		note := items[0].Notes[0].String()
		wantNoteRunes := utf8.RuneCountInString(events.ReviewVerdict+": ") + retroNoteLimit + 1
		if !strings.HasSuffix(note, "…") || utf8.RuneCountInString(note) != wantNoteRunes {
			t.Fatalf("retro note was not cut to %d runes: len=%d note=%q", wantNoteRunes, utf8.RuneCountInString(note), note)
		}
		summary := RetroSummary(items)
		if !strings.Contains(summary, "\n    "+note+"\n") {
			t.Fatalf("summary missing indented cut note:\n%s", summary)
		}
		for _, k := range allKinds {
			if !strings.Contains(note, k) {
				t.Errorf("retro note lost kind %q: %q", k, note)
			}
		}
	})
}

func TestRetroNotePriority(t *testing.T) {
	since, last := retroNow.Add(-RetroWindow), retroNow.Add(-24*time.Hour)
	review := func(hoursAgo, round int, kind, problem string) events.Event {
		return retroEv(hoursAgo, "f-1", "Busy bead", events.ReviewVerdict, ReviewVerdictDetail(contract.ReviewRecord{
			Verdict: contract.VerdictChanges, Round: round,
			Items: []contract.Item{{N: round, Change: contract.Change{Kind: kind, Problem: problem}}},
		}))
	}

	cases := []struct {
		name      string
		evs       []events.Event
		wantNotes []string
	}{
		{
			name: "six changes verdicts followed by escalated keeps escalation",
			evs: []events.Event{
				review(10, 1, "bug", "one"),
				review(9, 2, "tests", "two"),
				review(8, 3, "rules", "three"),
				review(7, 4, "scope", "four"),
				review(6, 5, "structure", "five"),
				review(5, 6, "criterion", "six"),
				retroEv(4, "f-1", "Busy bead", events.Escalated, "Review round 6 of 6 still has open items."),
			},
			wantNotes: []string{
				events.ReviewVerdict + ": changes (round 1): bug — one",
				events.ReviewVerdict + ": changes (round 2): tests — two",
				events.Escalated + ": Review round 6 of 6 still has open items.",
			},
		},
		{
			name: "three changes verdicts followed by three noted events",
			evs: []events.Event{
				review(10, 1, "bug", "one"),
				review(9, 2, "tests", "two"),
				review(8, 3, "rules", "three"),
				retroEv(7, "f-1", "Busy bead", events.Escalated, "asked lead"),
				retroEv(6, "f-1", "Busy bead", events.RunCrashed, "exit 1"),
				retroEv(5, "f-1", "Busy bead", events.MergeRefused, "dirty tree"),
			},
			wantNotes: []string{
				events.Escalated + ": asked lead",
				events.RunCrashed + ": exit 1",
				events.MergeRefused + ": dirty tree",
			},
		},
		{
			name: "three noted events are not displaced by later events",
			evs: []events.Event{
				retroEv(10, "f-1", "Busy bead", events.Escalated, "first"),
				retroEv(9, "f-1", "Busy bead", events.RunRetried, "second"),
				retroEv(8, "f-1", "Busy bead", events.RunCrashed, "third"),
				review(7, 1, "bug", "ignored review"),
				retroEv(6, "f-1", "Busy bead", events.MergeRefused, "fourth"),
			},
			wantNotes: []string{
				events.Escalated + ": first",
				events.RunRetried + ": second",
				events.RunCrashed + ": third",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			items := RetroItems([]RetroRepo{{Name: "factory", Public: true, Events: tc.evs}}, since, last)
			if len(items) != 1 {
				t.Fatalf("items = %+v, want 1 item", items)
			}
			if len(items[0].Notes) > retroNotes {
				t.Errorf("got %d notes, want at most %d: %v", len(items[0].Notes), retroNotes, items[0].Notes)
			}
			if got := noteLines(items[0].Notes); !slices.Equal(got, tc.wantNotes) {
				t.Errorf("Notes = %q, want %q", got, tc.wantNotes)
			}
			summary := RetroSummary(items)
			for _, want := range tc.wantNotes {
				if !strings.Contains(summary, "\n    "+want+"\n") {
					t.Errorf("summary missing indented note %q:\n%s", want, summary)
				}
			}
		})
	}
}

func TestRetroNotesAroundLastRetro(t *testing.T) {
	since, last := retroNow.Add(-RetroWindow), retroNow.Add(-24*time.Hour)
	const older = " (before the last retro): "
	ev := func(hoursAgo int, name, detail string) events.Event {
		return retroEv(hoursAgo, "f-1", "Busy bead", name, detail)
	}

	for _, tc := range []struct {
		name string
		evs  []events.Event
		want []string
	}{
		{
			name: "newer review reason displaces an older one",
			evs: []events.Event{
				ev(60, events.ReviewVerdict, "changes (round 1): bug — one"),
				ev(50, events.ReviewVerdict, "changes (round 2): tests — two"),
				ev(40, events.ReviewVerdict, "changes (round 3): rules — three"),
				ev(2, events.ReviewVerdict, "changes (round 4): scope — four"),
			},
			want: []string{
				events.ReviewVerdict + older + "changes (round 1): bug — one",
				events.ReviewVerdict + older + "changes (round 2): tests — two",
				events.ReviewVerdict + ": changes (round 4): scope — four",
			},
		},
		{
			name: "older operational failure outranks newer review reasons and keeps its place",
			evs: []events.Event{
				ev(60, events.ReviewVerdict, "changes (round 1): bug — one"),
				ev(50, events.Escalated, "asked lead"),
				ev(5, events.ReviewVerdict, "changes (round 2): tests — two"),
				ev(4, events.ReviewVerdict, "changes (round 3): rules — three"),
				ev(3, events.ReviewVerdict, "changes (round 4): scope — four"),
			},
			want: []string{
				events.Escalated + older + "asked lead",
				events.ReviewVerdict + ": changes (round 2): tests — two",
				events.ReviewVerdict + ": changes (round 3): rules — three",
			},
		},
		{
			name: "newer operational failures displace older ones",
			evs: []events.Event{
				ev(60, events.Escalated, "first"),
				ev(50, events.RunRetried, "second"),
				ev(40, events.RunCrashed, "third"),
				ev(3, events.MergeRefused, "fourth"),
				ev(2, events.DropFailed, "fifth"),
			},
			want: []string{
				events.Escalated + older + "first",
				events.MergeRefused + ": fourth",
				events.DropFailed + ": fifth",
			},
		},
		{
			name: "three older operational failures hide a newer review reason",
			evs: []events.Event{
				ev(60, events.Escalated, "first"),
				ev(50, events.RunRetried, "second"),
				ev(40, events.RunCrashed, "third"),
				ev(2, events.ReviewVerdict, "changes (round 1): bug — one"),
			},
			want: []string{
				events.Escalated + older + "first",
				events.RunRetried + older + "second",
				events.RunCrashed + older + "third",
			},
		},
		{
			name: "an event exactly at the last retro is older",
			evs: []events.Event{
				ev(24, events.Escalated, "at the retro"),
				ev(23, events.RunCrashed, "after it"),
			},
			want: []string{
				events.Escalated + older + "at the retro",
				events.RunCrashed + ": after it",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			summary := func(public bool) string {
				return RetroSummary(RetroItems([]RetroRepo{{Name: "factory", Public: public, Events: tc.evs}}, since, last))
			}
			public := summary(true)
			for _, re := range []*regexp.Regexp{retroCited, retroMarker, measureMarker} {
				if m := re.FindString(public); m != "" {
					t.Errorf("the summary reads as the retro's own trail: %q", m)
				}
			}
			lines := strings.Split(strings.TrimSpace(public), "\n")
			if !strings.HasSuffix(lines[0], " NEW") {
				t.Errorf("the bead is not marked NEW: %q", lines[0])
			}
			var got []string
			for _, l := range lines[1:] {
				got = append(got, strings.TrimPrefix(l, "    "))
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("notes shown =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
			if s := summary(false); strings.Count(s, "\n") != 1 || strings.Contains(s, "before the last retro") {
				t.Errorf("a private repo shows more than its counts:\n%s", s)
			}
		})
	}
}
