package pipeline

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github/ghtype"
)

func TestMainNotices(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 4, 15, 30, 0, 0, time.UTC)
	fullSHA := "0123456789abcdef0123456789abcdef01234567"
	shortSHA := "abc123"
	named := func(name, conclusion string) ghtype.Check {
		c := failed(conclusion)
		c.Name = name
		return c
	}
	pending := func(name string) ghtype.Check {
		return ghtype.Check{Name: name, Status: "IN_PROGRESS"}
	}

	longPrefix := "HTTP 500: "
	longErr := errors.New("  HTTP 500:\n\t" + strings.Repeat("a", 200))
	longLine := longPrefix + strings.Repeat("a", mainUnreadableLimit-len(longPrefix)) + "…"

	cases := []struct {
		name string
		obs  MainObservation
		want []MainNotice
	}{
		{
			name: "healthy",
			obs: MainObservation{
				Repo:   "demo",
				Branch: "main",
				Head:   fullSHA,
				CI:     ghtype.CI{State: ghtype.CIPass},
				Age:    MainRunLimit + 10*time.Minute,
				Now:    now,
			},
		},
		{
			name: "pending inside run limit",
			obs: MainObservation{
				Repo:   "demo",
				Branch: "main",
				Head:   fullSHA,
				CI:     ghtype.CI{State: ghtype.CIPending, Pending: []ghtype.Check{pending("test")}},
				Age:    MainRunLimit,
				Now:    now,
			},
		},
		{
			name: "only infra failures",
			obs: MainObservation{
				Repo:   "demo",
				Branch: "main",
				Head:   fullSHA,
				CI: ghtype.CI{
					State:  ghtype.CIFail,
					Failed: []ghtype.Check{named("go", "CANCELLED"), named("e2e", "TIMED_OUT")},
				},
				Now: now,
			},
		},
		{
			name: "red with full sha",
			obs: MainObservation{
				Repo:   "demo",
				Branch: "main",
				Head:   fullSHA,
				CI: ghtype.CI{
					State:  ghtype.CIFail,
					Failed: []ghtype.Check{named("go", "FAILURE"), named("e2e", "CANCELLED"), named("lint", "FAILURE")},
				},
				Now: now,
			},
			want: []MainNotice{{
				Event:  events.MainRed,
				Detail: fullSHA,
				Title:  "[demo] main is red at 0123456789ab",
				Line:   "Failing: go, lint.",
				Body:   []string{"PRs failing the same checks wait instead of going to their authors. The merge line keeps running, so a fix can merge."},
			}},
		},
		{
			name: "red with short sha",
			obs: MainObservation{
				Repo:   "demo",
				Branch: "trunk",
				Head:   shortSHA,
				CI: ghtype.CI{
					State:  ghtype.CIFail,
					Failed: []ghtype.Check{named("test", "FAILURE")},
				},
				Now: now,
			},
			want: []MainNotice{{
				Event:  events.MainRed,
				Detail: shortSHA,
				Title:  "[demo] trunk is red at abc123",
				Line:   "Failing: test.",
				Body:   []string{"PRs failing the same checks wait instead of going to their authors. The merge line keeps running, so a fix can merge."},
			}},
		},
		{
			name: "stalled with full sha",
			obs: MainObservation{
				Repo:   "demo",
				Branch: "main",
				Head:   fullSHA,
				CI: ghtype.CI{
					State:   ghtype.CIPending,
					Pending: []ghtype.Check{pending("test"), pending("macos")},
				},
				Age: MainRunLimit + 2*time.Minute + 35*time.Second,
				Now: now,
			},
			want: []MainNotice{{
				Event:  events.MainStalled,
				Detail: fullSHA,
				Title:  "[demo] checks still run on main at 0123456789ab",
				Line:   "Still running 1h3m0s after the commit: test, macos.",
				Body:   []string{"PRs failing the same checks no longer wait for them and go to their authors. Look at why the runs hang, or cancel them."},
			}},
		},
		{
			name: "stalled with short sha",
			obs: MainObservation{
				Repo:   "demo",
				Branch: "trunk",
				Head:   shortSHA,
				CI: ghtype.CI{
					State:   ghtype.CIPending,
					Pending: []ghtype.Check{pending("test")},
				},
				Age: MainRunLimit + time.Minute,
				Now: now,
			},
			want: []MainNotice{{
				Event:  events.MainStalled,
				Detail: shortSHA,
				Title:  "[demo] checks still run on trunk at abc123",
				Line:   "Still running 1h1m0s after the commit: test.",
				Body:   []string{"PRs failing the same checks no longer wait for them and go to their authors. Look at why the runs hang, or cancel them."},
			}},
		},
		{
			name: "unreadable collapses whitespace and adds calendar day",
			obs: MainObservation{
				Repo:   "demo",
				Branch: "main",
				Err:    errors.New("HTTP 403:\n\tResource not accessible  by integration"),
				Now:    now,
			},
			want: []MainNotice{{
				Event:  events.MainUnreadable,
				Detail: "HTTP 403: Resource not accessible by integration (2026-12-04)",
				Title:  "[demo] the checks on main cannot be read",
				Line:   "HTTP 403: Resource not accessible by integration",
				Body:   []string{"Red PRs wait at ci, review and merge until they can be read."},
			}},
		},
		{
			name: "unreadable clips error at 160 runes",
			obs: MainObservation{
				Repo:   "demo",
				Branch: "trunk",
				Head:   fullSHA,
				CI: ghtype.CI{
					State:  ghtype.CIFail,
					Failed: []ghtype.Check{named("test", "FAILURE")},
				},
				Age: MainRunLimit + time.Minute,
				Err: longErr,
				Now: now,
			},
			want: []MainNotice{{
				Event:  events.MainUnreadable,
				Detail: longLine + " (2026-12-04)",
				Title:  "[demo] the checks on trunk cannot be read",
				Line:   longLine,
				Body:   []string{"Red PRs wait at ci, review and merge until they can be read."},
			}},
		},
		{
			name: "red and stalled together",
			obs: MainObservation{
				Repo:   "demo",
				Branch: "main",
				Head:   fullSHA,
				CI: ghtype.CI{
					State:   ghtype.CIFail,
					Failed:  []ghtype.Check{named("lint", "FAILURE")},
					Pending: []ghtype.Check{pending("e2e")},
				},
				Age: MainRunLimit + 5*time.Minute,
				Now: now,
			},
			want: []MainNotice{
				{
					Event:  events.MainRed,
					Detail: fullSHA,
					Title:  "[demo] main is red at 0123456789ab",
					Line:   "Failing: lint.",
					Body:   []string{"PRs failing the same checks wait instead of going to their authors. The merge line keeps running, so a fix can merge."},
				},
				{
					Event:  events.MainStalled,
					Detail: fullSHA,
					Title:  "[demo] checks still run on main at 0123456789ab",
					Line:   "Still running 1h5m0s after the commit: e2e.",
					Body:   []string{"PRs failing the same checks no longer wait for them and go to their authors. Look at why the runs hang, or cancel them."},
				},
			},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got := MainNotices(c.obs)
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("MainNotices() =\n%+v\nwant:\n%+v", got, c.want)
			}
		})
	}
}
