package notify

import (
	"reflect"
	"testing"
)

func TestNoticeMessage(t *testing.T) {
	drop := Option{Label: "Drop", Data: "d"}
	pr := Option{Label: "Open PR", URL: "https://github.com/o/r/pull/7"}
	for _, c := range []struct {
		name string
		n    Notice
		want Message
	}{
		{"merged is two lines and a link",
			Notice{Kind: Merged, Repo: "prysm", Bead: "prysm-a1b", Title: "Add CSV export", Link: pr.URL},
			Message{Text: "✅ Merged: Add CSV export\n[prysm] prysm-a1b", Options: []Option{pr}}},
		{"a decision keeps its options and buttons, link last",
			Notice{Kind: Decision, Repo: "prysm", Bead: "prysm-a1b", Title: "Add CSV export", Link: pr.URL,
				Line: "Keep the v1 endpoint?", Body: []string{"A) Keep it: old clients work", "B) Remove it"},
				Options: []Option{{Label: "A", Data: "a"}, {Label: "B", Data: "b"}, drop}},
			Message{Text: "❓ Your call: Add CSV export\nKeep the v1 endpoint?\nA) Keep it: old clients work\nB) Remove it\n[prysm] prysm-a1b",
				Options: []Option{{Label: "A", Data: "a"}, {Label: "B", Data: "b"}, drop, pr}}},
		{"line breaks inside a field do not break the layout",
			Notice{Kind: Failed, Repo: "prysm", Bead: "prysm-a1b", Title: "Add\nCSV export", Line: "It failed\n\ntwice."},
			Message{Text: "🛑 Stuck: Add CSV export\nIt failed twice.\n[prysm] prysm-a1b"}},
		{"a notice about no bead has no tag",
			Notice{Kind: Digest, Title: "prysm", Line: "2 closed today, 0 waiting on you, 0 stuck."},
			Message{Text: "📋 Digest: prysm\n2 closed today, 0 waiting on you, 0 stuck."}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := c.n.Message(); !reflect.DeepEqual(got, c.want) {
				t.Errorf("got  %q %+v\nwant %q %+v", got.Text, got.Options, c.want.Text, c.want.Options)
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
		repo, bead, ok := ParseTag(c.in)
		if repo != c.repo || bead != c.bead || ok != c.ok {
			t.Errorf("ParseTag(%q) = %q %q %v", c.in, repo, bead, ok)
		}
	}
}
