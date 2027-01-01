package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/agentrun"
)

func TestAfterPlanningTurn(t *testing.T) {
	t.Parallel()

	raw := json.RawMessage(`{}`)
	startErr := errors.New("no agent backend")
	runErr := errors.New("exit status 1")
	limit := fmt.Errorf("turn: %w", &agentrun.LimitError{Line: "limit reached"})
	logRead := fmt.Errorf("%w: truncated", agentrun.ErrLogRead)
	cleanup := errors.Join(runErr, agentrun.ErrCleanup)
	lost := fmt.Errorf("resume: %w", agentrun.ErrSessionNotFound)

	for _, tc := range []struct {
		name       string
		in         PlanningTurn
		wantEnd    PlanningEnd
		wantAccept bool
		wantErr    error
	}{
		{"cancellation precedes a start failure", PlanningTurn{StartErr: startErr, CtxErr: context.Canceled}, PlanningKilled, false, nil},
		{"deadline precedes a start failure", PlanningTurn{StartErr: startErr, CtxErr: context.DeadlineExceeded}, PlanningKilled, false, nil},
		{"start failed from a cancellation", PlanningTurn{StartErr: fmt.Errorf("start: %w", context.Canceled)}, PlanningKilled, false, nil},
		{"start failed from a deadline", PlanningTurn{StartErr: fmt.Errorf("start: %w", context.DeadlineExceeded)}, PlanningKilled, false, nil},
		{"cancellation precedes a structured result", PlanningTurn{Result: agentrun.Result{Structured: raw}, CtxErr: context.Canceled}, PlanningKilled, false, nil},
		{"deadline precedes a usage limit", PlanningTurn{Result: agentrun.Result{Err: limit}, CtxErr: context.DeadlineExceeded}, PlanningKilled, false, nil},
		{"start failure", PlanningTurn{StartErr: startErr}, PlanningStartErr, false, startErr},
		{"usage limit precedes killed", PlanningTurn{Result: agentrun.Result{Err: limit, Killed: true, Structured: raw}}, PlanningLimit, false, limit},
		{"usage limit precedes a log-read error", PlanningTurn{Result: agentrun.Result{Err: errors.Join(limit, logRead)}}, PlanningLimit, false, limit},
		{"log-read error precedes killed", PlanningTurn{Result: agentrun.Result{Err: logRead, Killed: true, Structured: raw}}, PlanningRejected, false, logRead},
		{"cleanup error precedes killed", PlanningTurn{Result: agentrun.Result{Err: cleanup, Killed: true, Structured: raw}}, PlanningRejected, false, cleanup},
		{"killed withholds structured output", PlanningTurn{Result: agentrun.Result{Killed: true, Structured: raw}}, PlanningKilled, false, nil},
		{"structured output", PlanningTurn{Result: agentrun.Result{Structured: raw}}, "", true, nil},
		{"structured output despite a run error", PlanningTurn{Result: agentrun.Result{Err: runErr, Structured: raw}}, "", true, nil},
		{"missing session withholds structured output", PlanningTurn{Result: agentrun.Result{Err: lost, Structured: raw}}, "", false, lost},
		{"no structured output", PlanningTurn{}, "", false, ErrNoResult},
		{"run error without structured output", PlanningTurn{Result: agentrun.Result{Err: runErr}}, "", false, runErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			end, accept, err := AfterPlanningTurn(tc.in)
			if end != tc.wantEnd || accept != tc.wantAccept {
				t.Errorf("end = %q, accept = %v, want %q, %v", end, accept, tc.wantEnd, tc.wantAccept)
			}
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestAfterPlanningAccept(t *testing.T) {
	t.Parallel()

	rejected := errors.New("bad move")
	lost := fmt.Errorf("resume: %w", agentrun.ErrSessionNotFound)

	for _, tc := range []struct {
		name       string
		in         PlanningAccept
		wantEnd    PlanningEnd
		wantRepair Repair
	}{
		{"applied", PlanningAccept{Done: true, Session: "s"}, PlanningApplied, Repair{}},
		{"applied on the last repair", PlanningAccept{Done: true, Session: "s", Repairs: MaxRepairs, Restarted: true}, PlanningApplied, Repair{}},
		{"apply failure is not repaired", PlanningAccept{Done: true, Err: rejected, Session: "s"}, PlanningApplyErr, Repair{}},
		{"apply failure without a session does not restart", PlanningAccept{Done: true, Err: rejected}, PlanningApplyErr, Repair{}},
		{"rejected result resumes", PlanningAccept{Err: rejected, Session: "s"}, "", NextRepair("s", 0, rejected)},
		{"missing result resumes", PlanningAccept{Err: ErrNoResult, Session: "s"}, "", NextRepair("s", 0, ErrNoResult)},
		{"rejected result resumes after a restart", PlanningAccept{Err: rejected, Session: "s", Repairs: 1, Restarted: true}, "", NextRepair("s", 1, rejected)},
		{"last repair resumes", PlanningAccept{Err: rejected, Session: "s", Repairs: MaxRepairs - 1}, "", NextRepair("s", MaxRepairs-1, rejected)},
		{"no session restarts", PlanningAccept{Err: rejected}, "", Repair{Fresh: true}},
		{"lost session restarts", PlanningAccept{Err: lost, Session: "s", Repairs: 1}, "", Repair{Fresh: true}},
		{"no session after a restart", PlanningAccept{Err: rejected, Repairs: 1, Restarted: true}, PlanningRejected, Repair{}},
		{"lost session after a restart", PlanningAccept{Err: lost, Session: "s", Repairs: 2, Restarted: true}, PlanningRejected, Repair{}},
		{"repairs exhausted", PlanningAccept{Err: rejected, Session: "s", Repairs: MaxRepairs}, PlanningRejected, Repair{}},
		{"repairs exhausted before the first restart", PlanningAccept{Err: lost, Session: "s", Repairs: MaxRepairs}, PlanningRejected, Repair{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			end, repair := AfterPlanningAccept(tc.in)
			if end != tc.wantEnd || repair != tc.wantRepair {
				t.Errorf("got %q, %+v, want %q, %+v", end, repair, tc.wantEnd, tc.wantRepair)
			}
		})
	}
}

func TestPlanningFailure(t *testing.T) {
	t.Parallel()

	detail := "a\n  " + strings.Repeat("é", 401)
	cause := errors.New(detail)
	refineDetail := "a " + strings.Repeat("é", 398) + "…"
	replanDetail := "a " + strings.Repeat("é", 298) + "…"
	for _, tc := range []struct {
		kind PlanningKind
		end  PlanningEnd
		err  error
		want string
	}{
		{RefineRound, PlanningApplied, nil, ""},
		{RefineRound, PlanningApplyErr, cause, "Backlog refinement could not apply all writes: " + refineDetail},
		{RefineRound, PlanningLimit, cause, ""},
		{RefineRound, PlanningStartErr, cause, "Backlog refinement could not start: " + detail},
		{RefineRound, PlanningKilled, nil, "Backlog refinement stopped: it ran past the timeout, or the dispatcher stopped."},
		{RefineRound, PlanningRejected, cause, "Backlog refinement failed: " + refineDetail},
		{ReplanRound, PlanningApplied, nil, ""},
		{ReplanRound, PlanningApplyErr, cause, detail},
		{ReplanRound, PlanningLimit, cause, ""},
		{ReplanRound, PlanningStartErr, cause, "the planner could not start: " + detail},
		{ReplanRound, PlanningKilled, nil, "the planner ran past the timeout, or the dispatcher stopped"},
		{ReplanRound, PlanningRejected, cause, "the planner's plan did not hold: " + replanDetail},
		{AuditRound, PlanningApplied, nil, ""},
		{AuditRound, PlanningApplyErr, cause, detail},
		{AuditRound, PlanningLimit, cause, detail},
		{AuditRound, PlanningStartErr, cause, "could not start: " + detail},
		{AuditRound, PlanningKilled, nil, "it ran past the timeout, or the dispatcher stopped"},
		{AuditRound, PlanningRejected, cause, detail},
	} {
		t.Run(string(tc.kind)+"/"+string(tc.end), func(t *testing.T) {
			t.Parallel()
			got := PlanningFailure(tc.kind, tc.end, tc.err)
			if tc.want == "" {
				if got != nil {
					t.Errorf("got %v, want nil", got)
				}
				return
			}
			if got == nil || got.Error() != tc.want {
				t.Fatalf("got %v, want %q", got, tc.want)
			}
			if tc.kind == AuditRound && tc.err != nil {
				if tc.end == PlanningStartErr {
					got = errors.Unwrap(got)
				}
				if got != tc.err { //nolint:errorlint // A further wrapper would break error identity.
					t.Error("audit lost the original error")
				}
			}
		})
	}
}
