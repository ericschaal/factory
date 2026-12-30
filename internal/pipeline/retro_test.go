package pipeline

import (
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

var retroNow = time.Date(2026, 12, 4, 18, 0, 0, 0, time.UTC)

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

func TestOneLine(t *testing.T) {
	tests := []struct {
		name string
		in   string
		n    int
		want string
	}{
		{name: "empty", in: "", n: 5, want: ""},
		{name: "ascii under limit", in: "hello", n: 10, want: "hello"},
		{name: "ascii at limit", in: "hello", n: 5, want: "hello"},
		{name: "ascii over limit", in: "hello world", n: 5, want: "hello…"},
		{name: "multibyte straddling byte limit", in: strings.Repeat("a", 159) + "é", n: 160, want: strings.Repeat("a", 159) + "é"},
		{name: "multibyte over limit", in: strings.Repeat("a", 159) + "éx", n: 160, want: strings.Repeat("a", 159) + "é…"},
		{name: "emoji cut by runes", in: "🎉🚀✨", n: 2, want: "🎉🚀…"},
		{name: "cjk cut by runes", in: "日本語テスト", n: 3, want: "日本語…"},
		{name: "whitespace collapsed", in: "  hello\t\n  world \r\n ", n: 20, want: "hello world"},
		{name: "whitespace collapsed before cut", in: "  a   b   c  ", n: 4, want: "a b …"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := OneLine(tc.in, tc.n)
			if got != tc.want {
				t.Errorf("OneLine(%q, %d) = %q, want %q", tc.in, tc.n, got, tc.want)
			}
			if !utf8.ValidString(got) {
				t.Errorf("OneLine(%q, %d) = %q: invalid UTF-8", tc.in, tc.n, got)
			}
		})
	}
}
