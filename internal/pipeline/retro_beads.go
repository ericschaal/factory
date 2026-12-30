package pipeline

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

// RetroBead is one of the retro's own beads, read back from the factory
// repo's backlog.
type RetroBead struct {
	Metric      string
	ID          string
	Title       string
	Description string
	Open        bool
	ClosedAt    time.Time
	Key         string    // the pattern it tracks, from its marker
	Last        time.Time // its newest retro marker, in its description or a comment
	// Cited is every item the bead and its retro comments already name.
	Cited map[string]bool
}

// retroMarker ends every bead description and comment the retro writes. It
// is how the retro finds its own work again: the pattern's key and when it
// wrote.
var (
	measureMarker = regexp.MustCompile(`<!-- factory-measure ([a-z.-]+) -->`)
	retroMarker   = regexp.MustCompile(`<!-- factory-retro key=([a-z0-9-]+) at=(\S+) -->`)
	// retroCited is the line that lists the items a bead or comment cites.
	retroCited = regexp.MustCompile(`(?m)^Items: (.*)$`)
)

func marker(key string, at time.Time) string {
	return fmt.Sprintf("<!-- factory-retro key=%s at=%s -->", key, at.UTC().Format(time.RFC3339))
}

// RetroComments reports whether the retro needs a bead's comments: an open
// one takes more evidence, and a bead closed within the window may hold the
// newest marker. A comment on a bead closed before that is older than
// anything the window reads.
func RetroComments(b beadtype.Bead, now time.Time) bool {
	return b.Status != beadtype.StatusClosed || now.Sub(b.ClosedAt) < RetroWindow
}

// RetroBeads reads the markers in retro beads and their comments. It returns
// each bead's key and newest marker,
// and the newest marker of all, when the last retro ran. Only markers in the
// description or in comments by ActorRetro count; a bead with none was
// labelled by hand.
func RetroBeads(list []beadtype.Bead, comments map[string][]beadtype.Note) (out []RetroBead, last time.Time) {
	for _, b := range list {
		rb, ok := parseRetroBead(b, comments[b.ID])
		if !ok {
			continue
		}
		if rb.Last.After(last) {
			last = rb.Last
		}
		out = append(out, rb)
	}
	return out, last
}

func parseRetroBead(b beadtype.Bead, notes []beadtype.Note) (RetroBead, bool) {
	rb := RetroBead{
		ID:          b.ID,
		Title:       b.Title,
		Description: b.Description,
		Open:        b.Status != beadtype.StatusClosed,
		ClosedAt:    b.ClosedAt,
		Cited:       map[string]bool{},
	}
	rb.scanText(b.Description)
	if m := measureMarker.FindStringSubmatch(b.Description); m != nil {
		rb.Metric = m[1]
	}
	for _, n := range notes {
		if n.Author == ActorRetro {
			rb.scanText(n.Text)
		}
	}
	return rb, rb.Key != ""
}

func (rb *RetroBead) scanText(s string) {
	if rb.Cited == nil {
		rb.Cited = map[string]bool{}
	}
	for _, m := range retroCited.FindAllStringSubmatch(s, -1) {
		for _, id := range strings.Split(m[1], ", ") {
			rb.Cited[strings.TrimSpace(id)] = true
		}
	}
	for _, m := range retroMarker.FindAllStringSubmatch(s, -1) {
		at, err := time.Parse(time.RFC3339, m[2])
		if err != nil {
			continue
		}
		if rb.Key == "" {
			rb.Key = m[1]
		}
		if at.After(rb.Last) {
			rb.Last = at
		}
	}
}

// KeepRetroTrail is a retro bead's new description with the old one's
// Items lines and retro markers added at its end when the new text lacks
// them, so a bead refinement reshapes is still the retro's: the next run
// finds its key, its cited items and when it was written.
func KeepRetroTrail(old, shaped string) string {
	var trail []string
	for _, re := range []*regexp.Regexp{retroCited, retroMarker, measureMarker} {
		for _, m := range re.FindAllString(old, -1) {
			if !strings.Contains(shaped, m) && !slices.Contains(trail, m) {
				trail = append(trail, m)
			}
		}
	}
	if len(trail) == 0 {
		return shaped
	}
	return strings.TrimRight(shaped, "\n") + "\n\n" + strings.Join(trail, "\n")
}

// RetroBeadsSummary renders the retro's beads for the model: open ones it
// may add to, and ones closed within the window, which it files again only
// on friction newer than the close.
func RetroBeadsSummary(rbs []RetroBead, now time.Time) string {
	var b strings.Builder
	for _, rb := range rbs {
		switch {
		case rb.Open:
			fmt.Fprintf(&b, "- %s open key=%s %q\n    %s\n", rb.ID, rb.Key, rb.Title, clip(retroMarker.ReplaceAllString(rb.Description, ""), 500))
		case now.Sub(rb.ClosedAt) < RetroWindow:
			fmt.Fprintf(&b, "- %s closed %s key=%s %q\n", rb.ID, rb.ClosedAt.UTC().Format("2006-01-02"), rb.Key, rb.Title)
		}
	}
	if b.Len() == 0 {
		return "(none)\n"
	}
	return b.String()
}
