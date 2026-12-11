package pipeline

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
)

func TestAnswerHistory(t *testing.T) {
	at := func(m int) time.Time { return time.Date(2026, 12, 1, 12, m, 0, 0, time.UTC) }
	long := "Go with A: " + strings.Repeat("drop the lookup criteria ", 8) + "\nand keep the rest."
	cut := string([]rune(strings.Join(strings.Fields(long), " "))[:120]) + "…"
	cases := []struct {
		name  string
		evs   []events.Event
		notes []beadtype.Note
		want  []contract.LeadAnswer
	}{
		{name: "none", evs: []events.Event{{Event: events.BeadQueued, Time: at(0)}}},
		{
			name: "full text from the comment, with the question",
			evs: []events.Event{
				{Event: events.BeadQueued, Time: at(0)},
				{Event: events.Escalated, Time: at(10), Detail: "I'll drop the lookups. OK?"},
				{Event: events.Answered, Time: at(17), Detail: cut},
			},
			notes: []beadtype.Note{{Text: "a run record"}, {Text: long, CreatedAt: at(17)}},
			want:  []contract.LeadAnswer{{At: at(17), Text: strings.TrimSpace(long), Question: "I'll drop the lookups. OK?"}},
		},
		{
			name: "two answers oldest first; the second answered no new question",
			evs: []events.Event{
				{Event: events.Escalated, Time: at(10), Detail: "Drop it? OK?"},
				{Event: events.Answered, Time: at(17), Detail: "Go with A"},
				{Event: events.Answered, Time: at(49), Detail: "send it back"},
			},
			notes: []beadtype.Note{{Text: "Go with A"}, {Text: "send it back"}},
			want: []contract.LeadAnswer{
				{At: at(17), Text: "Go with A", Question: "Drop it? OK?"},
				{At: at(49), Text: "send it back"},
			},
		},
		{
			name: "only since the bead was last queued",
			evs: []events.Event{
				{Event: events.Answered, Time: at(1), Detail: "old"},
				{Event: events.BeadSelected, Time: at(2)},
				{Event: events.Answered, Time: at(3), Detail: "new"},
			},
			notes: []beadtype.Note{{Text: "old"}, {Text: "new"}},
			want:  []contract.LeadAnswer{{At: at(3), Text: "new"}},
		},
		{
			name: "the same answer twice takes a comment each",
			evs: []events.Event{
				{Event: events.Answered, Time: at(1), Detail: "OK"},
				{Event: events.Answered, Time: at(2), Detail: "OK"},
			},
			notes: []beadtype.Note{{Text: "OK"}},
			want:  []contract.LeadAnswer{{At: at(1), Text: "OK"}, {At: at(2), Text: "OK"}},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := AnswerHistory(c.evs, c.notes); !reflect.DeepEqual(got, c.want) {
				t.Errorf("AnswerHistory =\n%+v\nwant\n%+v", got, c.want)
			}
		})
	}
}
