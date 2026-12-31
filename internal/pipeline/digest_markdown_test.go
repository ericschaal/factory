package pipeline

import (
	"strings"
	"testing"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

func TestDigestBeadsError(t *testing.T) {
	prose := "## Shipped\nPR #1\n## In flight\nWork in progress"
	for _, tc := range []struct {
		name        string
		digest      Digest
		wantWaiting string
		wantStuck   string
		wantNumbers string
	}{
		{
			name:        "no error and empty",
			digest:      Digest{Closed: 2, Runs: 3, HandUps: 1},
			wantWaiting: "None.",
			wantStuck:   "None.",
			wantNumbers: "- Beads closed: 2\n- Bugs traced to merged PRs: 0\n- Runs: 3\n- Escalations: 0\n- Hand-ups to the advanced models: 1 (open beads on them: 0)\n- Token cost: none reported",
		},
		{
			name: "no error with waiting and stuck",
			digest: Digest{
				Waiting:  []Waiting{{ID: "w-1", Title: "Ask", Stage: "stage:review", Question: "OK?", Since: digestNow.Add(-5 * time.Hour)}},
				Stuck:    []StuckBead{{ID: "s-1", Title: "Hung", Stage: "stage:ci", Reason: "CI has not finished", Since: digestNow.Add(-30 * time.Hour)}},
				Closed:   1,
				HandUps:  1,
				Advanced: 2,
			},
			wantWaiting: `- w-1 "Ask" (stage:review), waiting 5h: OK?`,
			wantStuck:   `- s-1 "Hung" (stage:ci), no record for 30h: CI has not finished`,
			wantNumbers: "- Beads closed: 1\n- Bugs traced to merged PRs: 0\n- Runs: 0\n- Escalations: 0\n- Hand-ups to the advanced models: 1 (open beads on them: 2)\n- Token cost: none reported",
		},
		{
			name:        "beads error",
			digest:      Digest{BeadsErr: "bd: exit 1", Closed: 2, Runs: 3, HandUps: 1},
			wantWaiting: "Could not read the beads: bd: exit 1",
			wantStuck:   "Could not read the beads: bd: exit 1",
			wantNumbers: "- Beads closed: 2\n- Bugs traced to merged PRs: 0\n- Runs: 3\n- Escalations: 0\n- Hand-ups to the advanced models: 1 (open beads on them: unknown)\n- Token cost: none reported",
		},
		{
			name:        "multiline beads error",
			digest:      Digest{BeadsErr: "bd list failed\ndatabase locked"},
			wantWaiting: "Could not read the beads: bd list failed database locked",
			wantStuck:   "Could not read the beads: bd list failed database locked",
			wantNumbers: "- Beads closed: 0\n- Bugs traced to merged PRs: 0\n- Runs: 0\n- Escalations: 0\n- Hand-ups to the advanced models: 0 (open beads on them: unknown)\n- Token cost: none reported",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.digest.WaitingMarkdown(digestNow); got != tc.wantWaiting {
				t.Errorf("WaitingMarkdown = %q, want %q", got, tc.wantWaiting)
			}
			if got := tc.digest.StuckMarkdown(digestNow); got != tc.wantStuck {
				t.Errorf("StuckMarkdown = %q, want %q", got, tc.wantStuck)
			}
			if got := tc.digest.NumbersMarkdown(); got != tc.wantNumbers {
				t.Errorf("NumbersMarkdown = %q, want %q", got, tc.wantNumbers)
			}
			wantMD := "## Shipped\nPR #1\n\n## Waiting on you\n" + tc.wantWaiting +
				"\n\n## Stuck\n" + tc.wantStuck +
				"\n\n## In flight\nWork in progress\n\n## Numbers\n" + tc.wantNumbers
			if got := tc.digest.Markdown(prose, digestNow); got != wantMD {
				t.Errorf("Markdown:\ngot:\n%s\nwant:\n%s", got, wantMD)
			}
		})
	}
}

func TestDigestUnreadableNeedsHumanRendered(t *testing.T) {
	t.Parallel()
	const stateErr = "w-1: metadata factory: unreadable state: version 99, this dispatcher reads 1"
	open := []DigestBead{
		{
			Bead: beadtype.Bead{
				ID:        "w-1",
				Title:     "Choose rollout",
				Status:    beadtype.StatusBlocked,
				Labels:    []string{beadtype.StageReview, beadtype.NeedsHuman, beadtype.TierAdvanced},
				CreatedAt: digestNow.Add(-30 * time.Hour),
			},
			StateErr: stateErr,
		},
	}
	d := BuildDigest(open, nil, digestNow.Local(), digestNow)
	md := d.Markdown("## Shipped\nNone.\n## In flight\nNone.", digestNow)

	waiting := Section(md, "Waiting on you")
	if waiting == "None." || strings.Contains(md, "## Waiting on you\nNone.") {
		t.Fatalf("digest reported nobody waiting on the lead:\n%s", md)
	}
	wantWaiting := `- w-1 "Choose rollout" (stage:review), waiting 30h: could not read the state: ` + stateErr
	if waiting != wantWaiting {
		t.Errorf("Waiting on you section:\ngot:  %q\nwant: %q", waiting, wantWaiting)
	}
	if !strings.Contains(md, "open beads on them: 1") {
		t.Errorf("digest missing advanced count:\n%s", md)
	}
}
