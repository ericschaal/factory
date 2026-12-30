package pipeline

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Age renders a duration as days and hours, or hours.
func Age(d time.Duration) string {
	h := int(d.Hours())
	if h >= 48 {
		return fmt.Sprintf("%dd %dh", h/24, h%24)
	}
	return fmt.Sprintf("%dh", h)
}

func (d Digest) beadsErrLine() string {
	if msg := strings.Join(strings.Fields(d.BeadsErr), " "); msg != "" {
		return "Could not read the beads: " + msg
	}
	return "Could not read the beads."
}

// WaitingMarkdown is the body of "Waiting on you".
func (d Digest) WaitingMarkdown(now time.Time) string {
	if d.BeadsErr != "" {
		return d.beadsErrLine()
	}
	if len(d.Waiting) == 0 {
		return "None."
	}
	var b strings.Builder
	for _, w := range d.Waiting {
		fmt.Fprintf(&b, "- %s %q (%s), waiting %s", w.ID, w.Title, w.Stage, Age(now.Sub(w.Since)))
		if w.Question != "" {
			fmt.Fprintf(&b, ": %s", w.Question)
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// StuckMarkdown is the body of "Stuck".
func (d Digest) StuckMarkdown(now time.Time) string {
	if d.BeadsErr != "" {
		return d.beadsErrLine()
	}
	if len(d.Stuck) == 0 {
		return "None."
	}
	var b strings.Builder
	for _, s := range d.Stuck {
		fmt.Fprintf(&b, "- %s %q (%s), no record for %s: %s\n", s.ID, s.Title, s.Stage, Age(now.Sub(s.Since)), s.Reason)
	}
	return strings.TrimRight(b.String(), "\n")
}

// NumbersMarkdown is the body of "Numbers".
func (d Digest) NumbersMarkdown() string {
	advanced := fmt.Sprintf("%d", d.Advanced)
	if d.BeadsErr != "" {
		advanced = "unknown"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "- Beads closed: %d\n", d.Closed)
	if len(d.CannotReproduce) > 0 {
		names := make([]string, len(d.CannotReproduce))
		for i, c := range d.CannotReproduce {
			names[i] = fmt.Sprintf("%s %q", c.ID, c.Title)
		}
		fmt.Fprintf(&b, "- Closed as cannot reproduce: %d (%s)\n", len(names), strings.Join(names, ", "))
	}
	fmt.Fprintf(&b, "- Bugs traced to merged PRs: %d\n", len(d.Escapes))
	for _, e := range d.Escapes {
		fmt.Fprintf(&b, "  - %s %q, from %s\n", e.ID, e.Title, e.PR)
	}
	fmt.Fprintf(&b, "- Runs: %d\n- Escalations: %d\n- Hand-ups to the advanced models: %d (open beads on them: %s)\n- Token cost: %s",
		d.Runs, d.Escalations, d.HandUps, advanced, d.Spend.Line())
	if u := d.Usage; u.Runs > 0 {
		fmt.Fprintf(&b, "\n- Recorded tokens: %d input, %d output, %d cache reads, %d cache writes", u.Input, u.Output, u.CacheRead, u.CacheWrite)
		fmt.Fprintf(&b, "\n- API equivalent: %d/%d runs fully priced, %d merges", u.Runs-u.Unknown, u.Runs, d.Outcomes.Merged)
		if u.Estimated > 0 {
			fmt.Fprintf(&b, ", $%.2f estimated within the total", u.Estimated)
		}
		if u.USD > 0 {
			fmt.Fprintf(&b, ", %.1f%% of known cost on changes", 100*u.ReworkUSD/u.USD)
			if d.Outcomes.Merged > 0 {
				fmt.Fprintf(&b, ", $%.2f per merge in this window", u.USD/float64(d.Outcomes.Merged))
			}
		}
		for _, m := range d.Models {
			fmt.Fprintf(&b, "\n  - %s: %d runs, %d tokens", m.Label, m.Runs, m.Tokens())
			if m.USD > 0 {
				fmt.Fprintf(&b, ", $%.2f", m.USD)
			}
			if m.Unknown > 0 {
				fmt.Fprintf(&b, ", %d incomplete", m.Unknown)
			}
		}
	}
	for _, check := range d.Checks {
		fmt.Fprintf(&b, "\n- Improvement check: %s", check)
	}
	if o := d.Outcomes; o.Reviewed > 0 {
		fmt.Fprintf(&b, "\n- Accepted on first review: %d/%d", o.Accepted, o.Reviewed)
	}
	return b.String()
}

// Line is the spend in one line: the total at API prices, by kind of run,
// the bead that cost the most, what stopped runs cost, and the runs with no
// cost to show.
func (sp Spend) Line() string {
	if sp.USD == 0 && sp.Unpriced == 0 && sp.NoPrice == 0 && sp.Missing == 0 {
		return "none reported"
	}
	var parts []string
	if len(sp.ByKind) > 0 {
		var kinds []string
		for _, k := range sp.ByKind {
			kinds = append(kinds, fmt.Sprintf("%s $%.2f", k.Label, k.USD))
		}
		parts = append(parts, fmt.Sprintf("$%.2f at API prices (%s)", sp.USD, strings.Join(kinds, ", ")))
	}
	if sp.Top.Label != "" {
		parts = append(parts, fmt.Sprintf("Most on %s, $%.2f", sp.Top.Label, sp.Top.USD))
	}
	if sp.Stopped > 0 {
		parts = append(parts, fmt.Sprintf("$%.2f on runs that were stopped", sp.Stopped))
	}
	switch {
	case sp.Unpriced == 1:
		parts = append(parts, "1 stopped run reported no cost")
	case sp.Unpriced > 1:
		parts = append(parts, fmt.Sprintf("%d stopped runs reported no cost", sp.Unpriced))
	}
	switch {
	case sp.NoPrice == 1:
		parts = append(parts, "1 run without a known price")
	case sp.NoPrice > 1:
		parts = append(parts, fmt.Sprintf("%d runs without a known price", sp.NoPrice))
	}
	switch {
	case sp.Missing == 1:
		parts = append(parts, "1 run missing usage")
	case sp.Missing > 1:
		parts = append(parts, fmt.Sprintf("%d runs missing usage", sp.Missing))
	}
	return strings.Join(parts, ". ")
}

var atxHeading = regexp.MustCompile(`^(#{1,6})\s+(.*)$`)

// Section returns the body of the section whose ATX heading ("#" to "######"
// and a space) starts with name, ignoring case and trailing text, or "" if
// there is none. The section ends at the next heading of the same or a higher
// level; deeper headings stay inside it. A line like "#17 merged" is text.
func Section(text, name string) string {
	var out []string
	in, level := false, 0
	for _, ln := range strings.Split(text, "\n") {
		if m := atxHeading.FindStringSubmatch(strings.TrimSpace(ln)); m != nil {
			if in && len(m[1]) <= level {
				in = false
			}
			if !in && len(m[2]) >= len(name) && strings.EqualFold(m[2][:len(name)], name) {
				in, level = true, len(m[1])
				continue
			}
			if !in {
				continue
			}
		}
		if in {
			out = append(out, ln)
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// Markdown assembles the digest: the model's prose for Shipped and In flight
// (from prose, which holds those two sections), and the computed sections.
func (d Digest) Markdown(prose string, now time.Time) string {
	or := func(s string) string {
		if s == "" {
			return "None."
		}
		return s
	}
	shipped, flight := Section(prose, "Shipped"), Section(prose, "In flight")
	if shipped == "" && flight == "" {
		shipped = strings.TrimSpace(prose) // keep what the model wrote rather than lose it
	}
	return fmt.Sprintf("## Shipped\n%s\n\n## Waiting on you\n%s\n\n## Stuck\n%s\n\n## In flight\n%s\n\n## Numbers\n%s",
		or(shipped), d.WaitingMarkdown(now), d.StuckMarkdown(now),
		or(flight), d.NumbersMarkdown())
}
