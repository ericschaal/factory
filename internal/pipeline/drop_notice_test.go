package pipeline

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

func TestDropRequestReply(t *testing.T) {
	t.Parallel()

	const tag = "[demo/b-1]"
	cases := []struct {
		name string
		step DropStep
		bead *beadtype.Bead
		want string
	}{
		{
			name: "drop now",
			step: DropNow,
			bead: &beadtype.Bead{ID: "b-1"},
			want: "[demo/b-1]: drop under way.",
		},
		{
			name: "stopping a live run",
			step: DropStopRun,
			bead: &beadtype.Bead{ID: "b-1", Assignee: "factory-run-1"},
			want: "[demo/b-1]: drop under way; stopping its run factory-run-1.",
		},
		{
			name: "waiting for another claim",
			step: DropWaitRun,
			bead: &beadtype.Bead{ID: "b-1", Assignee: "eric"},
			want: "[demo/b-1]: drop under way; it waits for eric to let go of the bead.",
		},
		{
			name: "closed as merged",
			step: DropClosed,
			bead: &beadtype.Bead{ID: "b-1", CloseReason: MergedReason("https://github.com/o/r/pull/7", "abc")},
			want: "[demo/b-1] already merged: too late to drop it.",
		},
		{
			name: "closed as dropped",
			step: DropClosed,
			bead: &beadtype.Bead{ID: "b-1", CloseReason: DroppedReason(LeadDrop)},
			want: "[demo/b-1] is already dropped.",
		},
		{
			name: "closed otherwise",
			step: DropClosed,
			bead: &beadtype.Bead{ID: "b-1", CloseReason: "done"},
			want: "[demo/b-1] is already closed: done",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := DropRequestReply(tag, c.step, c.bead); got != c.want {
				t.Errorf("DropRequestReply() = %q, want %q", got, c.want)
			}
		})
	}
}

func TestDropTerminalReply(t *testing.T) {
	t.Parallel()

	const tag = "[demo/b-1]"
	cases := []struct {
		name    string
		running bool
		want    string
	}{
		{
			name:    "dispatcher running",
			running: true,
			want:    "[demo/b-1]: drop requested; the dispatcher checks its PR and processes the request on its next tick.",
		},
		{
			name:    "dispatcher not running",
			running: false,
			want:    "[demo/b-1]: drop requested; the dispatcher checks its PR and processes the request when factory run starts.",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := DropTerminalReply(tag, c.running); got != c.want {
				t.Errorf("DropTerminalReply() = %q, want %q", got, c.want)
			}
		})
	}
}

func TestDropClosedReply(t *testing.T) {
	t.Parallel()

	const tag = "[demo/b-1]"
	longPrefix := "Superseded by b-2: "
	longReason := "  Superseded by\n\tb-2:  " + strings.Repeat("é", 170)
	longClipped := longPrefix + strings.Repeat("é", dropNoticeLimit-len(longPrefix)) + "…"

	cases := []struct {
		name   string
		reason string
		want   string
	}{
		{
			name:   "merged",
			reason: MergedReason("https://github.com/o/r/pull/7", "abc"),
			want:   "[demo/b-1] already merged: too late to drop it.",
		},
		{
			name:   "already dropped",
			reason: DroppedReason(LeadDrop),
			want:   "[demo/b-1] is already dropped.",
		},
		{
			name:   "already dropped via closed PR",
			reason: "PR https://github.com/o/r/pull/7 was closed without merging",
			want:   "[demo/b-1] is already dropped.",
		},
		{
			name:   "closed otherwise",
			reason: AlreadyDoneReason("internal/pipeline/drop.go:12"),
			want:   "[demo/b-1] is already closed: Already done: internal/pipeline/drop.go:12",
		},
		{
			name:   "closed otherwise multiline over 160 runes",
			reason: longReason,
			want:   "[demo/b-1] is already closed: " + longClipped,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := DropClosedReply(tag, c.reason); got != c.want {
				t.Errorf("DropClosedReply() = %q, want %q", got, c.want)
			}
		})
	}
}

func TestDropMergedFirstNotice(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		tag   string
		prURL string
		want  string
	}{
		{
			name:  "standard PR URL",
			tag:   "[demo/b-1]",
			prURL: "https://github.com/o/r/pull/7",
			want:  "[demo/b-1] merged before the drop could close its PR https://github.com/o/r/pull/7, so it was not dropped.",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := DropMergedFirstNotice(c.tag, c.prURL); got != c.want {
				t.Errorf("DropMergedFirstNotice() = %q, want %q", got, c.want)
			}
		})
	}
}

func TestDropFailedNotice(t *testing.T) {
	t.Parallel()

	wantBody := []string{"The factory tries it again each tick; until it goes through, the bead waits."}
	longPrefix := "gh pr close: "
	longErr := errors.New("  gh pr\n\tclose:  " + strings.Repeat("é", 170))
	longDetail := longPrefix + strings.Repeat("é", dropNoticeLimit-len(longPrefix)) + "…"

	cases := []struct {
		name       string
		err        error
		wantDetail string
		wantLine   string
		wantBody   []string
	}{
		{
			name:       "single line error",
			err:        errors.New("gh pr close: exit status 1"),
			wantDetail: "gh pr close: exit status 1",
			wantLine:   "Your drop failed: gh pr close: exit status 1",
			wantBody:   wantBody,
		},
		{
			name:       "multiline error over 160 runes",
			err:        longErr,
			wantDetail: longDetail,
			wantLine:   "Your drop failed: " + longDetail,
			wantBody:   wantBody,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			detail, line, body := DropFailedNotice(c.err)
			if detail != c.wantDetail {
				t.Errorf("detail = %q, want %q", detail, c.wantDetail)
			}
			if line != c.wantLine {
				t.Errorf("line = %q, want %q", line, c.wantLine)
			}
			if !slices.Equal(body, c.wantBody) {
				t.Errorf("body = %q, want %q", body, c.wantBody)
			}
		})
	}
}
