package pipeline

import (
	"reflect"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/github/ghtype"
)

func TestMainRedNotice(t *testing.T) {
	named := func(n, conclusion string) ghtype.Check { c := failed(conclusion); c.Name = n; return c }
	cases := []struct {
		name string
		main ghtype.CI
		want []string
	}{
		{"not read", ghtype.CI{}, nil},
		{"pass", ghtype.CI{State: "pass"}, nil},
		{"a failure while others run", ghtype.CI{State: "pending", Failed: []ghtype.Check{named("go", "FAILURE")}}, nil},
		{"only cancelled or timed out", ghtype.CI{State: "fail", Failed: []ghtype.Check{named("go", "CANCELLED"), named("e2e", "TIMED_OUT")}}, nil},
		{"failed by code", ghtype.CI{State: "fail", Failed: []ghtype.Check{named("go", "FAILURE"), named("e2e", "CANCELLED"), named("lint", "FAILURE")}}, []string{"go", "lint"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := MainRedNotice(c.main); !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

// An implement brief names a check main failed by its code even while
// another still runs there; the notice and the levels wait for it to settle.
func TestMainFailed(t *testing.T) {
	named := func(n, conclusion string) ghtype.Check { c := failed(conclusion); c.Name = n; return c }
	cases := []struct {
		name string
		main ghtype.CI
		want []string
	}{
		{"not read", ghtype.CI{}, nil},
		{"pass", ghtype.CI{State: "pass"}, nil},
		{"a failure while another runs", ghtype.CI{State: "pending", Failed: []ghtype.Check{named("go", "FAILURE")}}, []string{"go"}},
		{"only cancelled or timed out", ghtype.CI{State: "fail", Failed: []ghtype.Check{named("go", "CANCELLED"), named("e2e", "TIMED_OUT")}}, nil},
		{"failed by code", ghtype.CI{State: "fail", Failed: []ghtype.Check{named("go", "FAILURE"), named("e2e", "CANCELLED")}}, []string{"go"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := MainFailed(c.main); !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestMainStalledNotice(t *testing.T) {
	stuck := running(View{}).Main
	cases := []struct {
		name string
		main ghtype.CI
		age  time.Duration
		want []string
	}{
		{"running inside the limit", stuck, MainRunLimit, nil},
		{"running past the limit", stuck, MainRunLimit + time.Minute, []string{macos}},
		{"nothing running past the limit", ghtype.CI{State: "pass"}, MainRunLimit + time.Minute, nil},
		{"not read", ghtype.CI{}, MainRunLimit + time.Minute, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := MainStalledNotice(c.main, c.age); !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestMainHeadAge(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name      string
		prev      MainHead
		sha       string
		committed time.Time
		want      time.Duration
		wantSeen  time.Time
	}{
		{"old commit seen just now", MainHead{}, "a", now.Add(-2 * time.Hour), 0, now},
		{"fresh commit counts from the commit", MainHead{Sha: "a", Seen: now.Add(-10 * time.Minute)}, "a", now.Add(-5 * time.Minute), 5 * time.Minute, now.Add(-10 * time.Minute)},
		{"same sha on a later tick grows", MainHead{Sha: "a", Seen: now.Add(-40 * time.Minute)}, "a", now.Add(-3 * time.Hour), 40 * time.Minute, now.Add(-40 * time.Minute)},
		{"new sha resets", MainHead{Sha: "a", Seen: now.Add(-40 * time.Minute)}, "b", now.Add(-3 * time.Hour), 0, now},
		{"commit clock ahead", MainHead{}, "a", now.Add(time.Minute), -time.Minute, now},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			age, rec := MainHeadAge(c.prev, c.sha, c.committed, now)
			if age != c.want {
				t.Errorf("age = %v, want %v", age, c.want)
			}
			if want := (MainHead{Sha: c.sha, Seen: c.wantSeen}); rec != want {
				t.Errorf("record = %+v, want %+v", rec, want)
			}
		})
	}
}
