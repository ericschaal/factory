package pipeline

import (
	"encoding/json"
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
		name string
		evs  []events.Event
		want []contract.LeadAnswer
	}{
		{name: "none", evs: []events.Event{{Event: events.BeadQueued, Time: at(0)}}},
		{
			name: "the full text the event carries, with the question",
			evs: []events.Event{
				{Event: events.BeadQueued, Time: at(0)},
				{Event: events.Escalated, Time: at(10), Detail: "I'll drop the lookups. OK?"},
				{Event: events.Answered, Time: at(17), Detail: cut, Text: long},
			},
			want: []contract.LeadAnswer{{At: at(17), Text: long, Question: "I'll drop the lookups. OK?"}},
		},
		{
			name: "an event logged before the full text was kept gives its line",
			evs:  []events.Event{{Event: events.Answered, Time: at(30), Detail: cut}},
			want: []contract.LeadAnswer{{At: at(30), Text: cut}},
		},
		{
			name: "two answers oldest first; the second answered no new question",
			evs: []events.Event{
				{Event: events.Escalated, Time: at(10), Detail: "Drop it? OK?"},
				{Event: events.Answered, Time: at(17), Detail: "Go with A", Text: "Go with A"},
				{Event: events.Answered, Time: at(49), Detail: "send it back", Text: "send it back"},
			},
			want: []contract.LeadAnswer{
				{At: at(17), Text: "Go with A", Question: "Drop it? OK?"},
				{At: at(49), Text: "send it back"},
			},
		},
		{
			name: "withdrawal removes only the latest answer",
			evs: []events.Event{
				{Event: events.Answered, Time: at(1), Text: "first"},
				{Event: events.Answered, Time: at(2), Text: "withdrawn"},
				{Event: events.AnswerVoided, Time: at(3)},
			},
			want: []contract.LeadAnswer{{At: at(1), Text: "first"}},
		},
		{
			name: "a later answer survives a withdrawal",
			evs: []events.Event{
				{Event: events.Answered, Time: at(1), Text: "first"},
				{Event: events.Answered, Time: at(2), Text: "withdrawn"},
				{Event: events.AnswerVoided, Time: at(3)},
				{Event: events.Escalated, Time: at(4), Detail: "Which option?"},
				{Event: events.Answered, Time: at(5), Text: "last"},
			},
			want: []contract.LeadAnswer{
				{At: at(1), Text: "first"},
				{At: at(5), Text: "last", Question: "Which option?"},
			},
		},
		{
			name: "only since the bead was last queued",
			evs: []events.Event{
				{Event: events.Answered, Time: at(1), Detail: "old", Text: "old"},
				{Event: events.BeadSelected, Time: at(2)},
				{Event: events.Answered, Time: at(3), Detail: "new", Text: "new"},
			},
			want: []contract.LeadAnswer{{At: at(3), Text: "new"}},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := AnswerHistory(c.evs); !reflect.DeepEqual(got, c.want) {
				t.Errorf("AnswerHistory =\n%+v\nwant\n%+v", got, c.want)
			}
		})
	}
}

func TestQueueResetsLeadAnswerHistory(t *testing.T) {
	in := LifecycleInput{
		Bead:  lifecycleFixture(beadtype.StatusOpen, beadtype.Ready, Refined),
		State: State{V: StateVersion, LeadAnswers: []contract.LeadAnswer{{Text: "Previous answer"}}},
	}
	for _, kind := range []MoveKind{MoveQueue, MoveLeadQueue} {
		t.Run(string(kind), func(t *testing.T) {
			u, err := Apply(in, LifecycleAction{Kind: kind})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(u.State)
			if err != nil {
				t.Fatal(err)
			}
			b := &beadtype.Bead{Metadata: map[string]json.RawMessage{beadtype.MetaKey: raw}}
			s, ok, err := LoadState(b)
			if err != nil || !ok {
				t.Fatalf("load state: %v, %v", ok, err)
			}
			if s.LeadAnswers == nil || len(s.LeadAnswers) != 0 {
				t.Errorf("queue did not persist an empty history: %+v", s.LeadAnswers)
			}
		})
	}
}
