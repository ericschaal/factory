package dispatch

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/filelock"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
	"github.com/ericschaal/factory/internal/schema"
)

// The product owner's beads go through one door: a contract.Plan, checked
// whole against the beads that exist, then filed or changed into the Backlog
// here. Filing never queues: a ready bead waits in the Backlog until it
// joins the queue or the lead queues it (Queue), which is the one yes that puts work in the
// pipeline.

// PlanSchema is the JSON Schema of a plan.
var PlanSchema = schema.For[contract.Plan]()

// CheckPlan decodes a plan against its schema and holds it against the
// repo's beads.
func CheckPlan(ctx context.Context, r *Repo, raw []byte) (contract.Plan, error) {
	p, err := schema.Decode[contract.Plan](raw)
	if err != nil {
		return p, err
	}
	return p, checkPlan(ctx, r, p, "")
}

const planItemMetadata = "factory.plan-item"

func newPlanItem(b contract.PlannedBead) bool { return b.ID == "" }

func planFingerprint(p contract.Plan) (string, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return "", fmt.Errorf("fingerprint the plan: %w", err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw)), nil
}

func filedPlanItems(all []beads.Bead, fingerprint string) (map[string]string, error) {
	prefix := fingerprint + ":"
	ids := map[string]string{}
	for _, b := range all {
		key, ok := strings.CutPrefix(metadataString(b, planItemMetadata), prefix)
		if !ok {
			continue
		}
		if id, duplicate := ids[key]; duplicate {
			return nil, fmt.Errorf("plan item %q already maps to both %s and %s", key, id, b.ID)
		}
		ids[key] = b.ID
	}
	return ids, nil
}

// checkPlan holds plan p against the repo's beads. replanning is the bead
// the dispatcher's planner is replanning, which only that plan may change.
func checkPlan(ctx context.Context, r *Repo, p contract.Plan, replanning string) error {
	all, err := r.BD.List(ctx, beads.StatusAll, "")
	if err != nil {
		return err
	}
	replayed := map[string]bool{}
	if slices.ContainsFunc(p.Beads, newPlanItem) {
		fingerprint, err := planFingerprint(p)
		if err != nil {
			return err
		}
		ids, err := filedPlanItems(all, fingerprint)
		if err != nil {
			return err
		}
		for _, pb := range p.Beads {
			if newPlanItem(pb) && ids[pb.Key] != "" {
				replayed[planTitle(pb.Title)] = true
			}
		}
	}
	byID, byTitle := map[string]contract.Existing{}, map[string]contract.Existing{}
	for _, b := range all {
		e := contract.Existing{ID: b.ID, Title: b.Title, Status: b.Status, Stage: b.Stage(), Type: b.Type, Assignee: b.Assignee,
			Parent: b.Parent, Replanning: b.Has(beads.Replan) && b.ID != replanning}
		byID[b.ID] = e
		key := planTitle(b.Title)
		if b.Status != beads.StatusClosed && !replayed[key] {
			byTitle[key] = e
		}
	}
	brief, err := LoadBrief(ctx, r)
	if err != nil {
		return err
	}
	return errors.Join(p.Check(byID, byTitle), p.CheckCovered(brief))
}

func planTitle(title string) string { return strings.ToLower(strings.TrimSpace(title)) }

// ApplyPlan files and changes a checked plan's beads into the Backlog,
// parents and deps first, writes a run record on each, and returns a table
// of what it did with any lint warnings. model and session say who planned
// ("interactive" when a person drove the session).
func ApplyPlan(ctx context.Context, r *Repo, p contract.Plan, model, session string) (string, error) {
	a := planApply{r: r, plan: p, run: newID(runrec.RunPrefix+"plan-", time.Now()), model: model, session: session, ids: map[string]string{}}
	if slices.ContainsFunc(p.Beads, newPlanItem) {
		// Serialize create/resume across processes. Existing spec edits use
		// the separate backlog lock while applying each change.
		lock, err := filelock.TryLock(filepath.Join(runsDir(r), "apply-plan.lock"))
		if err != nil {
			return "", fmt.Errorf("lock plan creation: %w", err)
		}
		defer lock.Close()
		if err := a.resume(ctx); err != nil {
			return "", err
		}
	}
	var b strings.Builder
	tw := tabwriter.NewWriter(&b, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "id\ttitle\tsize\tpriority\tready\trisks")
	var warnings []string
	var applyErr error
	for _, pb := range p.Order() {
		spec := a.spec(pb)
		id, warns, err := a.apply(ctx, pb, spec)
		if err != nil {
			applyErr = err
			break
		}
		warnings = append(warnings, warns...)
		ready := "no"
		if pb.Ready {
			ready = "yes"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\t%s\n", id, pb.Title, pb.Size, pb.Priority, ready, riskList(spec.Labels))
	}
	tw.Flush()
	if applyErr == nil {
		warnings = append(warnings, p.Lint()...)
	}
	if len(warnings) > 0 {
		b.WriteString("\nlint:\n" + strings.Join(warnings, "\n") + "\n")
	}
	return b.String(), applyErr
}

// planApply is one ApplyPlan: the plan, who planned it, and the ids its
// beads have taken so far.
type planApply struct {
	r              *Repo
	plan           contract.Plan
	run            string
	fingerprint    string // identical plan submissions share filed item identities
	model, session string
	ids            map[string]string // plan key → bead id
}

func (a *planApply) resume(ctx context.Context) error {
	fingerprint, err := planFingerprint(a.plan)
	if err != nil {
		return err
	}
	all, err := a.r.BD.List(ctx, beads.StatusAll, "")
	if err != nil {
		return fmt.Errorf("recover filed plan items: %w", err)
	}
	a.fingerprint = fingerprint
	a.ids, err = filedPlanItems(all, fingerprint)
	if err != nil {
		return err
	}
	openTitles := map[string]string{}
	for _, b := range all {
		if b.Status != beads.StatusClosed {
			openTitles[planTitle(b.Title)] = b.ID
		}
	}
	for _, pb := range a.plan.Beads {
		if existing := openTitles[planTitle(pb.Title)]; newPlanItem(pb) && a.ids[pb.Key] == "" && existing != "" {
			return fmt.Errorf("%q is already filed as %s; change it (set id) instead of filing it again", pb.Title, existing)
		}
	}
	return nil
}

// ref is the bead id of plan key s, or s itself when it is no key applied
// yet: an existing bead's id.
func (a *planApply) ref(s string) string {
	if id, ok := a.ids[s]; ok {
		return id
	}
	return s
}

// spec is what bd stores for pb, its parent and deps by bead id.
func (a *planApply) spec(pb contract.PlannedBead) beads.Spec {
	spec := beads.Spec{Title: pb.Title, Type: pb.Type, Priority: pb.Priority, Description: pb.Body(),
		Acceptance: pb.Acceptance(), Design: pb.Design, Labels: pb.Labels(), Parent: a.ref(pb.Parent)}
	for _, d := range pb.Deps {
		spec.Deps = append(spec.Deps, a.ref(d))
	}
	return spec
}

func (a *planApply) apply(ctx context.Context, pb contract.PlannedBead, spec beads.Spec) (string, []string, error) {
	if id := a.ids[pb.Key]; newPlanItem(pb) && id != "" {
		return id, []string{id + " was filed on an earlier attempt"}, nil
	}
	r := a.r
	branch := "" // the branch this bead adopts when queued
	if a.plan.Adopt != nil && a.plan.Adopt.Key == pb.Key {
		branch = a.plan.Adopt.Branch
	}
	next := &beads.Bead{Title: spec.Title, Description: spec.Description, Design: spec.Design, AcceptanceCriteria: spec.Acceptance,
		Labels: append(slices.Clone(spec.Labels), pb.Gate(branch)...)}
	move := pipeline.LifecycleAction{Kind: pipeline.MoveFile, Spec: next, Planning: pb.Questions}
	now := time.Now()
	w := runrec.Write{Run: a.run, Skill: runrec.SkillPlan, Mode: "plan", Model: a.model, Session: a.session,
		Started: now, Ended: now, Outcome: "backlog", Handoff: strings.TrimSpace(a.plan.Notes), Planning: pb.Questions,
		Covered: contract.Recorded(pb.Goal, pb.Covered)}
	id, warnings, err := a.write(ctx, pb, spec, move, w, now)
	if err != nil {
		return "", nil, err
	}
	a.ids[pb.Key] = id
	if lint := r.BD.Lint(ctx, id); lint != "" {
		warnings = append(warnings, lint)
	}
	return id, warnings, nil
}

func (a *planApply) write(ctx context.Context, pb contract.PlannedBead, spec beads.Spec, move pipeline.LifecycleAction, w runrec.Write, now time.Time) (string, []string, error) {
	if pb.ID == "" {
		id, warnings, err := a.file(ctx, pb.Key, spec, move, w, now)
		if err != nil {
			return "", nil, fmt.Errorf("file %q: %w", pb.Title, err)
		}
		return id, warnings, nil
	}
	r, id := a.r, pb.ID
	w.Mode, move.Kind = "change", pipeline.MoveChange
	unlock, err := r.lockBacklog(ctx)
	if err != nil {
		return "", nil, err
	}
	defer unlock()
	u, s, respec, err := a.change(ctx, pb, spec, move)
	if err != nil {
		return "", nil, fmt.Errorf("change %s: %w", id, err)
	}
	u.IfAssignee = beads.Ptr("")
	var warnings []string
	_, err = r.commit(ctx, id, actorDispatcher, s, &w, u, now, func(err error) {
		warnings = append(warnings, fmt.Sprintf("%s: record comment: %v", id, err))
	})
	switch {
	case errors.Is(err, beads.ErrGuard):
		warnings = append(warnings, id+": a run holds it or its status changed, so the plan change was skipped")
	case err != nil:
		return "", nil, err
	case len(respec) > 0:
		_ = r.Log.Add(events.Event{Bead: id, Title: pb.Title, Event: events.BeadRespecced, Detail: strings.Join(respec, " ")})
	}
	return id, warnings, nil
}

// The initial spec and gate land in one create, so a failed comment or
// interrupted plan cannot leave a new bead waiting without its questions.
func (a *planApply) file(ctx context.Context, key string, spec beads.Spec, move pipeline.LifecycleAction, w runrec.Write, now time.Time) (string, []string, error) {
	u, s, err := lifecycleMove(&beads.Bead{}, pipeline.State{}, move)
	if err != nil {
		return "", nil, err
	}
	doc := w.Doc()
	state, err := json.Marshal(pipeline.Step(s, pipeline.Event{At: now, Record: &doc}))
	if err != nil {
		return "", nil, err
	}
	spec.Status, spec.Labels = u.Status, u.Add
	spec.Metadata = map[string]json.RawMessage{
		beads.MetaKey:    state,
		planItemMetadata: json.RawMessage(strconv.Quote(a.fingerprint + ":" + key)),
	}
	r := a.r
	id, err := r.BD.File(ctx, actorDispatcher, spec)
	if err != nil {
		return "", nil, err
	}
	if r.onRecord != nil {
		r.onRecord(id, doc)
	}
	var warnings []string
	if err := r.BD.Comment(ctx, id, actorDispatcher, w.String()); err != nil {
		warnings = append(warnings, fmt.Sprintf("%s: record comment: %v", id, err))
	}
	_ = r.Log.Add(events.Event{Bead: id, Title: spec.Title, Event: events.BeadFiled, Detail: strings.Join(spec.Labels, " ")})
	return id, warnings, nil
}

// change makes existing bead pb.ID depend on spec's deps, and returns the
// update that makes move on it: the rest of spec and what the commit that
// follows changes on a bead that exists, so the bead's new content, its
// gate and the checks the content takes back are written together or not at
// all. It also returns the bead's state after the move and the labels the
// commit takes off because the spec changed (pipeline.Respec).
func (a *planApply) change(ctx context.Context, pb contract.PlannedBead, spec beads.Spec, move pipeline.LifecycleAction) (u beads.Update, s pipeline.State, respec []string, err error) {
	r := a.r
	cur, err := r.BD.Show(ctx, pb.ID)
	if err != nil {
		return u, s, nil, err
	}
	// Read just before the write, which guards no stage: the lead may have
	// queued it since the plan was checked.
	if cur.Stage() != "" {
		return u, s, nil, fmt.Errorf("it was queued (%s); only the lead can drop it now", cur.Stage())
	}
	if s, err = r.state(ctx, cur); err != nil {
		return u, s, nil, err
	}
	if u, s, err = lifecycleMove(cur, s, move); err != nil {
		return u, s, nil, err
	}
	// Safe to write again: a commit refused below leaves them for the retry.
	if err := r.BD.BlockOn(ctx, actorDispatcher, pb.ID, spec.Deps); err != nil {
		return u, s, nil, err
	}
	u.IfStatus = cur.Status
	u.Text = &beads.Text{Title: spec.Title, Description: spec.Description, Acceptance: spec.Acceptance, Design: spec.Design,
		Priority: spec.Priority, Type: spec.Type, Parent: spec.Parent}
	return u, s, pipeline.Respec(cur, move.Spec), nil
}

// Queue is the lead's Queue it on a Backlog bead (pipeline.DecideQueue): a
// shaped one takes its stage, and the risks it names are allowed, in one
// guarded write; a bead that adopts a branch has the branch's PR found or
// opened first; any other waits for refinement to shape it, with the lead's
// request on it (requestQueue). It says what it did. seen is the
// bead's content (pipeline.Hash) as the lead saw it on the board: a bead
// that changed since is refused, so the lead never allows what they did
// not see. "" skips that check, for factory queue.
func Queue(ctx context.Context, r *Repo, id, seen string) (string, error) {
	unlock, err := r.lockBacklog(ctx) // from the read through the guarded write
	if err != nil {
		return "", err
	}
	defer unlock()
	b, err := r.BD.Show(ctx, id)
	if err != nil {
		return "", err
	}
	if seen != "" && pipeline.Hash(b) != seen {
		return "", fmt.Errorf("%s: %w; nothing was written, look again", id, pipeline.ErrStale)
	}
	s, err := r.state(ctx, b)
	if err != nil {
		return "", err
	}
	m, err := pipeline.DecideQueue(b, s)
	switch {
	case err != nil:
		return "", fmt.Errorf("%s cannot be queued: %w", id, err)
	case m.Request:
		return requestQueue(ctx, r, b, s)
	}
	w := runrec.Write{Run: newID(runrec.RunPrefix+"select-", time.Now()), Skill: runrec.SkillPlan, Mode: "select", Model: "none",
		Started: time.Now(), Ended: time.Now(), Outcome: m.Stage, Handoff: "the lead queued it"}
	return giveStage(ctx, r, b, s, pipeline.MoveLeadQueue, m.Stage, w, events.BeadSelected)
}

// requestQueue is the lead's Queue it on bead b, with state s, that
// refinement must shape first: it goes to Shaping with the lead's request on
// it (pipeline.MoveQueueRequest), and the dispatcher queues it once shaped
// (pipeline.Requested).
func requestQueue(ctx context.Context, r *Repo, b *beads.Bead, s pipeline.State) (string, error) {
	u, _, err := lifecycleMove(b, s, pipeline.LifecycleAction{Kind: pipeline.MoveQueueRequest})
	if err != nil {
		return "", fmt.Errorf("%s cannot be queued: %w", b.ID, err)
	}
	u.IfAssignee, u.IfStatus, u.IfRevision = beads.Ptr(""), b.Status, b.Revision
	if err := r.BD.Update(ctx, b.ID, "", u); errors.Is(err, beads.ErrGuard) {
		return "", fmt.Errorf("%s: %w; queue request was skipped", b.ID, pipeline.ErrStale)
	} else if err != nil {
		return "", err
	}
	_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: events.QueueAsked})
	return fmt.Sprintf("%s goes to be shaped: %s.\nIt joins the queue once refinement has shaped it; a risk it names waits for your Approve.", b.ID, b.Title), nil
}

// Approve is the lead's yes to the risks shaped bead id names: they are
// marked approved, and the bead then joins the queue on its fair-share
// turn, like a bead that names none (pipeline.Queueable). seen is the bead's
// content as the lead saw it, as for Queue; "" skips that check.
func Approve(ctx context.Context, r *Repo, id, seen string) (string, error) {
	unlock, err := r.lockBacklog(ctx) // from the read through the guarded write
	if err != nil {
		return "", err
	}
	defer unlock()
	b, err := r.BD.Show(ctx, id)
	if err != nil {
		return "", err
	}
	if seen != "" && pipeline.Hash(b) != seen {
		return "", fmt.Errorf("%s: %w; nothing was written, look again", id, pipeline.ErrStale)
	}
	risks := beadtype.Unapproved(b.Labels)
	switch {
	case pipeline.Unrefined(b):
		return "", fmt.Errorf("%s has nothing to approve: refinement has not checked it yet; it shows in Needs you once it has", id)
	case b.Stage() != "":
		return "", fmt.Errorf("%s has nothing to approve: it is queued already", id)
	case !pipeline.Shaped(b):
		return "", fmt.Errorf("%s has nothing to approve: it is not ready, or it waits on someone", id)
	case len(risks) == 0:
		return "", fmt.Errorf("%s has no risk left to approve", id)
	}
	if _, err := pipeline.QueueStage(b); err != nil {
		return "", fmt.Errorf("%s cannot be approved: %w", id, err)
	}
	s, err := r.state(ctx, b)
	if err != nil {
		return "", err
	}
	u, _, err := lifecycleMove(b, s, pipeline.LifecycleAction{Kind: pipeline.MoveApprove})
	if err != nil {
		return "", fmt.Errorf("%s cannot be approved: %w", id, err)
	}
	u.IfAssignee, u.IfStatus, u.IfRevision = beads.Ptr(""), b.Status, b.Revision
	if err := r.BD.Update(ctx, id, "", u); errors.Is(err, beads.ErrGuard) {
		return "", fmt.Errorf("%s: %w; approval was skipped", id, pipeline.ErrStale)
	} else if err != nil {
		return "", err
	}
	words := beadtype.RiskWords(b.Labels)
	_ = r.Log.Add(events.Event{Bead: id, Title: b.Title, Event: events.BeadApproved, Detail: strings.Join(risks, ", ")})
	return fmt.Sprintf("%s approved: %s.\nAllowed: it %s.\nIt joins the queue on its turn.", id, b.Title, strings.Join(words, "; it ")), nil
}

// queueBead puts shaped bead id in the queue by itself, if it still may
// (pipeline.Queueable, its covered risks still backed by the stored brief,
// and the bar QueueStage checks): it takes its stage in
// the same guarded write Queue makes, with no risk to allow, recorded with
// handoff.
func queueBead(ctx context.Context, r *Repo, id string, now time.Time, handoff string) (string, error) {
	unlock, err := r.lockBacklog(ctx) // from the read through the guarded write
	if err != nil {
		return "", err
	}
	defer unlock()
	b, err := r.BD.Show(ctx, id)
	if err != nil {
		return "", err
	}
	s, err := r.state(ctx, b)
	if err != nil {
		return "", err
	}
	if !pipeline.Queueable(b) {
		return "", nil
	}
	// Past the stage nothing takes a stale covered mark off, and the tick's
	// own removal may have failed: the cover is held against the brief here.
	if lost, err := uncoverHeld(ctx, r, b, s); err != nil {
		return "", fmt.Errorf("%s cannot join the queue: its covered risks: %w", id, err)
	} else if len(lost) > 0 {
		return "", nil
	}
	stage, err := pipeline.QueueStage(b)
	if err != nil {
		return "", fmt.Errorf("%s cannot join the queue: %w", id, err)
	}
	w := runrec.Write{Run: newID(runrec.RunPrefix+"queue-", now), Skill: runrec.SkillDispatch, Mode: "queue", Model: "none",
		Started: now, Ended: now, Outcome: stage, Handoff: handoff}
	return giveStage(ctx, r, b, s, pipeline.MoveQueue, stage, w, events.BeadQueued)
}

// giveStage gives Backlog bead b, with state s, its stage by move kind
// (pipeline.MoveLeadQueue or pipeline.MoveQueue) in one write guarded on its
// status and on nobody holding it, recorded as w and logged as ev; a bead
// that adopts a branch has the branch's PR found or opened first.
func giveStage(ctx context.Context, r *Repo, b *beads.Bead, s pipeline.State, kind pipeline.MoveKind, stage string, w runrec.Write, ev string) (string, error) {
	id := b.ID
	u, s, err := lifecycleMove(b, s, pipeline.LifecycleAction{Kind: kind})
	if err != nil {
		return "", fmt.Errorf("%s cannot be queued: %w", id, err)
	}
	if !slices.Contains(u.Add, stage) {
		return "", fmt.Errorf("%s cannot be queued: the move gives it %v, not %s", id, u.Add, stage)
	}
	u.IfAssignee, u.IfStatus, u.IfRevision = beads.Ptr(""), b.Status, b.Revision
	if branch := b.Adopts(); branch != "" {
		pr, err := adopt(ctx, r, branch, b.ID, b.Title, b.Description, b.AcceptanceCriteria)
		if errors.Is(err, errPRNotOpen) {
			return "", fmt.Errorf("%s cannot be queued: %w; drop it, or change it without the branch", id, err)
		} else if err != nil {
			return "", err
		}
		w.Mode, w.PR, w.Head = "adopt", pr.URL, pr.HeadRefOid
		w.Handoff = "the lead queued it; adopted branch " + branch
	}
	if _, err := r.commit(ctx, id, actorDispatcher, s, &w, u, time.Now(), func(error) {}); errors.Is(err, beads.ErrGuard) {
		return "", fmt.Errorf("%s: %w; bead was not queued", id, pipeline.ErrStale)
	} else if err != nil {
		return "", err
	}
	_ = r.Log.Add(events.Event{Bead: id, Title: b.Title, Event: ev, Detail: stage})
	out := fmt.Sprintf("%s queued: %s, at %s.", id, b.Title, stage)
	if risks := beadtype.RiskWords(b.Labels); len(risks) > 0 {
		out += "\nAllowed: it " + strings.Join(risks, "; it ") + "."
	}
	return out, nil
}

// riskList is the risks labels carry, for a table cell: "-" for none.
func riskList(labels []string) string {
	if w := beadtype.RiskWords(labels); len(w) > 0 {
		return strings.Join(w, "; ")
	}
	return "-"
}

// errPRNotOpen is adopt's error when the branch's PR is closed or merged: a
// lasting state, so retrying the adoption cannot help.
var errPRNotOpen = errors.New("adopt only open work")

// adopt finds the branch's open PR, or opens one for bead id with its
// acceptance criteria marked as inferred. The branch itself is left as it is.
func adopt(ctx context.Context, r *Repo, branch, id, title, description, acceptance string) (*github.PR, error) {
	pr, err := r.GH.FindPR(ctx, branch)
	if err != nil {
		return nil, err
	}
	if pr != nil && pr.State == github.PROpen {
		return pr, nil
	}
	if pr != nil {
		return nil, fmt.Errorf("branch %s's PR #%d is %s; %w", branch, pr.Number, strings.ToLower(pr.State), errPRNotOpen)
	}
	body := fmt.Sprintf("Bead: %s — %s\n\n%s\n\n## Acceptance criteria (inferred from the branch)\n%s", id, title,
		strings.TrimSpace(description), acceptance)
	return r.GH.CreatePR(ctx, branch, r.Branch(), title, body)
}

// ReadyBeads lists the ready Backlog beads not yet queued, with the risks
// each names; "" when there are none.
func ReadyBeads(ctx context.Context, r *Repo) (string, error) {
	bs, err := r.BD.List(ctx, "open,deferred", "")
	if err != nil {
		return "", err
	}
	var b strings.Builder
	tw := tabwriter.NewWriter(&b, 0, 4, 2, ' ', 0)
	n := 0
	for _, c := range bs {
		if c.Has(beads.Ready) && c.Stage() == "" {
			fmt.Fprintf(tw, "  %s\t%s\t%s\n", c.ID, c.Title, riskList(c.Labels))
			n++
		}
	}
	tw.Flush()
	if n == 0 {
		return "", nil
	}
	return "\nReady in the Backlog: refinement checks each against the code, then it joins the queue; one that names a risk then shows in Needs you, for your Approve of the risks listed:\n" + b.String(), nil
}
