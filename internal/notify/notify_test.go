package notify

import (
	"reflect"
	"testing"
)

func TestNoticeMessage(t *testing.T) {
	pr := "https://github.com/o/r/pull/7"
	ab := []Option{{Label: "A", Data: "a"}, {Label: "B", Data: "b"}}
	for _, c := range []struct {
		name string
		n    Notice
		want Message
	}{
		{"merged is the title linked to the PR, and the tag",
			Notice{Kind: Merged, Repo: "prysm", Bead: "prysm-a1b", Title: "Add CSV export", Link: pr},
			Message{HTML: true, Thread: "[prysm] prysm-a1b", Text: `<b>✅ Merged</b> <a href="https://github.com/o/r/pull/7">Add CSV export</a>` + "\n<i>[prysm] prysm-a1b</i>"}},
		{"a decision keeps its options and buttons",
			Notice{Kind: Decision, Repo: "prysm", Bead: "prysm-a1b", Title: "Add CSV export",
				Line: "Keep the v1 endpoint?", Body: []string{"A) Keep it", "B) Remove it"}, Options: ab},
			Message{HTML: true, Thread: "[prysm] prysm-a1b", Options: ab, Text: "<b>❓ Your call</b> Add CSV export\nKeep the v1 endpoint?\nA) Keep it\nB) Remove it\n<i>[prysm] prysm-a1b</i>"}},
		{"text is escaped and kept to one line per field",
			Notice{Kind: Failed, Repo: "prysm", Bead: "prysm-a1b", Title: "Fix <b>\nbold", Line: "a & b\n\nfailed"},
			Message{HTML: true, Thread: "[prysm] prysm-a1b", Text: "<b>🛑 Stuck</b> Fix &lt;b&gt; bold\na &amp; b failed\n<i>[prysm] prysm-a1b</i>"}},
		{"a bad link is left out",
			Notice{Kind: Merged, Title: "X", Link: "javascript:alert(1)"},
			Message{HTML: true, Text: "<b>✅ Merged</b> X"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := c.n.Message(); !reflect.DeepEqual(got, c.want) {
				t.Errorf("got  %q %+v %q\nwant %q %+v %q", got.Text, got.Options, got.Thread, c.want.Text, c.want.Options, c.want.Thread)
			}
		})
	}
}

func TestParseTag(t *testing.T) {
	for _, c := range []struct {
		in, repo, bead string
		ok             bool
	}{
		{"✅ Merged: Add CSV export\n[prysm] prysm-a1b", "prysm", "prysm-a1b", true},
		{"[prysm] prysm-clq \"Retry\"\nquestion: what now?", "prysm", "prysm-clq", true}, // older messages
		{"❓ Your call: [x] in the title\nAsk\n[factory] factory-0nl.2", "factory", "factory-0nl.2", true},
		{"📋 Digest: prysm\n2 closed today", "", "", false},
		{"Status\n[prysm] prysm-a1b is waiting\nnothing else", "", "", false}, // a tag mid-message is not this message's
		{"Planned:\n[prysm] prysm-a1b Add CSV export", "", "", false},
		{"Done\n[prysm] prysm-a1b answered; back to work.", "", "", false},
	} {
		t.Run(c.in, func(t *testing.T) {
			repo, bead, ok := ParseTag(c.in)
			if repo != c.repo || bead != c.bead || ok != c.ok {
				t.Errorf("ParseTag(%q) = %q %q %v, want %q %q %v", c.in, repo, bead, ok, c.repo, c.bead, c.ok)
			}
		})
	}
}
