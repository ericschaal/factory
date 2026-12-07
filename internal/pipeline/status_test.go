package pipeline

import (
	"slices"
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

func TestWithStatus(t *testing.T) {
	bs := []beadtype.Bead{
		{ID: "a", Status: "open"},
		{ID: "b", Status: "in_progress"},
		{ID: "c", Status: "open"},
		{ID: "d", Status: "blocked"},
	}
	for _, c := range []struct {
		status string
		want   []string
	}{
		{"open", []string{"a", "c"}},
		{"in_progress", []string{"b"}},
		{"deferred", nil},
	} {
		t.Run(c.status, func(t *testing.T) {
			var got []string
			for _, b := range WithStatus(bs, c.status) {
				got = append(got, b.ID)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
			if len(bs) != 4 || bs[1].ID != "b" {
				t.Errorf("input changed to %v", bs)
			}
		})
	}
}
