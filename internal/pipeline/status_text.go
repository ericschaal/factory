package pipeline

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/config"
)

// StatusHeader formats the factory status line from the observed running
// state, loaded control state (or its load error), run cap, auto-merge
// setting, and clock.
func StatusHeader(running bool, ctrl *config.Control, ctrlErr error, runCap int, autoMerge bool, now time.Time) string {
	if ctrlErr != nil {
		return fmt.Sprintf("factory: control state unreadable, new runs held (%v)\n", ctrlErr)
	}
	var c config.Control
	if ctrl != nil {
		c = *ctrl
	}
	state := "running"
	switch {
	case !running:
		state = "stopped (no factory run)"
	case c.Paused:
		state = "paused"
	}
	var limits []string
	for s, l := range InForce(c.Limits, now) {
		limits = append(limits, s+" usage limit until "+l.Until.Local().Format("Mon 15:04"))
	}
	slices.Sort(limits)
	if len(limits) > 0 {
		state += "; " + strings.Join(limits, ", ")
	}
	return fmt.Sprintf("factory: %s, cap %d, auto-merge %v\n", state, runCap, autoMerge)
}

// RenderNeedsYou formats the section that opens status output.
func RenderNeedsYou(items []LeadItem) string {
	if len(items) == 0 {
		return "Nothing needs you\n"
	}
	actionW, beadW := 0, 0
	for _, it := range items {
		actionW = max(actionW, len(it.Action))
		beadW = max(beadW, len(it.Bead))
	}
	var b strings.Builder
	b.WriteString("Needs you\n")
	for _, it := range items {
		fmt.Fprintf(&b, "  %-*s %-*s %q", actionW, it.Action, beadW, it.Bead, it.Title)
		if it.Detail != "" {
			fmt.Fprintf(&b, ": %s", it.Detail)
		}
		if it.Link != "" {
			fmt.Fprintf(&b, "  %s", it.Link)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// RenderStatus formats one repo's listed beads, then the counts of the rest.
func RenderStatus(st RepoStatus, holders map[string]string) string {
	var b strings.Builder
	for _, row := range st.Listed {
		fmt.Fprintf(&b, "  %-8s %-9s %-14s %q", strings.TrimPrefix(row.Stage, "stage:"), row.Word, row.ID, row.Title)
		if row.PR != "" {
			fmt.Fprintf(&b, "  %s", row.PR)
		}
		b.WriteString("\n")
	}
	if st.Slot > 0 {
		fmt.Fprintf(&b, "  %d more bead(s) waiting for an agent slot\n", st.Slot)
	}
	if st.Dep > 0 {
		fmt.Fprintf(&b, "  %d bead(s) waiting on a dependency\n", st.Dep)
	}
	for _, a := range slices.Sorted(maps.Keys(st.Work)) {
		fmt.Fprintf(&b, "  %d bead(s) waiting on %s, held by %s\n", st.Work[a], a, holders[a])
	}
	if st.ToApprove > 0 {
		fmt.Fprintf(&b, "  %d bead(s) ready in the Backlog name a risk and wait for you to approve them (factory approve <id>)\n", st.ToApprove)
	}
	if st.Unplanned > 0 {
		fmt.Fprintf(&b, "  %d bead(s) with no stage, waiting for planning\n", st.Unplanned)
	}
	return b.String()
}
