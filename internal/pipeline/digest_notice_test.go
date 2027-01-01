package pipeline

import (
	"slices"
	"testing"
	"time"
)

func TestDigestNotice(t *testing.T) {
	now := time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)
	prysm := RepoDigest{Repo: "prysm", Digest: Digest{
		Closed:  3,
		Waiting: []Waiting{{ID: "p-1", Title: "Add CSV export", Since: now.Add(-50 * time.Hour)}},
		Stuck:   []StuckBead{{ID: "p-2", Title: "Fix login", Since: now.Add(-30 * time.Hour)}},
	}}
	broken := prysm
	broken.Repo = "broken"
	broken.BeadsErr = "bd: exit 1"
	broken.Spend.USD = 1.5

	for _, c := range []struct {
		name string
		ds   []RepoDigest
		want []string
	}{
		{
			name: "summaries before entries",
			ds:   []RepoDigest{prysm, {Repo: "factory", Digest: Digest{Closed: 12}}},
			want: []string{
				"prysm: 3 closed, 1 waiting on you, 1 stuck",
				"factory: 12 closed",
				"Waiting on you 2d 2h: Add CSV export (p-1)",
				"Stuck 30h: Fix login (p-2)",
			},
		},
		{
			name: "estimated and partial spend",
			ds: []RepoDigest{{Repo: "factory", Digest: Digest{
				Spend: Spend{USD: 1.5}, Usage: UsageTotals{Estimated: 0.25, Unknown: 1},
			}}},
			want: []string{"factory: 0 closed, $1.50 in tokens ($0.25 estimated), partial"},
		},
		{
			name: "unreadable beads suppress counts and entries",
			ds:   []RepoDigest{broken},
			want: []string{"broken: 3 closed, $1.50 in tokens, could not read beads"},
		},
		{
			name: "three entries across repositories in repository order",
			ds: []RepoDigest{prysm, {Repo: "factory", Digest: Digest{
				Waiting: []Waiting{
					{ID: "f-1", Title: "Choose model", Since: now.Add(-time.Hour)},
					{ID: "f-2"}, {ID: "f-3"},
				},
				Stuck: []StuckBead{{ID: "f-4"}, {ID: "f-5"}, {ID: "f-6"}},
			}}},
			want: []string{
				"prysm: 3 closed, 1 waiting on you, 1 stuck",
				"factory: 0 closed, 3 waiting on you, 3 stuck",
				"Waiting on you 2d 2h: Add CSV export (p-1)",
				"Stuck 30h: Fix login (p-2)",
				"Waiting on you 1h: Choose model (f-1)",
				"and 5 more",
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := DigestNotice(c.ds, now); !slices.Equal(got, c.want) {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}
