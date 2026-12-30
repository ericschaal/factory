package contract

import (
	"slices"
	"strings"
)

// ParseCriteria reads a checklist ("- [ ] item", "- [x] item", "- item" or
// "1. item") into numbered criteria. Text with no list items is one
// criterion.
func ParseCriteria(text string) []Criterion {
	var out []Criterion
	for _, ln := range strings.Split(text, "\n") {
		t := strings.TrimSpace(ln)
		item, ok := listItem(t)
		if !ok {
			if len(out) > 0 && t != "" && ln != t {
				out[len(out)-1].Text += " " + t // an indented continuation line
			}
			continue
		}
		if item != "" {
			out = append(out, Criterion{N: len(out) + 1, Text: item})
		}
	}
	if len(out) == 0 && strings.TrimSpace(text) != "" {
		out = []Criterion{{N: 1, Text: oneLine(text)}}
	}
	return out
}

func listItem(t string) (string, bool) {
	for _, p := range []string{"- [ ]", "- [x]", "- [X]", "* [ ]", "* [x]", "- ", "* "} {
		if s, ok := strings.CutPrefix(t, p); ok {
			return strings.TrimSpace(s), true
		}
	}
	if i := strings.Index(t, ". "); i > 0 && i <= 3 && strings.Trim(t[:i], "0123456789") == "" {
		return strings.TrimSpace(t[i+2:]), true
	}
	return "", false
}

// ReplaceSection returns md with the body of its "## title" section (as
// Section reads it) replaced by body, or the section added at the end when
// md has none.
func ReplaceSection(md, title, body string) string {
	lines := strings.Split(md, "\n")
	start, end := -1, len(lines)
	for i, ln := range lines {
		if h, ok := strings.CutPrefix(strings.TrimSpace(ln), "## "); ok {
			if start >= 0 {
				end = i
				break
			}
			if strings.EqualFold(strings.TrimSpace(h), title) {
				start = i
			}
		}
	}
	if start < 0 {
		return strings.TrimRight(md, "\n") + "\n\n## " + title + "\n" + body + "\n"
	}
	out := append(slices.Clone(lines[:start+1]), body)
	if end == len(lines) {
		return strings.Join(out, "\n") + "\n"
	}
	return strings.Join(append(append(out, ""), lines[end:]...), "\n")
}

// Section returns the body of a markdown "## title" section, "" if absent.
func Section(md, title string) string {
	var out []string
	in := false
	for _, ln := range strings.Split(md, "\n") {
		if h, ok := strings.CutPrefix(strings.TrimSpace(ln), "## "); ok {
			if in {
				break
			}
			in = strings.EqualFold(strings.TrimSpace(h), title)
			continue
		}
		if in {
			out = append(out, ln)
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}
