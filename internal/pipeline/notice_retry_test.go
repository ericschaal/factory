package pipeline

import (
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
	fresh, old := now.Add(-time.Minute), now.Add(-NoticeRetryMaxAge)
	queue := func(n int, at time.Time) []time.Time {
		q := make([]time.Time, n)
		for i := range q {
			q[i] = at
		}
		return q
	}
	tests := []struct {
		name        string
		queued      []time.Time
		inFlight    bool
		retryAt     time.Time
		wantExpired int
		want        NoticeAdmit
	}{
		{name: "nothing waits", want: NoticeSend},
		{name: "nothing waits and the retry time has come", retryAt: now, want: NoticeSend},
		{name: "nothing waits but sending is held off", retryAt: now.Add(time.Second), want: NoticeHold},
		{name: "others wait", queued: queue(1, fresh), want: NoticeHold},
		{name: "one is being sent", inFlight: true, want: NoticeHold},
		{name: "one place left", queued: queue(NoticeRetryCapacity-1, fresh), want: NoticeHold},
		{name: "full", queued: queue(NoticeRetryCapacity, fresh), want: NoticeDrop},
		{name: "full with the one being sent", queued: queue(NoticeRetryCapacity-1, fresh), inFlight: true, want: NoticeDrop},
		{name: "full of expired ones", queued: queue(NoticeRetryCapacity, old),
			wantExpired: NoticeRetryCapacity, want: NoticeSend},
		{name: "full of expired ones while sending is held off", queued: queue(NoticeRetryCapacity, old), retryAt: now.Add(time.Minute),
			wantExpired: NoticeRetryCapacity, want: NoticeHold},
		{name: "full of expired ones while one is being sent", queued: queue(NoticeRetryCapacity-1, old), inFlight: true,
			wantExpired: NoticeRetryCapacity - 1, want: NoticeHold},
		{name: "full, the oldest expired", queued: append(queue(1, old), queue(NoticeRetryCapacity-1, fresh)...),
			wantExpired: 1, want: NoticeHold},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expired, got := NoticeAdmission(tt.queued, tt.inFlight, tt.retryAt, now)
			if expired != tt.wantExpired || got != tt.want {
				t.Errorf("NoticeAdmission = %d expired, %d; want %d expired, %d", expired, got, tt.wantExpired, tt.want)
			}
			if n := NoticesExpired(tt.queued, now); n != tt.wantExpired {
				t.Errorf("NoticesExpired = %d, want %d", n, tt.wantExpired)
			}
		})
	}
}
