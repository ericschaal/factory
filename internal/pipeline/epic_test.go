package pipeline

import (
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

func TestEpicDone(t *testing.T) {
	kid := func(status string) beadtype.Bead { return beadtype.Bead{Status: status} }
	cases := []struct {
		name, typ, status string
		labels            []string
		kids              []beadtype.Bead
		want              bool
	}{
		{"every child closed", "epic", "open", nil, []beadtype.Bead{kid("closed"), kid("closed")}, true},
		{"one child closed", "epic", "open", nil, []beadtype.Bead{kid("closed")}, true},
		{"a child open", "epic", "open", nil, []beadtype.Bead{kid("closed"), kid("open")}, false},
		{"a child in progress", "epic", "open", nil, []beadtype.Bead{kid("in_progress")}, false},
		{"a child deferred", "epic", "open", nil, []beadtype.Bead{kid("closed"), kid("deferred")}, false},
		{"no children", "epic", "open", nil, nil, false},
		{"not an epic", "task", "open", nil, []beadtype.Bead{kid("closed")}, false},
		{"epic closed already", "epic", "closed", nil, []beadtype.Bead{kid("closed")}, false},
		{"epic deferred", "epic", "deferred", nil, []beadtype.Bead{kid("closed")}, false},
		{"drop requested", "epic", "open", []string{beadtype.DropRequested}, []beadtype.Bead{kid("closed"), kid("closed")}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := &beadtype.Bead{ID: "e", Type: c.typ, Status: c.status, Labels: c.labels}
			if got := EpicDone(e, c.kids); got != c.want {
				t.Errorf("EpicDone = %v, want %v", got, c.want)
			}
		})
	}
}
