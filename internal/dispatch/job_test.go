package dispatch

import (
	"reflect"
	"testing"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/pipeline"
)

func TestActionUpdate(t *testing.T) {
	cases := []struct {
		name string
		act  pipeline.Action
		want beads.Update
	}{
		{
			name: "move",
			act:  pipeline.Move{From: beads.StageImplement, To: beads.StageCI},
			want: beads.Update{Status: "open", Remove: []string{beads.StageImplement}, Add: []string{beads.StageCI}},
		},
		{
			name: "escalate",
			act:  pipeline.Escalate{},
			want: beads.Update{Status: "blocked", Add: []string{beads.NeedsHuman}},
		},
		{
			name: "hand up",
			act:  pipeline.HandUp{Stage: beads.StageImplement},
			want: beads.Update{Status: "open", Add: []string{beads.TierAdvanced}},
		},
		{
			name: "wait",
			act:  pipeline.Wait{},
			want: beads.Update{Status: "open"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := actionUpdate(c.act); !reflect.DeepEqual(got, c.want) {
				t.Errorf("actionUpdate(%T) = %+v, want %+v", c.act, got, c.want)
			}
		})
	}
}
