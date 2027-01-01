package pipeline

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/agentrun"
)

func TestAfterJobCheck(t *testing.T) {
	t.Parallel()

	rejected := errors.New("wrong head")
	treeErr := errors.New("git status failed")
	harvestInfra := fmt.Errorf("harvest: %w", ErrInfra)
	harvestCanceled := fmt.Errorf("harvest: %w", context.Canceled)
	harvestDeadline := fmt.Errorf("harvest: %w", context.DeadlineExceeded)
	harvestBadBranch := errors.New("branch missing")
	lostSession := fmt.Errorf("resume: %w", agentrun.ErrSessionNotFound)

	for _, tc := range []struct {
		name       string
		in         CheckedJob
		want       JobOutcome
		wantPrompt string
	}{
		{
			name: "valid result applies",
			in:   CheckedJob{Session: "s"},
			want: JobApply,
		},
		{
			name: "valid result remains eligible to apply during shutdown",
			in:   CheckedJob{Stopping: true, Session: "s"},
			want: JobApply,
		},
		{
			name: "valid result ignores stale read flags",
			in:   CheckedJob{ReviewTree: true, Harvest: true, Stopping: true, Session: "s"},
			want: JobApply,
		},
		{
			name: "unreadable review tree retries next tick",
			in:   CheckedJob{Err: treeErr, ReviewTree: true, Session: "s"},
			want: JobRetry,
		},
		{
			name: "unreadable review tree wins during shutdown",
			in:   CheckedJob{Err: treeErr, ReviewTree: true, Stopping: true, Session: "s"},
			want: JobRetry,
		},
		{
			name: "retryable harvest infra error retries next tick",
			in:   CheckedJob{Err: harvestInfra, Harvest: true, Session: "s"},
			want: JobRetry,
		},
		{
			name: "retryable harvest canceled error retries next tick",
			in:   CheckedJob{Err: harvestCanceled, Harvest: true, Session: "s"},
			want: JobRetry,
		},
		{
			name: "retryable harvest deadline error retries next tick",
			in:   CheckedJob{Err: harvestDeadline, Harvest: true, Session: "s"},
			want: JobRetry,
		},
		{
			name: "retryable harvest error wins during shutdown",
			in:   CheckedJob{Err: harvestInfra, Harvest: true, Stopping: true, Session: "s"},
			want: JobRetry,
		},
		{
			name:       "non-harvest infra error follows rejection policy",
			in:         CheckedJob{Err: harvestInfra, Session: "s"},
			want:       JobRepair,
			wantPrompt: NextRepair("s", 0, harvestInfra).Prompt,
		},
		{
			name:       "non-retryable harvest error repairs when allowed",
			in:         CheckedJob{Err: harvestBadBranch, Harvest: true, Session: "s"},
			want:       JobRepair,
			wantPrompt: NextRepair("s", 0, harvestBadBranch).Prompt,
		},
		{
			name: "non-retryable harvest error is lost during shutdown",
			in:   CheckedJob{Err: harvestBadBranch, Harvest: true, Stopping: true, Session: "s"},
			want: JobLost,
		},
		{
			name: "non-retryable harvest error fails when repair is exhausted",
			in:   CheckedJob{Err: harvestBadBranch, Harvest: true, Session: "s", Repairs: MaxRepairs},
			want: JobFail,
		},
		{
			name: "non-retryable harvest error fails when fresh session is required",
			in:   CheckedJob{Err: harvestBadBranch, Harvest: true},
			want: JobFail,
		},
		{
			name: "rejected result during shutdown is treated as lost",
			in:   CheckedJob{Err: rejected, Stopping: true, Session: "s"},
			want: JobLost,
		},
		{
			name: "missing result during shutdown is treated as lost",
			in:   CheckedJob{Err: ErrNoResult, Stopping: true, Session: "s"},
			want: JobLost,
		},
		{
			name:       "rejected result resumes repair with prompt",
			in:         CheckedJob{Err: rejected, Session: "s"},
			want:       JobRepair,
			wantPrompt: NextRepair("s", 0, rejected).Prompt,
		},
		{
			name:       "missing result resumes repair with prompt",
			in:         CheckedJob{Err: ErrNoResult, Session: "s"},
			want:       JobRepair,
			wantPrompt: NextRepair("s", 0, ErrNoResult).Prompt,
		},
		{
			name:       "last repair turn before cap resumes repair",
			in:         CheckedJob{Err: rejected, Session: "s", Repairs: MaxRepairs - 1},
			want:       JobRepair,
			wantPrompt: NextRepair("s", MaxRepairs-1, rejected).Prompt,
		},
		{
			name: "repair exhausted takes normal failure path",
			in:   CheckedJob{Err: rejected, Session: "s", Repairs: MaxRepairs},
			want: JobFail,
		},
		{
			name: "missing session requires fresh session and takes normal failure path",
			in:   CheckedJob{Err: rejected},
			want: JobFail,
		},
		{
			name: "lost session error requires fresh session and takes normal failure path",
			in:   CheckedJob{Err: lostSession, Session: "s", Repairs: 1},
			want: JobFail,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, prompt := AfterJobCheck(tc.in)
			if got != tc.want {
				t.Errorf("outcome = %q, want %q", got, tc.want)
			}
			if prompt != tc.wantPrompt {
				t.Errorf("prompt = %q, want %q", prompt, tc.wantPrompt)
			}
		})
	}
}

func TestJobFailureReason(t *testing.T) {
	t.Parallel()

	rejected := errors.New("wrong\nhead")
	unavailable := errors.New("backend\n unavailable")
	for _, tc := range []struct {
		name     string
		started  int
		startErr error
		want     string
	}{
		{"no repairs", 0, nil, "wrong head"},
		{"one repair", 1, nil, "the implement-bead result was rejected after 1 repair turn: wrong head"},
		{"several repairs", 3, nil, "the implement-bead result was rejected after 3 repair turns: wrong head"},
		{"first launch failed", 0, unavailable, "the implement-bead result was rejected: wrong head. Could not start repair: backend unavailable"},
		{"next preparation failed", 1, errors.New("missing inputs"), "the implement-bead result was rejected after 1 repair turn: wrong head. Could not start repair: missing inputs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := JobFailureReason("implement-bead", rejected, tc.startErr, tc.started)
			if got != tc.want {
				t.Errorf("JobFailureReason = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestJobFailureReasonInEscalation(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("é", 600)
	why := JobFailureReason("implement-bead", errors.New("wrong head "+long), errors.New("backend unavailable "+long), 2)
	w, _, _ := (FailedRun{State: State{Failures: 1}, Why: why}).Record()
	if w.Question == nil {
		t.Fatal("expected escalation after second failure")
	}
	for _, cause := range []string{"wrong head", "Could not start repair: backend unavailable"} {
		if !strings.Contains(w.Question.Ask, cause) {
			t.Errorf("question %q missing %q", w.Question.Ask, cause)
		}
	}
}
