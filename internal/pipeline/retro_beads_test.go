package pipeline

import (
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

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
