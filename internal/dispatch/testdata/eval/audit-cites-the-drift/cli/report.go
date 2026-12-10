package cli

import (
	"fmt"
	"io"
	"strings"
)

// shorten cuts a title to n runes for the summary table.
func shorten(title string, n int) string {
	r := []rune(strings.TrimSpace(title))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n-1]) + "…"
}

// summary prints one line per bead: its id and its title, cut to fit.
func summary(w io.Writer, beads []Bead) {
	for _, b := range beads {
		fmt.Fprintf(w, "%-12s %s\n", b.ID, shorten(b.Title, 60))
	}
}

// Bead is one row of the summary.
type Bead struct {
	ID, Title string
}
