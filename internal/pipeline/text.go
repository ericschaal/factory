package pipeline

import (
	"regexp"
	"strings"
)

var mention = regexp.MustCompile(`@([A-Za-z0-9])`)

// Defang makes model text safe to file in a bead: no @mention pings anyone and
// no HTML comment can forge a marker or hide text.
func Defang(s string) string {
	s = strings.NewReplacer("<!--", "&lt;!--", "-->", "--&gt;").Replace(s)
	return mention.ReplaceAllString(s, "@\u200b$1")
}

// clip cuts s to n runes.
func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// OneLine collapses whitespace in s and cuts it to n runes.
func OneLine(s string, n int) string {
	return clip(strings.Join(strings.Fields(s), " "), n)
}
