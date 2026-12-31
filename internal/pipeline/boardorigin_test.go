package pipeline

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

func TestBoardSources(t *testing.T) {
	now := time.Now()
	const originPR = "https://github.com/acme/project/pull/349"
	origin := beadtype.Bead{
		ID: "b-origin", Title: "Original work", Status: beadtype.StatusClosed,
		Metadata: map[string]json.RawMessage{beadtype.MetaKey: json.RawMessage(`{"v":1,"pr":"` + originPR + `"}`)},
	}
	all := []beadtype.Bead{origin}
	var cards []BoardBead
	for _, entry := range beadtype.Sources {
		b := beadtype.Bead{ID: entry.Name, Labels: []string{beadtype.SourcePrefix + entry.Name}}
		if entry.Name == beadtype.FollowUp {
			b.Description = "Follow-up from the review of PR #349: address the finding."
			b.Dependencies = []beadtype.Dep{{Type: "discovered-from", DependsOn: origin.ID}}
		}
		all = append(all, b)
		cards = append(cards, Board(&b, ColShaping, false, now))
	}
	cards = append(cards, Board(&beadtype.Bead{ID: "unknown"}, ColShaping, false, now))
	got := BoardDeps(cards, all, nil)
	for i, entry := range beadtype.Sources {
		t.Run(entry.Name, func(t *testing.T) {
			card := got[i]
			if card.Source != entry.Tag || card.SourceMeans != entry.Means {
				t.Errorf("source = (%q, %q), want (%q, %q)", card.Source, card.SourceMeans, entry.Tag, entry.Means)
			}
			if entry.Name == beadtype.FollowUp {
				if want := (Ref{ID: origin.ID, Title: origin.Title}); card.From == nil || *card.From != want || card.FromPR != originPR || card.FromPRSource != prFromOrigin || card.FromPRNumber != "#349" {
					t.Errorf("origin = (%+v, %q), want (%+v, %q)", card.From, card.FromPR, want, originPR)
				}
			} else if card.From != nil || card.FromPR != "" {
				t.Errorf("unexpected origin = (%+v, %q)", card.From, card.FromPR)
			}
		})
	}
	if card := got[len(got)-1]; card.Source != "" || card.SourceMeans != "" || card.From != nil || card.FromPR != "" {
		t.Errorf("unknown source = (%q, %q, %+v, %q)", card.Source, card.SourceMeans, card.From, card.FromPR)
	}
}

func TestFlakyFollowUpOriginPR(t *testing.T) {
	const recorded = "https://github.com/acme/project/pull/17"
	for _, tc := range []struct{ name, current string }{
		{"no current PR", ""},
		{"replacement PR", "https://github.com/acme/project/pull/19"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			origin := beadtype.Bead{
				ID: "b-origin", Title: "Original work",
				Metadata: map[string]json.RawMessage{beadtype.MetaKey: json.RawMessage(fmt.Sprintf(`{"v":1,"pr":%q}`, tc.current))},
			}
			b := beadtype.Bead{
				ID:           "b-found",
				Description:  fmt.Sprintf("CI check %q failed on %s at abcdef0, and the author judged it flaky and unrelated to the change:", `test "macOS"`, recorded),
				Dependencies: []beadtype.Dep{{Type: "discovered-from", DependsOn: origin.ID}},
			}
			card := BoardDeps([]BoardBead{Board(&b, ColShaping, false, now)}, []beadtype.Bead{b, origin}, nil)[0]
			detail := Detail(&b, ColShaping, State{}, false, now, func(string) string { return "" })
			detail.SetOrigin(&origin)
			if card.FromPR != recorded || detail.FromPR != recorded ||
				card.FromPRSource != prFromDescription || detail.FromPRSource != prFromDescription {
				t.Errorf("origin PR: board = %q, detail = %q, want %q", card.FromPR, detail.FromPR, recorded)
			}
		})
	}
}

func TestBoardOriginPRNumberSurvivesURLRemoval(t *testing.T) {
	b := &beadtype.Bead{
		ID: "follow-up", Description: "Follow-up from the review of PR #349.",
		Dependencies: []beadtype.Dep{{Type: "discovered-from", DependsOn: "origin"}},
	}
	card := Board(b, ColDone, false, time.Time{})
	const url = "https://github.com/acme/project/pull/349"
	card.SetOrigin(&beadtype.Bead{
		ID:       "origin",
		Metadata: map[string]json.RawMessage{beadtype.MetaKey: json.RawMessage(`{"v":1,"pr":"` + url + `"}`)},
	})
	if card.FromPRNumber != "#349" || card.FromPR != url {
		t.Fatalf("linked provenance = (%q, %q), want #349 and %s", card.FromPRNumber, card.FromPR, url)
	}
	card.SetOrigin(&beadtype.Bead{ID: "origin"})
	if card.FromPR != "#349" || card.FromPRSource != prFromDescription {
		t.Errorf("provenance after removal = (%q, %q), want #349 from description", card.FromPR, card.FromPRSource)
	}
}
