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
