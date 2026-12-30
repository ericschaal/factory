package pipeline

import (
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/events"
)

func TestDeliveryOutcomes(t *testing.T) {
	t.Parallel()
	now := time.Now()
	eventsToday := []events.Event{
		{Bead: "1", Event: events.ReviewVerdict, Time: now.Add(-time.Hour), Detail: "changes"},
		{Bead: "1", Event: events.ReviewVerdict, Time: now, Detail: "merge"},
		{Bead: "2", Event: events.ReviewVerdict, Time: now, Detail: "merge"},
		{Bead: "1", Event: events.PRMerged, Time: now},
		{Bead: "1", Event: events.PRMerged, Time: now},
		{Bead: "3", Event: events.Escalated, Time: now},
		{Bead: "4", Event: events.BugEscaped, Time: now},
	}
	want := Outcomes{Merged: 1, Escapes: 1, Escalated: 1, Reviewed: 1, Accepted: 1}
	if got := DeliveryOutcomes(eventsToday, now, now.Add(time.Hour)); got != want {
		t.Errorf("%+v", got)
	}
}
