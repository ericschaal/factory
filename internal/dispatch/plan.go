package dispatch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
	"github.com/ericschaal/factory/internal/schema"
)

// The product owner's beads go through one door: a contract.Plan, checked whole
// against the beads that exist, then filed or groomed here. The interactive
// product owner hands its plan to `factory beads apply`; a headless planning run
// returns it as its result.

// PlanSchema is the JSON Schema of a plan.
var PlanSchema = schema.For[contract.Plan]()

// CheckPlan decodes a plan against its schema and holds it against the
// repo's beads.
func CheckPlan(ctx context.Context, r *Repo, raw []byte) (contract.Plan, error) {
	p, err := schema.Decode[contract.Plan](raw)
	if err != nil {
		return p, err
	}
	all, err := r.BD.List(ctx, "open,in_progress,blocked,deferred,closed", "")
	if err != nil {
		return p, err
	}
	byID, byTitle := map[string]contract.Existing{}, map[string]contract.Existing{}
	for _, b := range all {
		e := contract.Existing{ID: b.ID, Title: b.Title, Status: b.Status, Stage: b.Stage(), Type: b.Type}
		byID[b.ID] = e
		if b.Status != "closed" {
			byTitle[strings.ToLower(strings.TrimSpace(b.Title))] = e
		}
	}
	return p, p.Check(byID, byTitle)
}

// ApplyPlan files and grooms a checked plan's beads, parents and deps first,
// adopts its branch if it names one, writes a run record on each bead, and
// returns a table of what it did with any lint warnings. model and session
// say who planned ("interactive" when a person drove the session).
func ApplyPlan(ctx context.Context, r *Repo, p contract.Plan, model, session string) (string, error) {
	run := newID(runPrefix+"plan-", time.Now())
	ids := map[string]string{} // plan key → bead id
	ref := func(s string) string {
		if id, ok := ids[s]; ok {
			return id
		}
		return s
	}
	var b strings.Builder
	tw := tabwriter.NewWriter(&b, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "id\ttitle\tsize\tpriority\tstage")
	var warnings []string
	for _, pb := range p.Order() {
		adopted := p.Adopt != nil && p.Adopt.Key == pb.Key
		spec := beads.Spec{Title: pb.Title, Type: pb.Type, Priority: pb.Priority, Description: pb.Description,
			Acceptance: pb.Acceptance(), Design: pb.Design, Labels: pb.Labels(adopted), Parent: ref(pb.Parent)}
		for _, d := range pb.Deps {
			spec.Deps = append(spec.Deps, ref(d))
		}
		// The stage label comes last, with the bead's state and record, in
		// one write: until then the dispatcher does not see the bead, so an
		// adopted bead is never observed without its PR.
		stage := stageOf(spec.Labels)
		spec.Labels = slices.DeleteFunc(slices.Clone(spec.Labels), func(l string) bool { return l == stage })
		mode := "plan"
		id := pb.ID
		if id == "" {
			var err error
			if id, err = r.BD.File(ctx, actorDispatcher, spec); err != nil {
				return b.String(), fmt.Errorf("file %q: %w", pb.Title, err)
			}
			_ = r.Log.Add(events.Event{Bead: id, Title: pb.Title, Event: events.BeadFiled, Detail: strings.Join(spec.Labels, " ")})
		} else {
			mode = "groom"
			var stale []string // labels the plan replaces
			for _, l := range []string{"size:s", "size:m"} {
				if !slices.Contains(spec.Labels, l) {
					stale = append(stale, l)
				}
			}
			if err := r.BD.Edit(ctx, actorDispatcher, id, spec, stale); err != nil {
				return b.String(), fmt.Errorf("groom %s: %w", id, err)
			}
		}
		ids[pb.Key] = id
		var s pipeline.State
		status := ""
		if mode == "groom" {
			cur, err := r.BD.Show(ctx, id)
			if err == nil {
				status = cur.Status
				s, err = r.state(ctx, cur)
			}
			if err != nil {
				return b.String(), fmt.Errorf("groom %s: %w", id, err)
			}
		}
		w := runrec.Write{Run: run, Skill: runrec.SkillPlan, Mode: mode, Model: model, Session: session,
			Started: time.Now(), Ended: time.Now(), Outcome: stage, Handoff: strings.TrimSpace(p.Notes)}
		if adopted {
			pr, err := adopt(ctx, r, p.Adopt.Branch, id, pb)
			if err != nil {
				return b.String(), err
			}
			w.Mode, w.PR, w.Head = "adopt", pr.URL, pr.HeadRefOid
			w.Handoff = strings.TrimSpace("adopted branch " + p.Adopt.Branch + ". " + w.Handoff)
		}
		u := beads.Update{IfAssignee: beads.Ptr("")} // not while a run holds it
		if stage != "none" {
			u.Add = []string{stage}
			// bd ready skips a deferred bead: a ready one opens with its stage.
			if status == "deferred" {
				u.Status, u.IfStatus = "open", "deferred"
			}
		}
		if err := r.commit(ctx, id, actorDispatcher, s, w, u, time.Now(), func(error) {}); errors.Is(err, beads.ErrGuard) {
			warnings = append(warnings, id+": a run holds it; its stage and the plan's record were not written")
		} else if err != nil {
			return b.String(), err
		}
		if lint := r.BD.Lint(ctx, id); lint != "" {
			warnings = append(warnings, lint)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\n", id, pb.Title, pb.Size, pb.Priority, stage)
	}
	tw.Flush()
	if len(warnings) > 0 {
		b.WriteString("\nbd lint:\n" + strings.Join(warnings, "\n") + "\n")
	}
	return b.String(), nil
}

func stageOf(labels []string) string {
	for _, l := range labels {
		if strings.HasPrefix(l, "stage:") {
			return l
		}
	}
	return "none"
}

// adopt finds the branch's open PR, or opens one with the bead's criteria
// marked as inferred. The branch itself is left as it is.
func adopt(ctx context.Context, r *Repo, branch, id string, pb contract.PlannedBead) (*github.PR, error) {
	pr, err := r.GH.FindPR(ctx, branch)
	if err != nil {
		return nil, err
	}
	if pr != nil && pr.State == github.PROpen {
		return pr, nil
	}
	if pr != nil {
		return nil, fmt.Errorf("branch %s's PR #%d is %s; adopt only open work", branch, pr.Number, strings.ToLower(pr.State))
	}
	body := fmt.Sprintf("Bead: %s — %s\n\n%s\n\n## Acceptance criteria (inferred from the branch)\n%s", id, pb.Title,
		strings.TrimSpace(pb.Description), pb.Acceptance())
	return r.GH.CreatePR(ctx, branch, r.Cfg.Repo.DefaultBranch, pb.Title, body)
}
