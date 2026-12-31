package pipeline

import (
	"slices"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
)

func TestDispatchable(t *testing.T) {
	for _, tt := range []struct {
		name string
		b    beadtype.Bead
		want bool
	}{
		{"queued", beadtype.Bead{Labels: []string{beadtype.StageImplement}}, true},
		{"in review", beadtype.Bead{Labels: []string{beadtype.StageReview}}, true},
		{"backlog", beadtype.Bead{}, false},
		{"ready backlog bead", beadtype.Bead{Labels: []string{beadtype.Ready}}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := Dispatchable(&tt.b); got != tt.want {
				t.Errorf("Dispatchable = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestObserveQueued(t *testing.T) {
	for _, tt := range []struct {
		name                        string
		labels                      []string
		fetched, observe, useGitHub bool
	}{
		{"backlog", nil, true, false, false},
		{"unknown stage", []string{"stage:other"}, true, false, false},
		{"plan edit pending", []string{beadtype.StageImplement, PlanEditPending}, true, false, false},
		{"waiting on lead", []string{beadtype.StageReview, beadtype.NeedsHuman}, true, false, false},
		{"implement", []string{beadtype.StageImplement}, true, true, false},
		{"implement after failed fetch", []string{beadtype.StageImplement}, false, true, false},
		{"ci", []string{beadtype.StageCI}, true, true, true},
		{"ci after failed fetch", []string{beadtype.StageCI}, false, false, false},
		{"review", []string{beadtype.StageReview}, true, true, true},
		{"review after failed fetch", []string{beadtype.StageReview}, false, false, false},
		{"changes", []string{beadtype.StageChanges}, true, true, true},
		{"changes after failed fetch", []string{beadtype.StageChanges}, false, false, false},
		{"merge", []string{beadtype.StageMerge}, true, true, true},
		{"merge after failed fetch", []string{beadtype.StageMerge}, false, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := beadtype.Bead{Labels: tt.labels}
			observe, useGitHub := ObserveQueued(&b, tt.fetched)
			if observe != tt.observe || useGitHub != tt.useGitHub {
				t.Errorf("ObserveQueued = (%v, %v), want (%v, %v)", observe, useGitHub, tt.observe, tt.useGitHub)
			}
		})
	}
}

func TestWaitingPRStage(t *testing.T) {
	for _, tt := range []struct {
		stage string
		want  bool
	}{
		{"", false},
		{beadtype.StageImplement, false},
		{beadtype.StageCI, true},
		{beadtype.StageReview, true},
		{beadtype.StageChanges, true},
		{beadtype.StageMerge, true},
		{"stage:other", true},
	} {
		if got := WaitingPRStage(tt.stage); got != tt.want {
			t.Errorf("WaitingPRStage(%q) = %v, want %v", tt.stage, got, tt.want)
		}
	}
}

// readyBead is a ready Backlog bead that meets the bar, changed by edit.
func readyBead(edit func(*beadtype.Bead)) beadtype.Bead {
	b := beadtype.Bead{ID: "c-1", Type: "task", Status: "open", Labels: []string{beadtype.Ready, "size:s"},
		Description: "why", AcceptanceCriteria: "- [ ] it works", Design: "x.go. Out of scope: y."}
	if edit != nil {
		edit(&b)
	}
	return b
}

func TestQueueStage(t *testing.T) {
	for _, tt := range []struct {
		name  string
		b     beadtype.Bead
		stage string
		err   string
	}{
		{"ready", readyBead(nil), beadtype.StageImplement, ""},
		{"deferred and ready", readyBead(func(b *beadtype.Bead) { b.Status = "deferred" }), beadtype.StageImplement, ""},
		{"adopts a branch", readyBead(func(b *beadtype.Bead) { b.Labels = append(b.Labels, beadtype.AdoptLabel("feat/x")) }), beadtype.StageCI, ""},
		{"not ready", readyBead(func(b *beadtype.Bead) { b.Labels = []string{"size:s"} }), "", "not ready"},
		{"queued already", readyBead(func(b *beadtype.Bead) { b.Labels = append(b.Labels, beadtype.StageImplement) }), "", "already queued"},
		{"epic", readyBead(func(b *beadtype.Bead) { b.Type = "epic" }), "", "epic"},
		{"closed", readyBead(func(b *beadtype.Bead) { b.Status = "closed" }), "", "it is closed"},
		{"held", readyBead(func(b *beadtype.Bead) { b.Assignee = "run-1" }), "", "run-1 holds it"},
		{"waits for an answer", readyBead(func(b *beadtype.Bead) { b.Labels = append(b.Labels, beadtype.NeedsHuman) }), "", "answer"},
		{"being dropped", readyBead(func(b *beadtype.Bead) { b.Labels = append(b.Labels, beadtype.DropRequested) }), "", "dropped"},
		{"with the planner", readyBead(func(b *beadtype.Bead) { b.Labels = append(b.Labels, beadtype.Replan) }), "", "replanning"},
		{"criteria edited away", readyBead(func(b *beadtype.Bead) { b.AcceptanceCriteria = " " }), "", "no acceptance criteria"},
		{"scope edited away", readyBead(func(b *beadtype.Bead) { b.Design = "x.go" }), "", "out of scope"},
		{"no size", readyBead(func(b *beadtype.Bead) { b.Labels = []string{beadtype.Ready} }), "", "no size"},
		{"bug without steps", readyBead(func(b *beadtype.Bead) { b.Type = "bug" }), "", "Steps to Reproduce"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stage, err := QueueStage(&tt.b)
			if stage != tt.stage {
				t.Errorf("stage = %q, want %q", stage, tt.stage)
			}
			if (err == nil) != (tt.err == "") || err != nil && !strings.Contains(err.Error(), tt.err) {
				t.Errorf("err = %v, want one saying %q", err, tt.err)
			}
		})
	}
}

func TestReadyBeadIsNotUnplanned(t *testing.T) {
	if b := readyBead(nil); Unplanned(&b) {
		t.Error("a ready bead waits for the lead's Queue it, not for planning")
	}
}

func TestDecideQueue(t *testing.T) {
	add := func(labels ...string) func(*beadtype.Bead) {
		return func(b *beadtype.Bead) { b.Labels = append(b.Labels, labels...) }
	}
	shaped := func(edit func(*beadtype.Bead)) beadtype.Bead {
		return readyBead(func(b *beadtype.Bead) {
			b.Labels = append(b.Labels, Refined)
			if edit != nil {
				edit(b)
			}
		})
	}
	later := func(b *beadtype.Bead) {
		b.Status, b.Labels = beadtype.StatusDeferred, append(b.Labels, beadtype.SetAside)
	}
	raw := func(edit func(*beadtype.Bead)) beadtype.Bead {
		b := beadtype.Bead{ID: "c-2", Type: "task", Status: beadtype.StatusOpen}
		if edit != nil {
			edit(&b)
		}
		return b
	}
	asks := State{Planning: make([]contract.Question, 1)}
	request := append([]string{beadtype.SetAside, Refined, RefineSent}, beadtype.Settled()...)
	unready := append(slices.Clone(request), beadtype.Ready)
	for _, tt := range []struct {
		name    string
		b       beadtype.Bead
		s       State
		stage   string
		request []string // the labels a request clears; nil for none
		err     string
	}{
		{"shaped: queued now", shaped(nil), State{}, beadtype.StageImplement, nil, ""},
		{"shaped with a risk: queued now, allowed", shaped(add("risk:security")), State{}, beadtype.StageImplement, nil, ""},
		{"shaped, set aside: queued now", shaped(later), State{}, beadtype.StageImplement, nil, ""},
		{"adopts a branch, not shaped: queued now", readyBead(add(beadtype.AdoptLabel("feat/x"))), State{}, beadtype.StageCI, nil, ""},
		{"adopts a branch, criteria removed: refused", readyBead(func(b *beadtype.Bead) {
			b.Labels, b.AcceptanceCriteria = append(b.Labels, beadtype.AdoptLabel("feat/x")), ""
		}), State{}, "", nil, "no acceptance criteria"},
		{"ready, not shaped: request, still ready", readyBead(nil), State{}, "", request, ""},
		{"ready with a risk, not shaped: request", readyBead(add("risk:security")), State{}, "", request, ""},
		{"ready below the bar, not shaped: request", readyBead(func(b *beadtype.Bead) { b.Design = "x.go" }), State{}, "", unready, ""},
		{"not ready: request", raw(nil), State{}, "", unready, ""},
		{"not now: request", raw(later), State{}, "", unready, ""},
		{"deferred only: request", raw(func(b *beadtype.Bead) { b.Status = beadtype.StatusDeferred }), State{}, "", unready, ""},
		{"shaped below the bar in Later: request", shaped(func(b *beadtype.Bead) { later(b); b.Design = "x.go" }), State{}, "", unready, ""},
		{"shaped below the bar: refused", shaped(func(b *beadtype.Bead) { b.Design = "x.go" }), State{}, "", nil, "out of scope"},
		{"requested already", readyBead(add(QueueRequest)), State{}, "", nil, "queued it already"},
		{"requested, then deferred: request again", raw(func(b *beadtype.Bead) { b.Status, b.Labels = beadtype.StatusDeferred, []string{QueueRequest} }), State{}, "", unready, ""},
		{"requested, shaped with a risk: approve it", shaped(add(QueueRequest, "risk:security")), State{}, "", nil, "approve them"},
		{"requested, shaped with its risk approved: queued now", shaped(add(QueueRequest, "risk:security", "approved:security")), State{}, beadtype.StageImplement, nil, ""},
		{"requested, shaped: queued now", shaped(add(QueueRequest)), State{}, beadtype.StageImplement, nil, ""},
		{"queued already", readyBead(add(beadtype.StageImplement)), State{}, "", nil, "queued"},
		{"an epic", raw(func(b *beadtype.Bead) { b.Type = "epic" }), State{}, "", nil, "epic"},
		{"closed", raw(func(b *beadtype.Bead) { b.Status = beadtype.StatusClosed }), State{}, "", nil, "closed"},
		{"held", raw(func(b *beadtype.Bead) { b.Assignee = "run-1" }), State{}, "", nil, "run-1 holds it"},
		{"with the planner", raw(add(beadtype.Replan)), State{}, "", nil, "replanning"},
		{"waits for an answer", raw(add(beadtype.NeedsHuman)), State{}, "", nil, "answer"},
		{"being dropped", raw(add(beadtype.DropRequested)), State{}, "", nil, "dropped"},
		{"the planner's questions", raw(nil), asks, "", nil, "planner's questions"},
		{"a failed replan", raw(later), State{ReplanFailed: "no"}, "", nil, "replan failed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, err := DecideQueue(&tt.b, tt.s)
			if m.Stage != tt.stage {
				t.Errorf("stage = %q, want %q", m.Stage, tt.stage)
			}
			if m.Request != (tt.request != nil) {
				t.Errorf("request %v, want %v", m.Request, tt.request != nil)
			}
			if m.Request {
				in := LifecycleInput{Bead: tt.b, State: tt.s}
				u, err := Apply(in, LifecycleAction{Kind: MoveQueueRequest})
				if err != nil {
					t.Fatal(err)
				}
				next := replayLifecycle(in, u).Bead
				if next.Status != beadtype.StatusOpen || !next.Has(QueueRequest) || slices.ContainsFunc(tt.request, next.Has) {
					t.Errorf("after the request: %s %v, want open with queue-request and without %v", next.Status, next.Labels, tt.request)
				}
			}
			if (err == nil) != (tt.err == "") || err != nil && !strings.Contains(err.Error(), tt.err) {
				t.Errorf("err = %v, want one saying %q", err, tt.err)
			}
		})
	}
}

func TestDecideApprove(t *testing.T) {
	// risky is a shaped bead that names one risk the lead has not approved,
	// changed by edit.
	risky := func(edit func(*beadtype.Bead)) beadtype.Bead {
		return readyBead(func(b *beadtype.Bead) {
			b.Labels = append(b.Labels, Refined, "risk:security")
			if edit != nil {
				edit(b)
			}
		})
	}
	add := func(labels ...string) func(*beadtype.Bead) {
		return func(b *beadtype.Bead) { b.Labels = append(b.Labels, labels...) }
	}
	drop := func(labels ...string) func(*beadtype.Bead) {
		return func(b *beadtype.Bead) {
			b.Labels = slices.DeleteFunc(b.Labels, func(l string) bool { return slices.Contains(labels, l) })
		}
	}
	both := func(edits ...func(*beadtype.Bead)) func(*beadtype.Bead) {
		return func(b *beadtype.Bead) {
			for _, edit := range edits {
				edit(b)
			}
		}
	}
	belowBar := func(b *beadtype.Bead) { b.Design = "x.go" }
	const (
		unrefined = "has nothing to approve: refinement has not checked it yet; it shows in Needs you once it has"
		queued    = "has nothing to approve: it is queued already"
		unshaped  = "has nothing to approve: it is not ready, or it waits on someone"
		noRisk    = "has no risk left to approve"
		bar       = "cannot be approved: it no longer meets the bar: its design names nothing out of scope ('Out of scope: …')"
	)
	for _, tt := range []struct {
		name  string
		b     beadtype.Bead
		risks []string
		err   string
	}{
		{"eligible", risky(nil), []string{"security"}, ""},
		{"eligible: only the risks not yet approved", risky(add("risk:design", "approved:security")), []string{"design"}, ""},
		{"eligible: a covered risk is not the lead's", risky(add("risk:design", "covered:design")), []string{"security"}, ""},

		{"unrefined", risky(drop(Refined)), nil, unrefined},
		{"queued already", risky(add(beadtype.StageImplement)), nil, queued},
		{"unshaped: not ready", risky(drop(beadtype.Ready)), nil, unshaped},
		{"unshaped: set aside", risky(add(beadtype.SetAside)), nil, unshaped},
		{"blocked: waits for an answer", risky(add(beadtype.NeedsHuman)), nil, unshaped},
		{"blocked: held", risky(func(b *beadtype.Bead) { b.Assignee = "run-1" }), nil, unshaped},
		{"blocked: plan edit pending", risky(add(PlanEditPending)), nil, unshaped},
		{"no risk named", risky(drop("risk:security")), nil, noRisk},
		{"every risk approved", risky(add("approved:security")), nil, noRisk},
		{"every risk covered", risky(add("covered:security")), nil, noRisk},
		{"below the bar", risky(belowBar), nil, bar},

		{"unrefined before no risk", risky(drop(Refined, "risk:security")), nil, unrefined},
		{"unrefined before the bar", risky(both(drop(Refined), belowBar)), nil, unrefined},
		{"queued before unshaped", risky(both(drop(Refined), add(beadtype.StageImplement))), nil, queued},
		{"queued before no risk", risky(both(drop("risk:security"), add(beadtype.StageImplement))), nil, queued},
		{"queued before the bar", risky(both(add(beadtype.StageImplement), belowBar)), nil, queued},
		{"blocked and unrefined is unshaped", risky(both(drop(Refined), add(beadtype.NeedsHuman))), nil, unshaped},
		{"unshaped before no risk", risky(both(drop("risk:security"), add(beadtype.NeedsHuman))), nil, unshaped},
		{"unshaped before the bar", risky(both(add(beadtype.NeedsHuman), belowBar)), nil, unshaped},
		{"no risk before the bar", risky(both(drop("risk:security"), belowBar)), nil, noRisk},
	} {
		t.Run(tt.name, func(t *testing.T) {
			risks, err := DecideApprove(&tt.b)
			if !slices.Equal(risks, tt.risks) {
				t.Errorf("risks = %v, want %v", risks, tt.risks)
			}
			var got string
			if err != nil {
				got = err.Error()
			}
			if got != tt.err {
				t.Errorf("err = %q, want %q", got, tt.err)
			}
		})
	}
}
