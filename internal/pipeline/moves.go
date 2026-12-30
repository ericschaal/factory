package pipeline

import (
	"fmt"
	"slices"
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
)

// LifecycleState names the phase and the next actor. Closed is terminal.
// Later is always the deferred status, so bd's ready query also skips it;
// set-aside on top marks the lead's own Not now, which refinement leaves.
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
	// cleared are the labels a move takes off, on the bead or not.
	cleared []string
}

// change takes the labels remove off the bead and puts add on it.
func (in *LifecycleInput) change(remove []string, add ...string) {
	in.cleared = append(in.cleared, remove...)
	changeLifecycleLabels(&in.Bead, remove, add...)
}

// Lifecycle classifies a snapshot, returning a reason for illegal combinations.
func Lifecycle(in LifecycleInput) (LifecycleState, error) {
	b, s := in.Bead, in.State
	if err := validateLifecycleLabels(&b); err != nil {
		return "", err
	}
	stage := b.Stage()
	ready, refined := b.Has(beadtype.Ready), b.Has(Refined)
	replan, hold, drop := b.Has(beadtype.Replan), b.Has(beadtype.NeedsHuman), b.Has(beadtype.DropRequested)
	failed, questions := s.ReplanFailed != "", len(s.Planning) != 0
	pending := hasPending(&b, s)
	switch b.Status {
	case "":
		if ready || refined || stage != "" || pending {
			return illegalLifecycle("new beads carry no lifecycle markers")
		}
		return LifecycleNew, nil
	case beadtype.StatusClosed:
		if pending {
			return illegalLifecycle("closed beads carry no pending lifecycle markers")
		}
		return LifecycleClosed, nil
	case beadtype.StatusDeferred:
		// Refinement's writes before the table left a deferred bead its
		// queue request and sent one to the planner as it was, and a replan
		// that fails or asks leaves it deferred, so those are not refused.
		if hold || stage != "" {
			return illegalLifecycle("deferred beads are neither staged nor held")
		}
		if replan && refined {
			return illegalLifecycle("a replan cannot carry refinement's check")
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
		// Also with the planner: a replan asked for before the table kept
		// the bead's hold, which the lead may still answer.
		return LifecycleHeld, nil
	case replan && stage == "":
		// Also a blocked Backlog bead: a replan asked for before the table
		// kept its status.
		return LifecycleReplanning, nil
	case b.Status == beadtype.StatusBlocked:
		return LifecycleTakenOver, nil
	case stage != "":
		return LifecycleStaged, nil
	case replan:
		return LifecycleReplanning, nil
	case failed || questions:
		return LifecyclePlanning, nil
	case b.Status == beadtype.StatusDeferred:
		return LifecycleLater, nil
	case refined && ready:
		return LifecycleShaped, nil
	default:
		// Also refined without ready: a change that only takes ready off
		// keeps refinement's check.
		return LifecycleShaping, nil
	}
}

// pendingLabels are the labels of a bead that waits on someone: the planner,
// refinement, the lead or the dispatcher's drop.
var pendingLabels = []string{beadtype.Replan, RefineSent, QueueRequest, beadtype.NeedsHuman, beadtype.DropRequested, PlanEditPending}

func hasPending(b *beadtype.Bead, s State) bool {
	return slices.ContainsFunc(pendingLabels, b.Has) || s.pendingPlan()
}

func (s State) pendingPlan() bool {
	return s.ReplanFailed != "" || len(s.Planning) != 0 || s.PlanEdit != nil
}

// ClosedLeftovers clears pending work. A merge keeps its stage as history.
// For drops the stored reason identifies which labels to strip even after
// a restart. Only persist State when writeState is true, since a bead can
// have labels without ever having had dispatcher metadata.
func ClosedLeftovers(b *beadtype.Bead, s State) (u LifecycleUpdate, writeState, left bool) {
	if b.Status != beadtype.StatusClosed {
		return LifecycleUpdate{}, false, false
	}
	var remove []string
	writeState = s.pendingPlan()
	if ClosedAs(b.CloseReason) == ClosedDropped {
		remove = DropLabels(b)
		writeState = writeState || len(s.ObservedPaths) > 0
		s.ObservedPaths = nil
	} else if hasPending(b, s) {
		remove = slices.Clone(pendingLabels)
	}
	if len(remove) == 0 && !writeState {
		return LifecycleUpdate{}, false, false
	}
	s.Planning, s.ReplanFailed, s.PlanEdit = nil, "", nil
	return LifecycleUpdate{Status: beadtype.StatusClosed, Remove: remove, State: s}, writeState, true
}

func illegalLifecycle(reason string) (LifecycleState, error) {
	return "", fmt.Errorf("illegal lifecycle: %s", reason)
}

func validateLifecycleLabels(b *beadtype.Bead) error {
	if b.Has(beadtype.SetAside) && b.Status != beadtype.StatusDeferred {
		return fmt.Errorf("illegal lifecycle: set-aside requires deferred status")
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
	replan := b.Has(beadtype.Replan)
	failed, questions := s.ReplanFailed != "", len(s.Planning) != 0
	switch {
	case hold && b.Status != beadtype.StatusBlocked:
		return fmt.Errorf("illegal lifecycle: needs-human requires blocked status")
	case b.Status == beadtype.StatusInProgress && stage == "":
		return fmt.Errorf("illegal lifecycle: in-progress status requires a stage")
	case stage != "":
		// Refined, settled risks and refine-sent are not asked of a staged
		// bead: one that adopted a branch was never shaped, and beads queued
		// before the table carry the others; queueLifecycle asks them of a
		// bead as it enters.
		if ready || replan || b.Has(QueueRequest) || failed || questions {
			return fmt.Errorf("illegal lifecycle: a staged bead is outside planning and queueing")
		}
	case replan:
		// Ready and a hold are not refused: a replan the lead asked for
		// before the table kept them.
		if refined || failed {
			return fmt.Errorf("illegal lifecycle: a replan cannot carry refinement's check or a failure")
		}
	case failed || questions:
		// A hold is not refused: a held bead's replan may fail or ask.
		if refined && ready {
			return fmt.Errorf("illegal lifecycle: planning needs the lead before a shaped spec")
		}
	}
	return nil
}

// MoveKind identifies a bead lifecycle action.
type MoveKind string

const (
	MoveFile          MoveKind = "file"           // File a new bead.
	MoveChange        MoveKind = "change"         // Replace the planner's spec and readiness gate.
	MoveRefineShape   MoveKind = "refine-shape"   // Check a spec and mark it ready.
	MoveRefineSend    MoveKind = "refine-send"    // Send work to the planner from refinement.
	MoveRefineDefer   MoveKind = "refine-defer"   // Defer work in refinement.
	MoveRefineClose   MoveKind = "refine-close"   // Close an eligible factory-owned bead.
	MoveApprove       MoveKind = "approve"        // Approve the risks on the checked spec.
	MoveQueue         MoveKind = "queue"          // Give a checked, settled bead its initial stage.
	MoveLeadQueue     MoveKind = "lead-queue"     // The lead's Queue it: their yes to its risks, and its initial stage.
	MoveQueueRequest  MoveKind = "queue-request"  // Ask for queueing after refinement.
	MoveLater         MoveKind = "later"          // Set work aside for the lead.
	MoveReplanRequest MoveKind = "replan-request" // Send work to the planner on the lead's behalf.
	MoveReplanFail    MoveKind = "replan-fail"    // Return a failed replan to the lead.
	MoveReplanCancel  MoveKind = "replan-cancel"  // Take work back from the planner, set aside for the lead.
	MoveAnswer        MoveKind = "answer"         // Release a hold after the lead answers.
	MoveTakeOver      MoveKind = "take-over"      // Leave the stage blocked in the lead's hands.
	MoveAdvance       MoveKind = "advance"        // Change the stage of a bead in delivery.
	MoveEscalate      MoveKind = "escalate"       // Hold a delivery bead for the lead.
	MoveHandUp        MoveKind = "hand-up"        // Keep the stage and use the advanced models.
	MoveRelease       MoveKind = "release"        // Reopen a bead after a run ends.
	MoveReshape       MoveKind = "reshape"        // A run sends its stale spec back to Shaping.
	MoveUnready       MoveKind = "unready"        // Take a queued bead, nobody's yet, back to Shaping.
	MoveDropRequest   MoveKind = "drop-request"   // Ask the dispatcher to clean up and close.
)

// LifecycleAction carries the inputs specific to a move. Spec holds the
// proposed planning fields and labels. Planning carries the questions from a
// file or change. EligibleToClose is the refinement
// caller's ownership and dependency check. Planning fields in the result can
// be persisted with the caller's run record.
type LifecycleAction struct {
	Kind            MoveKind
	Spec            *beadtype.Bead
	Planning        []contract.Question
	Failure         string
	Grants          []string // Labels the lead grants by answering.
	From            string   // Expected current stage for an advance or hand-up.
	To              string   // Destination stage for an advance or an answer that redirects a staged bead.
	EligibleToClose bool
}

// LifecycleUpdate gives the resulting status, label delta and metadata.
// Remove names every label the move takes off, also one the bead did not
// carry when read: a write guarded on status and assignee alone then takes
// off what another writer put on since.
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
	MoveChange:        {[]LifecycleState{LifecycleShaping, LifecycleShaped, LifecycleLater, LifecyclePlanning, LifecycleReplanning}, changeLifecycle},
	MoveRefineShape:   {[]LifecycleState{LifecycleShaping, LifecycleLater}, shapeLifecycle},
	MoveRefineSend:    {[]LifecycleState{LifecycleShaping, LifecycleLater}, sendRefinement},
	MoveRefineDefer:   {[]LifecycleState{LifecycleShaping}, deferLifecycle},
	MoveRefineClose:   {[]LifecycleState{LifecycleShaping, LifecycleLater}, closeRefinement},
	MoveApprove:       {[]LifecycleState{LifecycleShaped}, approveLifecycle},
	MoveQueue:         {[]LifecycleState{LifecycleShaped, LifecycleLater}, queueLifecycle},
	MoveLeadQueue:     {[]LifecycleState{LifecycleShaping, LifecycleShaped, LifecycleLater}, queueLeadLifecycle},
	MoveQueueRequest:  {[]LifecycleState{LifecycleShaping, LifecycleLater}, requestLifecycleQueue},
	MoveLater:         {[]LifecycleState{LifecycleShaping, LifecycleShaped, LifecycleLater, LifecyclePlanning, LifecycleHeld, LifecycleTakenOver}, setAsideLifecycle},
	MoveReplanRequest: {[]LifecycleState{LifecycleShaping, LifecycleShaped, LifecycleLater, LifecyclePlanning, LifecycleHeld, LifecycleTakenOver}, requestLifecycleReplan},
	MoveReplanFail:    {[]LifecycleState{LifecycleReplanning, LifecycleHeld}, failLifecycleReplan},
	MoveReplanCancel:  {[]LifecycleState{LifecycleReplanning, LifecycleHeld}, cancelLifecycleReplan},
	MoveAnswer:        {[]LifecycleState{LifecycleHeld}, answerLifecycle},
	MoveTakeOver:      {[]LifecycleState{LifecycleHeld}, takeOverLifecycle},
	MoveAdvance:       {[]LifecycleState{LifecycleStaged}, advanceLifecycle},
	MoveEscalate:      {[]LifecycleState{LifecycleStaged}, escalateLifecycle},
	MoveHandUp:        {[]LifecycleState{LifecycleStaged}, handUpLifecycle},
	MoveRelease:       {[]LifecycleState{LifecycleStaged}, releaseLifecycle},
	MoveReshape:       {[]LifecycleState{LifecycleStaged}, reshapeLifecycle},
	MoveUnready:       {[]LifecycleState{LifecycleStaged}, unreadyLifecycle},
	MoveDropRequest:   {[]LifecycleState{LifecycleShaping, LifecycleShaped, LifecycleLater, LifecyclePlanning, LifecycleReplanning, LifecycleStaged, LifecycleHeld, LifecycleTakenOver, LifecycleDropping}, requestLifecycleDrop},
}

// lifecycleWayOuts are moves that can recover an illegal snapshot. An empty
// destination allows recovery without reconciling its markers. A run must be
// able to relinquish its claim or flag a conflict for the lead after a hand edit.
var lifecycleWayOuts = map[MoveKind]LifecycleState{
	MoveDropRequest: "",
	MoveEscalate:    "",
	MoveRelease:     "",
	MoveReshape:     LifecycleShaping,
	MoveUnready:     LifecycleShaping,
}

// DeliveryTransition is a guarded-write plan and its run record outcome.
type DeliveryTransition struct {
	LifecycleUpdate
	Outcome string
}

// ApplyDelivery plans the bead update and record outcome for a delivery decision.
func ApplyDelivery(in LifecycleInput, decision Action) (DeliveryTransition, error) {
	var move LifecycleAction
	var outcome string
	switch a := decision.(type) {
	case Move:
		move, outcome = LifecycleAction{Kind: MoveAdvance, From: a.From, To: a.To}, a.To
	case Escalate:
		move, outcome = LifecycleAction{Kind: MoveEscalate}, beadtype.NeedsHuman
	case HandUp:
		move, outcome = LifecycleAction{Kind: MoveHandUp, From: a.Stage}, a.Stage
	case Reshape:
		move, outcome = LifecycleAction{Kind: MoveReshape}, ColShaping
	default:
		return DeliveryTransition{}, fmt.Errorf("no delivery move for %T", a)
	}
	update, err := Apply(in, move)
	if err != nil {
		return DeliveryTransition{}, err
	}
	return DeliveryTransition{LifecycleUpdate: update, Outcome: outcome}, nil
}

// Apply returns the guarded lifecycle move's status and label delta. It is
// pure so callers can make the decision before attempting a guarded write.
func Apply(in LifecycleInput, action LifecycleAction) (LifecycleUpdate, error) {
	if (in.State.PlanEdit != nil || in.Bead.Has(PlanEditPending)) && action.Kind != MoveDropRequest {
		return LifecycleUpdate{}, errPlanEditPending
	}
	phase, illegal := Lifecycle(in)
	to, wayOut := lifecycleWayOuts[action.Kind]
	if illegal != nil && (!wayOut || in.Bead.Status == beadtype.StatusClosed || to == "" && in.Bead.Status == "") {
		return LifecycleUpdate{}, illegal
	}
	rule, ok := lifecycleRules[action.Kind]
	if !ok || illegal == nil && !slices.Contains(rule.from, phase) {
		return LifecycleUpdate{}, fmt.Errorf("cannot %s from %s", action.Kind, phase)
	}
	next := in
	next.Bead.Labels = slices.Clone(in.Bead.Labels)
	if err := rule.apply(&next, action); err != nil {
		return LifecycleUpdate{}, err
	}
	switch landed, err := Lifecycle(next); {
	case err != nil && (illegal == nil || to != ""):
		return LifecycleUpdate{}, fmt.Errorf("cannot %s: %w", action.Kind, err)
	case err == nil && to != "" && landed != to:
		return LifecycleUpdate{}, fmt.Errorf("cannot %s: it would be %s, not %s", action.Kind, landed, to)
	}
	out := LifecycleUpdate{Status: next.Bead.Status, State: next.State}
	for _, l := range next.Bead.Labels {
		if !in.Bead.Has(l) {
			out.Add = append(out.Add, l)
		}
	}
	for _, l := range next.cleared {
		if l != "" && !next.Bead.Has(l) && !slices.Contains(out.Remove, l) {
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

func changeLifecycle(in *LifecycleInput, a LifecycleAction) error {
	if a.Spec == nil {
		return fmt.Errorf("change requires a spec")
	}
	b := &in.Bead
	status, remove, _ := Change(b, a.Spec, a.Spec.Has(beadtype.Ready), a.Spec.Labels)
	if status != "" {
		b.Status = status
	}
	if !a.Spec.Has(beadtype.Ready) {
		remove = append(remove, Refined, RefineSent)
	}
	if SpecChanged(b, a.Spec) {
		in.State.WritePaths = nil
	}
	in.State.Planning, in.State.ReplanFailed = slices.Clone(a.Planning), ""
	return writeLifecycleSpec(in, a.Spec, remove)
}

func writeLifecycleSpec(in *LifecycleInput, spec *beadtype.Bead, remove []string) error {
	b := &in.Bead
	remove = append(remove, StaleLabels(b, spec.Labels)...)
	for _, label := range spec.Labels {
		if label == PlanEditPending || slices.Contains(lifecycleMarkers, label) && label != beadtype.Ready ||
			strings.HasPrefix(label, "stage:") || strings.HasPrefix(label, beadtype.ApprovedLabel("")) {
			return fmt.Errorf("spec cannot set %s", label)
		}
	}
	in.change(remove, spec.Labels...)
	b.Title, b.Description = spec.Title, spec.Description
	b.Design, b.AcceptanceCriteria = spec.Design, spec.AcceptanceCriteria
	return nil
}

// errSetAside refuses refinement a bead the lead set aside.
var errSetAside = fmt.Errorf("the lead set it aside")

func shapeLifecycle(in *LifecycleInput, a LifecycleAction) error {
	if in.Bead.Has(beadtype.SetAside) {
		return errSetAside
	}
	if a.Spec != nil {
		if err := writeLifecycleSpec(in, a.Spec, Respec(&in.Bead, a.Spec)); err != nil {
			return err
		}
	}
	in.Bead.Status = beadtype.StatusOpen
	in.change(nil, beadtype.Ready, Refined)
	return nil
}

func sendRefinement(in *LifecycleInput, a LifecycleAction) error {
	if in.Bead.Has(beadtype.SetAside) {
		return errSetAside
	}
	if err := requestLifecycleReplan(in, a); err != nil {
		return err
	}
	in.change(nil, RefineSent)
	return nil
}

var lifecycleMarkers = []string{
	beadtype.Ready, Refined, RefineSent, QueueRequest, beadtype.Replan,
	beadtype.SetAside, beadtype.NeedsHuman, beadtype.DropRequested,
}

func deferLifecycle(in *LifecycleInput, _ LifecycleAction) error {
	in.Bead.Status, in.State = beadtype.StatusDeferred, Later(in.State)
	in.change([]string{beadtype.Replan, RefineSent, QueueRequest})
	return nil
}

// setAsideLifecycle is the one encoding of the lead's Later: deferred, with
// set-aside on it.
//
// A Backlog bead that is held, or that the lead took over, is parked with
// its hold taken off; a staged or claimed one is not the lead's to park.
func setAsideLifecycle(in *LifecycleInput, _ LifecycleAction) error {
	if err := blockedBacklog(&in.Bead); err != nil {
		return err
	}
	in.Bead.Status, in.State = beadtype.StatusDeferred, Later(in.State)
	in.change(append(SetAsideRemoves(&in.Bead), beadtype.NeedsHuman), beadtype.SetAside)
	return nil
}

func cancelLifecycleReplan(in *LifecycleInput, a LifecycleAction) error {
	if !in.Bead.Has(beadtype.Replan) {
		return fmt.Errorf("it is not with the planner")
	}
	return setAsideLifecycle(in, a)
}

func closeRefinement(in *LifecycleInput, a LifecycleAction) error {
	if !a.EligibleToClose {
		return fmt.Errorf("refinement can only close eligible factory-owned beads")
	}
	if in.Bead.Has(beadtype.SetAside) {
		return errSetAside
	}
	in.Bead.Status, in.State = beadtype.StatusClosed, Later(in.State)
	in.change(append(slices.Clone(lifecycleMarkers), in.Bead.Stage()))
	return nil
}

func approveLifecycle(in *LifecycleInput, _ LifecycleAction) error {
	risks := beadtype.Unapproved(in.Bead.Labels)
	if len(risks) == 0 {
		return fmt.Errorf("no risk left to approve")
	}
	for _, risk := range risks {
		in.change(nil, beadtype.ApprovedLabel(risk))
	}
	return nil
}

func queueLifecycle(in *LifecycleInput, a LifecycleAction) error {
	if !in.Bead.Has(Refined) {
		return fmt.Errorf("refinement has not checked it")
	}
	if risks := beadtype.Unapproved(in.Bead.Labels); len(risks) != 0 {
		return fmt.Errorf("the lead has not approved its risks: %s", strings.Join(risks, ", "))
	}
	return stageLifecycle(in, a)
}

// queueLeadLifecycle is the lead's Queue it (DecideQueue's Stage): their yes
// stands for the approval of each risk the bead names, and for refinement's
// check of a bead that adopts a branch, which is never shaped.
func queueLeadLifecycle(in *LifecycleInput, a LifecycleAction) error {
	b := &in.Bead
	if !b.Has(Refined) && b.Adopts() == "" {
		return fmt.Errorf("refinement has not checked it")
	}
	for _, risk := range beadtype.Unapproved(b.Labels) {
		in.change(nil, beadtype.ApprovedLabel(risk))
	}
	return stageLifecycle(in, a)
}

func stageLifecycle(in *LifecycleInput, _ LifecycleAction) error {
	b := &in.Bead
	stage, err := QueueStage(b)
	if err != nil {
		return err
	}
	remove := []string{beadtype.Ready, RefineSent, QueueRequest, beadtype.SetAside}
	if branch := b.Adopts(); branch != "" {
		remove = append(remove, beadtype.AdoptLabel(branch))
	}
	b.Status = beadtype.StatusOpen
	in.State.LeadAnswers = []contract.LeadAnswer{}
	in.change(remove, stage)
	return nil
}

func requestLifecycleQueue(in *LifecycleInput, _ LifecycleAction) error {
	b := &in.Bead
	remove := append([]string{beadtype.SetAside, Refined, RefineSent}, beadtype.Settled()...)
	if _, err := QueueStage(b); err != nil {
		// Below the bar: it is no longer ready, so refinement shapes it whole.
		remove = append(remove, beadtype.Ready)
	}
	b.Status = beadtype.StatusOpen
	in.change(remove, QueueRequest)
	return nil
}

// blockedBacklog refuses a blocked bead that is not in the Backlog: one the
// lead took over at a stage, or a held one that is staged or claimed.
func blockedBacklog(b *beadtype.Bead) error {
	switch {
	case b.Status != beadtype.StatusBlocked:
		return nil
	case b.Stage() != "":
		return fmt.Errorf("it is queued or being built; only dropping it is left")
	case b.Assignee != "":
		return fmt.Errorf("%s holds it", b.Assignee)
	}
	return nil
}

func requestLifecycleReplan(in *LifecycleInput, _ LifecycleAction) error {
	if err := blockedBacklog(&in.Bead); err != nil {
		return err
	}
	in.Bead.Status = beadtype.StatusOpen
	in.State.ReplanFailed = ""
	in.change(append([]string{beadtype.Ready, Refined, RefineSent, beadtype.SetAside, beadtype.NeedsHuman}, beadtype.Settled()...), beadtype.Replan)
	return nil
}

func failLifecycleReplan(in *LifecycleInput, a LifecycleAction) error {
	if strings.TrimSpace(a.Failure) == "" {
		return fmt.Errorf("replan failure requires a reason")
	}
	if !in.Bead.Has(beadtype.Replan) {
		return fmt.Errorf("it is not with the planner")
	}
	in.State.ReplanFailed = a.Failure
	in.change([]string{beadtype.Replan})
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
	in.change(remove, add...)
	return nil
}

func takeOverLifecycle(in *LifecycleInput, _ LifecycleAction) error {
	in.change([]string{beadtype.NeedsHuman})
	return nil
}

func advanceLifecycle(in *LifecycleInput, a LifecycleAction) error {
	if a.From != in.Bead.Stage() || !beadtype.InPipeline(a.To) {
		return fmt.Errorf("cannot move from %s to %s at %s", a.From, a.To, in.Bead.Stage())
	}
	in.Bead.Status = beadtype.StatusOpen
	in.change([]string{a.From}, a.To)
	return nil
}

func escalateLifecycle(in *LifecycleInput, a LifecycleAction) error {
	if err := releaseLifecycle(in, a); err != nil {
		return err
	}
	in.Bead.Status = beadtype.StatusBlocked
	in.change(nil, beadtype.NeedsHuman)
	return nil
}

func handUpLifecycle(in *LifecycleInput, a LifecycleAction) error {
	if a.From != in.Bead.Stage() {
		return fmt.Errorf("cannot hand up from %s at %s", a.From, in.Bead.Stage())
	}
	in.Bead.Status = beadtype.StatusOpen
	in.change(nil, beadtype.TierAdvanced)
	return nil
}

func releaseLifecycle(in *LifecycleInput, _ LifecycleAction) error {
	switch in.Bead.Status {
	case beadtype.StatusOpen, beadtype.StatusInProgress:
		if Dispatchable(&in.Bead) {
			in.Bead.Status = beadtype.StatusOpen
			return nil
		}
	}
	return fmt.Errorf("cannot release %s at %s", in.Bead.Status, in.Bead.Stage())
}

// reshapeLifecycle takes the stage off, every one on an illegal snapshot,
// and with it refinement's check and the settled risks, so refinement
// shapes the spec again.
func reshapeLifecycle(in *LifecycleInput, _ LifecycleAction) error {
	var remove []string
	for _, l := range in.Bead.Labels {
		if strings.HasPrefix(l, "stage:") {
			remove = append(remove, l)
		}
	}
	if len(remove) == 0 {
		return fmt.Errorf("it has no stage")
	}
	in.Bead.Status = beadtype.StatusOpen
	in.change(append(remove, append([]string{Refined}, beadtype.Settled()...)...))
	return nil
}

// unreadyLifecycle is reshapeLifecycle for a bead still waiting in the
// queue: one a run or person holds, or that has gone past the queue, is left.
func unreadyLifecycle(in *LifecycleInput, a LifecycleAction) error {
	b := &in.Bead
	switch {
	case b.Assignee != "":
		return fmt.Errorf("%s holds it", b.Assignee)
	case b.Stage() != beadtype.StageImplement || b.Status != beadtype.StatusOpen:
		return fmt.Errorf("it is past the queue")
	}
	return reshapeLifecycle(in, a)
}

func requestLifecycleDrop(in *LifecycleInput, _ LifecycleAction) error {
	in.change(nil, beadtype.DropRequested)
	return nil
}

// LegacyLater says whether bead b, with state s, carries the Later encoding
// taking a bead back from the planner used to write, set-aside without the
// deferred status, and the update that rewrites it to the one encoding
// (setAsideLifecycle). The planner's questions it was taken back with go, as
// Not now takes them, and so does the failure of a replan that was running
// when it was taken back, and the hold of a bead taken back while it waited
// for the lead's answer. A bead that is somewhere else by now (staged, held
// by someone or closed) only loses the label, so it stays where it is.
// writeState says whether the update changes the stored state, as
// ClosedLeftovers says it.
func LegacyLater(b *beadtype.Bead, s State) (u LifecycleUpdate, writeState, old bool) {
	if !b.Has(beadtype.SetAside) || b.Status == beadtype.StatusDeferred {
		return LifecycleUpdate{}, false, false
	}
	// Blocked: taken back from a replan asked for on a bead that was blocked,
	// which kept its status and its hold.
	backlog := b.Status == beadtype.StatusOpen || b.Status == beadtype.StatusBlocked
	if !backlog || b.Stage() != "" || b.Assignee != "" {
		return LifecycleUpdate{Status: b.Status, Remove: []string{beadtype.SetAside}, State: s}, false, true
	}
	// The fields Later changes.
	writeState = s.V != StateVersion || s.Planning != nil || s.Answer != "" || s.ReplanFailed != "" || s.PlanRounds != 0
	return LifecycleUpdate{Status: beadtype.StatusDeferred, Remove: append(SetAsideRemoves(b), beadtype.NeedsHuman), State: Later(s)}, writeState, true
}
