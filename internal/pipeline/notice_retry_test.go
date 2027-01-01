package pipeline

import (
	"slices"
	"testing"
	"time"
)

func TestNoticeRetryAt(t *testing.T) {
	now := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		asked time.Duration
		want  time.Duration
	}{
		{"no delay asked", 0, NoticeRetrySpacing},
		{"shorter delay asked", time.Second, NoticeRetrySpacing},
		{"longer delay asked", 5 * time.Minute, 5 * time.Minute},
		{"negative delay asked", -time.Minute, NoticeRetrySpacing},
		{"delay asked at the age limit", NoticeRetryMaxAge, NoticeRetryMaxAge},
		{"delay asked past the age limit", NoticeRetryMaxAge + time.Second, NoticeRetryMaxAge},
		{"longest delay asked", time.Duration(1<<63 - 1), NoticeRetryMaxAge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NoticeRetryAt(now, tt.asked).Sub(now); got != tt.want {
				t.Errorf("NoticeRetryAt(now, %s) = now+%s, want now+%s", tt.asked, got, tt.want)
			}
		})
	}
}

func TestNoticeExpired(t *testing.T) {
	queued := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		age  time.Duration
		want bool
	}{
		{"just queued", 0, false},
		{"under the limit", NoticeRetryMaxAge - time.Second, false},
		{"at the limit", NoticeRetryMaxAge, true},
		{"past the limit", NoticeRetryMaxAge + time.Hour, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NoticeExpired(queued, queued.Add(tt.age)); got != tt.want {
				t.Errorf("NoticeExpired at age %s = %v, want %v", tt.age, got, tt.want)
			}
		})
	}
}

// The retry time carries no monotonic reading, so comparing against it
// goes by the wall clock like NoticeAge.
func TestNoticeRetryAtIsWallClock(t *testing.T) {
	got := NoticeRetryAt(time.Now(), 0)
	if got != got.Round(0) {
		t.Errorf("NoticeRetryAt(time.Now(), 0) = %v, want no monotonic reading", got)
	}
}

func TestNoticeAge(t *testing.T) {
	wall := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	mono := time.Now()
	tests := []struct {
		name        string
		queued, now time.Time
		want        time.Duration
	}{
		{"wall-clock times", wall, wall.Add(90 * time.Minute), 90 * time.Minute},
		{"times with monotonic readings", mono, mono.Add(90 * time.Minute), 90 * time.Minute},
		{"queued with a monotonic reading only", mono, mono.Round(0).Add(time.Minute), time.Minute},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NoticeAge(tt.queued, tt.now); got != tt.want {
				t.Errorf("NoticeAge = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestNoticeAdmission(t *testing.T) {
	now := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	fresh, old, ahead := now.Add(-time.Minute), now.Add(-NoticeRetryMaxAge), now.Add(time.Hour)
	queue := func(n int, at time.Time) []time.Time {
		q := make([]time.Time, n)
		for i := range q {
			q[i] = at
		}
		return q
	}
	indexes := func(from, to int) []int {
		var ix []int
		for i := from; i < to; i++ {
			ix = append(ix, i)
		}
		return ix
	}
	tests := []struct {
		name        string
		queued      []time.Time
		inFlight    bool
		retryAt     time.Time
		wantExpired []int
		want        NoticeAdmit
	}{
		{name: "nothing waits", want: NoticeSend},
		{name: "nothing waits and the retry time has come", retryAt: now, want: NoticeSend},
		{name: "nothing waits but sending is held off", retryAt: now.Add(time.Second), want: NoticeHold},
		{name: "nothing waits and sending is held off to the age limit", retryAt: now.Add(NoticeRetryMaxAge), want: NoticeHold},
		{name: "nothing waits and the retry time is from before the clock was set back", retryAt: now.Add(24 * time.Hour), want: NoticeSend},
		{name: "others wait", queued: queue(1, fresh), want: NoticeHold},
		{name: "one is being sent", inFlight: true, want: NoticeHold},
		{name: "one place left", queued: queue(NoticeRetryCapacity-1, fresh), want: NoticeHold},
		{name: "full", queued: queue(NoticeRetryCapacity, fresh), want: NoticeDrop},
		{name: "full with the one being sent", queued: queue(NoticeRetryCapacity-1, fresh), inFlight: true, want: NoticeDrop},
		{name: "full of expired ones", queued: queue(NoticeRetryCapacity, old),
			wantExpired: indexes(0, NoticeRetryCapacity), want: NoticeSend},
		{name: "full of expired ones while sending is held off", queued: queue(NoticeRetryCapacity, old), retryAt: now.Add(time.Minute),
			wantExpired: indexes(0, NoticeRetryCapacity), want: NoticeHold},
		{name: "full of expired ones while one is being sent", queued: queue(NoticeRetryCapacity-1, old), inFlight: true,
			wantExpired: indexes(0, NoticeRetryCapacity-1), want: NoticeHold},
		{name: "full, the oldest expired", queued: append(queue(1, old), queue(NoticeRetryCapacity-1, fresh)...),
			wantExpired: []int{0}, want: NoticeHold},
		{name: "full, expired ones behind one queued before the clock was set back",
			queued:      append(queue(1, ahead), queue(NoticeRetryCapacity-1, old)...),
			wantExpired: indexes(1, NoticeRetryCapacity), want: NoticeHold},
		{name: "full, expired ones between unexpired ones",
			queued:      append(append(queue(1, fresh), queue(NoticeRetryCapacity-2, old)...), fresh),
			wantExpired: indexes(1, NoticeRetryCapacity-1), want: NoticeHold},
		{name: "full, one expired in the middle",
			queued:      append(append(queue(10, fresh), old), queue(NoticeRetryCapacity-11, ahead)...),
			wantExpired: []int{10}, want: NoticeHold},
		{name: "full, all queued before the clock was set back", queued: queue(NoticeRetryCapacity, ahead), want: NoticeDrop},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expired, got := NoticeAdmission(tt.queued, tt.inFlight, tt.retryAt, now)
			if !slices.Equal(expired, tt.wantExpired) || got != tt.want {
				t.Errorf("NoticeAdmission = expired %v, %d; want expired %v, %d", expired, got, tt.wantExpired, tt.want)
			}
			if ix := NoticesExpired(tt.queued, now); !slices.Equal(ix, tt.wantExpired) {
				t.Errorf("NoticesExpired = %v, want %v", ix, tt.wantExpired)
			}
		})
	}
}

func TestNoticeHeldOff(t *testing.T) {
	now := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name    string
		retryAt time.Time
		want    bool
	}{
		{"no retry time", time.Time{}, false},
		{"retry time passed", now.Add(-time.Second), false},
		{"retry time now", now, false},
		{"retry time just ahead", now.Add(time.Second), true},
		{"retry time the spacing ahead", NoticeRetryAt(now, 0), true},
		{"retry time the longest delay ahead", NoticeRetryAt(now, 24*time.Hour), true},
		{"retry time past the longest delay ahead", now.Add(NoticeRetryMaxAge + time.Second), false},
		{"retry time a day ahead, before the clock was set back", now.Add(24 * time.Hour), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NoticeHeldOff(tt.retryAt, now); got != tt.want {
				t.Errorf("NoticeHeldOff(now%+v) = %v, want %v", tt.retryAt.Sub(now), got, tt.want)
			}
		})
	}
}
