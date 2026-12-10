package pipeline

import (
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/events"
)

func TestTrace(t *testing.T) {
	const (
		merged = "0123456789abcdef0123456789abcdef01234567"
		other  = "0123456fffffffffffffffffffffffffffffffff"
		pr     = "https://github.com/o/r/pull/7"
	)
	ms := MergedPRs([]events.Event{
		{Event: events.PRMerged, Bead: "f-1", Detail: merged, Link: pr},
		{Event: events.PRMerged, Bead: "f-1", Detail: merged, Link: pr},
		{Event: events.PRMerged, Bead: "f-2", Detail: other, Link: "https://github.com/o/r/pull/8"},
		{Event: events.PRMerged, Bead: "f-3", Link: "https://github.com/o/r/pull/9"}, // no merge commit seen
		{Event: events.BeadClosed, Bead: "f-4", Detail: "deadbeefdeadbeef", Link: "https://github.com/o/r/pull/10"},
	})
	if len(ms) != 2 {
		t.Fatalf("merges %+v", ms)
	}
	cases := []struct {
		name, typ, commit string
		want              string // the PR, or "" for no escape
	}{
		{"factory-merged commit", "bug", merged, pr},
		{"factory-merged commit, short and upper case", "bug", "0123456789AB", pr},
		{"hand-made commit", "bug", "fedcba9876543210fedcba9876543210fedcba98", ""},
		{"unknown sha", "bug", "not-a-sha", ""},
		{"none", "bug", "", ""},
		{"prefix shorter than git abbreviates", "bug", "012345", ""},
		{"prefix of two merges", "bug", "0123456", ""},
		{"not a bug", "task", merged, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sp := beadtype.Spec{Title: "T", Type: c.typ, Description: "why"}
			m := Trace(&sp, c.commit, ms)
			got := ""
			if m != nil {
				got = m.PR
			}
			if got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
			wantDesc := "why"
			if c.want != "" {
				wantDesc = "why\n\nEscaped from " + pr + ", merged as " + merged + "."
			}
			if sp.Description != wantDesc {
				t.Errorf("description %q, want %q", sp.Description, wantDesc)
			}
		})
	}
}
