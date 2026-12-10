package pipeline

import (
	"fmt"
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
)

// LifecycleState names the phase and the next actor. Closed is terminal.
// Later uses the deferred status alone so bd's ready query also skips it.
type LifecycleState string

const (
	LifecycleNew        LifecycleState = "new"        // Awaiting filing.
	LifecycleShaping    LifecycleState = "shaping"    // Awaiting refinement, possibly with a queue request.
	LifecycleShaped     LifecycleState = "shaped"     // Checked and awaiting approval or queueing.
	LifecycleLater      LifecycleState = "later"      // Deferred until selected again.
	LifecycleReplanning LifecycleState = "replanning" // With the planner.
	LifecyclePlanning   LifecycleState = "planning"   // The lead can answer questions or retry a failed plan.
	LifecycleStaged     LifecycleState = "staged"     // In the delivery pipeline.
	LifecycleTakenOver  LifecycleState = "taken-over" // Blocked while the lead owns the work.
	LifecycleHeld       LifecycleState = "held"       // Blocked until the lead answers.
	LifecycleDropping   LifecycleState = "dropping"   // Drop requested, awaiting cleanup.
	LifecycleClosed     LifecycleState = "closed"     // Finished or discarded.
)

// LifecycleInput is the bead and its dispatcher metadata before a move.
type LifecycleInput struct {
	Bead  beadtype.Bead
	State State
}

// Lifecycle classifies a snapshot, returning a reason for illegal combinations.
func Lifecycle(in LifecycleInput) (LifecycleState, error) {
	b, s := in.Bead, in.State
	if err := validateLifecycleLabels(&b); err != nil {
		return "", err
	}
	stage := b.Stage()
	ready, refined := b.Has(beadtype.Ready), b.Has(Refined)
	replan, sent := b.Has(beadtype.Replan), b.Has(RefineSent)
	queue, hold, drop := b.Has(QueueRequest), b.Has(beadtype.NeedsHuman), b.Has(beadtype.DropRequested)
	failed, questions := s.ReplanFailed != "", len(s.Planning) != 0
	switch b.Status {
	case "", beadtype.StatusClosed:
		if ready || refined || replan || sent || queue || hold || drop || stage != "" || failed || questions {
			return illegalLifecycle("new and closed beads carry no active lifecycle markers")
		}
		if b.Status == "" {
			return LifecycleNew, nil
		}
		return LifecycleClosed, nil
	case beadtype.StatusDeferred:
		if replan || sent || queue || hold || stage != "" || failed || questions {
			return illegalLifecycle("deferred beads carry no active work")
		}
	case beadtype.StatusOpen, beadtype.StatusBlocked, beadtype.StatusInProgress:
		if err := validateActiveLifecycle(&b, s); err != nil {
			return "", err
		}
	default:
		return illegalLifecycle("unknown status " + b.Status)
	}

	switch {
	case drop:
		return LifecycleDropping, nil
	case hold:
		return LifecycleHeld, nil
	case b.Status == beadtype.StatusBlocked:
		return LifecycleTakenOver, nil
	case stage != "":
		return LifecycleStaged, nil
	case b.Status == beadtype.StatusDeferred:
		return LifecycleLater, nil
	case replan:
		return LifecycleReplanning, nil
	case failed || questions:
		return LifecyclePlanning, nil
	case refined:
		return LifecycleShaped, nil
	default:
		return LifecycleShaping, nil
	}
}

func illegalLifecycle(reason string) (LifecycleState, error) {
	return "", fmt.Errorf("illegal lifecycle: %s", reason)
}

func validateLifecycleLabels(b *beadtype.Bead) error {
	if b.Has(beadtype.SetAside) {
		return fmt.Errorf("illegal lifecycle: Later uses deferred status")
	}
	stages := 0
	for _, label := range b.Labels {
		if strings.HasPrefix(label, "stage:") {
			stages++
		}
	}
	stage := b.Stage()
	if stages > 1 || stage != "" && !beadtype.InPipeline(stage) {
		return fmt.Errorf("illegal lifecycle: expected at most one known stage")
	}
	for _, risk := range beadtype.Risks {
		if !b.Has(beadtype.RiskLabel(risk.Name)) &&
			(b.Has(beadtype.ApprovedLabel(risk.Name)) || b.Has(beadtype.CoveredLabel(risk.Name))) {
			return fmt.Errorf("illegal lifecycle: risk settlement without its risk: %s", risk.Name)
		}
	}
	return nil
}

func validateActiveLifecycle(b *beadtype.Bead, s State) error {
	stage, hold := b.Stage(), b.Has(beadtype.NeedsHuman)
	ready, refined := b.Has(beadtype.Ready), b.Has(Refined)
	replan, sent := b.Has(beadtype.Replan), b.Has(RefineSent)
	failed, questions := s.ReplanFailed != "", len(s.Planning) != 0
	switch {
	case hold && b.Status != beadtype.StatusBlocked:
		return fmt.Errorf("illegal lifecycle: needs-human requires blocked status")
	case b.Status == beadtype.StatusBlocked && !hold && stage == "":
		return fmt.Errorf("illegal lifecycle: blocked without needs-human requires a stage")
	case b.Status == beadtype.StatusInProgress && stage == "":
		return fmt.Errorf("illegal lifecycle: in-progress status requires a stage")
	case stage != "":
		if !refined || len(beadtype.Unapproved(b.Labels)) != 0 || ready || replan || b.Has(QueueRequest) || sent || failed || questions {
			return fmt.Errorf("illegal lifecycle: a stage requires a refined, settled bead outside planning and queueing")
		}
	case replan:
		if refined || ready || hold || failed {
			return fmt.Errorf("illegal lifecycle: a replan cannot carry readiness, a hold or a failure")
		}
	case failed || questions:
		if refined || ready || hold {
			return fmt.Errorf("illegal lifecycle: planning needs the lead before readiness or a hold")
		}
	case (refined || sent) && !ready:
		return fmt.Errorf("illegal lifecycle: refined or previously sent beads outside planning must be ready")
	}
	return nil
}

// MoveKind identifies an action at the backlog or lead boundary.
type MoveKind string

const (
	MoveFile          MoveKind = "file"           // File a new bead.
	MoveGroom         MoveKind = "groom"          // Replace the planner's spec and readiness gate.
	MoveRefineShape   MoveKind = "refine-shape"   // Check a spec and mark it ready.
	MoveRefineSend    MoveKind = "refine-send"    // Send work to the planner from refinement.
	MoveRefineDefer   MoveKind = "refine-defer"   // Defer work in refinement.
	MoveRefineClose   MoveKind = "refine-close"   // Close an eligible factory-owned bead.
	MoveApprove       MoveKind = "approve"        // Approve the risks on the checked spec.
	MoveQueue         MoveKind = "queue"          // Give a checked, settled bead its initial stage.
	MoveQueueRequest  MoveKind = "queue-request"  // Ask for queueing after refinement.
	MoveLater         MoveKind = "later"          // Set work aside.
	MoveReplanRequest MoveKind = "replan-request" // Send work to the planner on the lead's behalf.
	MoveReplanFail    MoveKind = "replan-fail"    // Return a failed replan to the lead.
	MoveReplanCancel  MoveKind = "replan-cancel"  // Take work back from the planner into Later.
	MoveAnswer        MoveKind = "answer"         // Release a hold after the lead answers.
	MoveTakeOver      MoveKind = "take-over"      // Leave the stage blocked in the lead's hands.
	MoveRelease       MoveKind = "release"        // Return a stage the lead took over to the pipeline.
	MoveHold          MoveKind = "hold"           // Block work until the lead answers.
	MoveDropRequest   MoveKind = "drop-request"   // Ask the dispatcher to clean up and close.
	MoveDrop          MoveKind = "drop"           // Close after cleanup.
)

// LifecycleAction carries the inputs specific to a move. Spec holds the
// proposed planning fields and labels. Planning carries the questions from a
// file or groom. EligibleToClose is the refinement
// caller's ownership and dependency check. Drop callers release claims and
// finish external cleanup before applying the close. Planning fields in the result can
// be persisted with the caller's run record.
type LifecycleAction struct {
	Kind            MoveKind
	Spec            *beadtype.Bead
	Planning        []contract.Question
	Failure         string
	Grants          []string // Labels the lead grants by answering.
	To              string   // Destination stage, if the answer redirects a staged bead.
	EligibleToClose bool
}

// LifecycleUpdate gives the resulting status, label delta and metadata.
type LifecycleUpdate struct {
	Status      string
	Add, Remove []string
	State       State
}

type lifecycleRule struct {
	from  []LifecycleState
	apply func(*LifecycleInput, LifecycleAction) error
}

var lifecycleRules = map[MoveKind]lifecycleRule{
	MoveFile:          {[]LifecycleState{LifecycleNew}, fileLifecycle},
	MoveGroom:         {[]LifecycleState{LifecycleShaping, LifecycleShaped, LifecycleLater, LifecycleReplanning}, groomLifecycle},
	MoveRefineShape:   {[]LifecycleState{LifecycleShaping, LifecycleLater}, shapeLifecycle},
	MoveRefineSend:    {[]LifecycleState{LifecycleShaping, LifecycleLater}, sendRefinement},
	MoveRefineDefer:   {[]LifecycleState{LifecycleShaping}, deferLifecycle},
	MoveRefineClose:   {[]LifecycleState{LifecycleShaping, LifecycleLater}, closeRefinement},
	MoveApprove:       {[]LifecycleState{LifecycleShaped}, approveLifecycle},
	MoveQueue:         {[]LifecycleState{LifecycleShaped, LifecycleLater}, queueLifecycle},
	MoveQueueRequest:  {[]LifecycleState{LifecycleShaping, LifecycleLater}, requestLifecycleQueue},
	MoveLater:         {[]LifecycleState{LifecycleShaping, LifecycleShaped, LifecyclePlanning}, deferLifecycle},
	MoveReplanRequest: {[]LifecycleState{LifecycleShaping, LifecycleShaped, LifecycleLater, LifecyclePlanning}, requestLifecycleReplan},
	MoveReplanFail:    {[]LifecycleState{LifecycleReplanning}, failLifecycleReplan},
	MoveReplanCancel:  {[]LifecycleState{LifecycleReplanning}, deferLifecycle},
	MoveAnswer:        {[]LifecycleState{LifecycleHeld}, answerLifecycle},
	MoveTakeOver:      {[]LifecycleState{LifecycleHeld}, takeOverLifecycle},
	MoveRelease:       {[]LifecycleState{LifecycleTakenOver}, releaseLifecycle},
	MoveHold:          {[]LifecycleState{LifecycleShaping, LifecycleShaped, LifecycleStaged}, holdLifecycle},
	MoveDropRequest:   {[]LifecycleState{LifecycleShaping, LifecycleShaped, LifecycleLater, LifecyclePlanning, LifecycleReplanning, LifecycleStaged, LifecycleHeld, LifecycleTakenOver}, requestLifecycleDrop},
	MoveDrop:          {[]LifecycleState{LifecycleDropping}, closeLifecycle},
}

// Apply returns the guarded lifecycle move's status and label delta. It is
// pure so callers can make the decision before attempting a guarded write.
func Apply(in LifecycleInput, action LifecycleAction) (LifecycleUpdate, error) {
	phase, err := Lifecycle(in)
	if err != nil {
		return LifecycleUpdate{}, err
	}
	rule, ok := lifecycleRules[action.Kind]
	if !ok || !slices.Contains(rule.from, phase) {
		return LifecycleUpdate{}, fmt.Errorf("cannot %s from %s", action.Kind, phase)
	}
	next := in
	next.Bead.Labels = slices.Clone(in.Bead.Labels)
	if err := rule.apply(&next, action); err != nil {
		return LifecycleUpdate{}, err
	}
	if _, err := Lifecycle(next); err != nil {
		return LifecycleUpdate{}, fmt.Errorf("cannot %s: %w", action.Kind, err)
	}
	out := LifecycleUpdate{Status: next.Bead.Status, State: next.State}
	for _, l := range next.Bead.Labels {
		if !in.Bead.Has(l) {
			out.Add = append(out.Add, l)
		}
	}
	for _, l := range in.Bead.Labels {
		if !next.Bead.Has(l) {
			out.Remove = append(out.Remove, l)
		}
	}
	return out, nil
}

func changeLifecycleLabels(b *beadtype.Bead, remove []string, add ...string) {
	b.Labels = slices.DeleteFunc(b.Labels, func(l string) bool { return slices.Contains(remove, l) })
	for _, l := range add {
		if !b.Has(l) {
			b.Labels = append(b.Labels, l)
		}
	}
}

func fileLifecycle(in *LifecycleInput, a LifecycleAction) error {
	in.Bead.Status = beadtype.StatusOpen
	in.State.Planning = slices.Clone(a.Planning)
	if a.Spec == nil {
		return nil
	}
	if a.Spec.Status == beadtype.StatusDeferred {
		in.Bead.Status = beadtype.StatusDeferred
	}
	return writeLifecycleSpec(in, a.Spec, nil)
}

func groomLifecycle(in *LifecycleInput, a LifecycleAction) error {
	if a.Spec == nil {
		return fmt.Errorf("groom requires a spec")
	}
	b := &in.Bead
	status, remove, _ := Groom(b, a.Spec, a.Spec.Has(beadtype.Ready), a.Spec.Labels)
	if status != "" {
		b.Status = status
	}
	if !a.Spec.Has(beadtype.Ready) {
		remove = append(remove, Refined, RefineSent)
	}
	in.State.Planning, in.State.ReplanFailed = slices.Clone(a.Planning), ""
	return writeLifecycleSpec(in, a.Spec, remove)
}

func writeLifecycleSpec(in *LifecycleInput, spec *beadtype.Bead, remove []string) error {
	b := &in.Bead
	remove = append(remove, StaleLabels(b, spec.Labels)...)
	for _, label := range spec.Labels {
		if slices.Contains(lifecycleMarkers, label) && label != beadtype.Ready ||
			strings.HasPrefix(label, "stage:") || strings.HasPrefix(label, beadtype.ApprovedLabel("")) {
			return fmt.Errorf("spec cannot set %s", label)
		}
	}
	changeLifecycleLabels(b, remove, spec.Labels...)
	b.Title, b.Description = spec.Title, spec.Description
	b.Design, b.AcceptanceCriteria = spec.Design, spec.AcceptanceCriteria
	return nil
}

func shapeLifecycle(in *LifecycleInput, a LifecycleAction) error {
	if a.Spec != nil {
		if err := writeLifecycleSpec(in, a.Spec, Respec(&in.Bead, a.Spec)); err != nil {
			return err
		}
	}
	in.Bead.Status = beadtype.StatusOpen
	changeLifecycleLabels(&in.Bead, nil, beadtype.Ready, Refined)
	return nil
}

func sendRefinement(in *LifecycleInput, a LifecycleAction) error {
	if err := requestLifecycleReplan(in, a); err != nil {
		return err
	}
	changeLifecycleLabels(&in.Bead, nil, RefineSent)
	return nil
}

var lifecycleMarkers = []string{
	beadtype.Ready, Refined, RefineSent, QueueRequest, beadtype.Replan,
	beadtype.SetAside, beadtype.NeedsHuman, beadtype.DropRequested,
}

func deferLifecycle(in *LifecycleInput, _ LifecycleAction) error {
	in.Bead.Status, in.State = beadtype.StatusDeferred, Later(in.State)
	changeLifecycleLabels(&in.Bead, []string{beadtype.Replan, RefineSent, QueueRequest, beadtype.SetAside})
	return nil
}

func closeRefinement(in *LifecycleInput, a LifecycleAction) error {
	if !a.EligibleToClose {
		return fmt.Errorf("refinement can only close eligible factory-owned beads")
	}
	return closeLifecycle(in, a)
}

func approveLifecycle(in *LifecycleInput, _ LifecycleAction) error {
	risks := beadtype.Unapproved(in.Bead.Labels)
	if len(risks) == 0 {
		return fmt.Errorf("no risk left to approve")
	}
	for _, risk := range risks {
		changeLifecycleLabels(&in.Bead, nil, beadtype.ApprovedLabel(risk))
	}
	return nil
}

func queueLifecycle(in *LifecycleInput, _ LifecycleAction) error {
	b := &in.Bead
	stage, err := QueueStage(b)
	if err != nil {
		return err
	}
	remove := []string{beadtype.Ready, RefineSent, QueueRequest}
	if branch := b.Adopts(); branch != "" {
		remove = append(remove, beadtype.AdoptLabel(branch))
	}
	b.Status = beadtype.StatusOpen
	changeLifecycleLabels(b, remove, stage)
	return nil
}

func requestLifecycleQueue(in *LifecycleInput, _ LifecycleAction) error {
	in.Bead.Status = beadtype.StatusOpen
	changeLifecycleLabels(&in.Bead, append([]string{Refined, RefineSent}, beadtype.Settled()...), QueueRequest)
	return nil
}

func requestLifecycleReplan(in *LifecycleInput, _ LifecycleAction) error {
	in.Bead.Status = beadtype.StatusOpen
	in.State.ReplanFailed = ""
	changeLifecycleLabels(&in.Bead, append([]string{beadtype.Ready, Refined, RefineSent}, beadtype.Settled()...), beadtype.Replan)
	return nil
}

func failLifecycleReplan(in *LifecycleInput, a LifecycleAction) error {
	if strings.TrimSpace(a.Failure) == "" {
		return fmt.Errorf("replan failure requires a reason")
	}
	in.State.ReplanFailed = a.Failure
	changeLifecycleLabels(&in.Bead, []string{beadtype.Replan})
	return nil
}

func answerLifecycle(in *LifecycleInput, a LifecycleAction) error {
	b := &in.Bead
	remove := []string{beadtype.NeedsHuman}
	add := slices.Clone(a.Grants)
	if stage := b.Stage(); stage != "" {
		if a.To != "" && a.To != stage {
			remove = append(remove, stage)
			add = append(add, a.To)
		}
		// A choice granting a risk is the lead's approval of that risk.
		for _, risk := range beadtype.RiskNames(a.Grants) {
			add = append(add, beadtype.ApprovedLabel(risk))
		}
	}
	b.Status = beadtype.StatusOpen
	changeLifecycleLabels(b, remove, add...)
	return nil
}

func takeOverLifecycle(in *LifecycleInput, _ LifecycleAction) error {
	if in.Bead.Stage() == "" {
		return fmt.Errorf("taking over requires a stage to return to")
	}
	changeLifecycleLabels(&in.Bead, []string{beadtype.NeedsHuman})
	return nil
}

func releaseLifecycle(in *LifecycleInput, _ LifecycleAction) error {
	in.Bead.Status = beadtype.StatusOpen
	return nil
}

func holdLifecycle(in *LifecycleInput, _ LifecycleAction) error {
	in.Bead.Status = beadtype.StatusBlocked
	changeLifecycleLabels(&in.Bead, nil, beadtype.NeedsHuman)
	return nil
}

func requestLifecycleDrop(in *LifecycleInput, _ LifecycleAction) error {
	changeLifecycleLabels(&in.Bead, nil, beadtype.DropRequested)
	return nil
}

func closeLifecycle(in *LifecycleInput, _ LifecycleAction) error {
	in.Bead.Status, in.State = beadtype.StatusClosed, Later(in.State)
	remove := append(slices.Clone(lifecycleMarkers), in.Bead.Stage())
	changeLifecycleLabels(&in.Bead, remove)
	return nil
}
