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
		key, ok := strings.CutPrefix(b.MetadataString(planItemMetadata), prefix)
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
	spec := beads.Spec{Source: beadtype.Planned, Title: pb.Title, Type: pb.Type, Priority: pb.Priority, Description: pb.Body(),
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
	cur, s, err := r.read(ctx, id)
	if err != nil {
		return "", nil, fmt.Errorf("change %s: %w", id, err)
	}
	spec.Labels = move.Spec.Labels
	u, next, respec, err := planEditUpdate(cur, s, spec, w)
	if err != nil {
		return "", nil, fmt.Errorf("change %s: %w", id, err)
	}
	edit := pipeline.NewPlanEdit(cur, spec, w)
	var warnings []string
	warn := func(err error) {
		warnings = append(warnings, fmt.Sprintf("%s: record comment: %v", id, err))
	}
	if len(edit.Targets) > 0 {
		s.V, s.PlanEdit = pipeline.StateVersion, &edit
		if err := writePlanEdit(ctx, r, cur, s, true); err != nil {
			return "", nil, fmt.Errorf("record plan edit on %s: %w", id, err)
		}
		if err := resumePlanEdit(ctx, r, id, now, warn); err != nil {
			return "", nil, fmt.Errorf("%s has a pending plan edit: %w", id, err)
		}
		return id, warnings, nil
	}
	switch _, err = r.commit(ctx, id, actorDispatcher, next, &w, u, now, warn); {
	case errors.Is(err, beads.ErrGuard):
		warnings = append(warnings, id+": the bead changed, so the plan change was skipped")
	case err != nil:
		return "", nil, err
	default:
		logRespec(r, id, spec.Title, respec)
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

// riskList is the risks labels carry, for a table cell: "-" for none.
func riskList(labels []string) string {
	if w := beadtype.RiskWords(labels); len(w) > 0 {
		return strings.Join(w, "; ")
	}
	return "-"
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
