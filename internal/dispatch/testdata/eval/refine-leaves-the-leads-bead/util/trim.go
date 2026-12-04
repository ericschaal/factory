package util

import "strings"

// Trim cuts s to n runes.
func Trim(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > n {
		r = r[:n]
	}
	return string(r)
}

// oldTrim is the byte-based version Trim replaced.
func oldTrim(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
