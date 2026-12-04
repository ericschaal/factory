package dispatch

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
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

// The product owner's beads go through one door: a contract.Plan, checked whole
// against the beads that exist, then filed or groomed here. The interactive
// product owner hands its plan to `factory beads apply`; a headless planning run
// returns it as its result.
//
// In a planning conversation, apply files ready beads as drafts: out of the
// pipeline until the lead answers, which the planner cannot reach: go to
// factory plan itself, or the Go button on a headless plan's reply (whose
// conversation is its run id). Outside one (the lead running apply by hand),
// they take their stage at once.

// ConversationEnv names the factory plan conversation in its claude
// session's environment, so the apply it runs files drafts.
const ConversationEnv = "FACTORY_PLAN_CONVERSATION"

// PlanSchema is the JSON Schema of a plan.
var PlanSchema = schema.For[contract.Plan]()

// CheckPlan decodes a plan against its schema and holds it against the
// repo's beads, for the planning conversation conv ("" outside one).
func CheckPlan(ctx context.Context, r *Repo, raw []byte, conv string) (contract.Plan, error) {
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
		e := contract.Existing{ID: b.ID, Title: b.Title, Status: b.Status, Stage: b.Stage(), Type: b.Type,
			Assignee: b.Assignee, DraftOf: b.DraftConversation(), Filed: b.Has(beads.DraftFiled)}
		if b.Parent != "" {
			e.Links = append(e.Links, b.Parent)
		}
		for _, d := range b.Dependencies {
			if d.Type == "blocks" || d.Type == "parent-child" {
				e.Links = append(e.Links, d.DependsOn)
			}
		}
		byID[b.ID] = e
		if b.Status != "closed" {
			byTitle[strings.ToLower(strings.TrimSpace(b.Title))] = e
		}
	}
	return p, p.Check(conv, byID, byTitle)
}

// ApplyPlan deletes the drafts a checked plan withdraws, files and grooms its
// beads, parents and deps first, adopts its branch if it names one, writes a
// run record on each bead, and returns a table of what it did with any lint
// warnings. model and session say who planned ("interactive" when a person
// drove the session); conv is the planning conversation, "" outside one.
func ApplyPlan(ctx context.Context, r *Repo, p contract.Plan, model, session, conv string) (string, error) {
	run := newID(runrec.RunPrefix+"plan-", time.Now())
	if err := withdraw(ctx, r, p.Withdraw, conv); err != nil {
		return "", err
	}
	ids := map[string]string{} // plan key → bead id
	ref := func(s string) string {
		if id, ok := ids[s]; ok {
			return id
		}
		return s
	}
	var b strings.Builder
	tw := tabwriter.NewWriter(&b, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "id\ttitle\tsize\tpriority\tstage\trisks")
	var warnings []string
	for _, pb := range p.Order() {
		branch := "" // the branch this bead adopts
		if p.Adopt != nil && p.Adopt.Key == pb.Key {
			branch = p.Adopt.Branch
		}
		spec := beads.Spec{Title: pb.Title, Type: pb.Type, Priority: pb.Priority, Description: pb.Description,
			Acceptance: pb.Acceptance(), Design: pb.Design, Labels: pb.Labels(), Parent: ref(pb.Parent)}
		for _, d := range pb.Deps {
			spec.Deps = append(spec.Deps, ref(d))
		}
		mode := "plan"
		id := pb.ID
		var cur *beads.Bead
		if id != "" {
			var err error
			if cur, err = r.BD.Show(ctx, id); err != nil {
				return b.String(), fmt.Errorf("groom %s: %w", id, err)
			}
		}
		// The gate (the stage, or the draft labels) comes last, with the
		// bead's state and record, in one write: until then the dispatcher
		// does not see the bead, so an adopted bead is never observed without
		// its PR. A draft adopts its branch only on the lead's go
		// (SettleDrafts), so a discarded plan leaves GitHub untouched.
		draftOf, filed := pipeline.DraftGate(conv, cur)
		gate := pb.Gate(branch, draftOf, filed)
		if id == "" {
			var err error
			if id, err = r.BD.File(ctx, actorDispatcher, spec); err != nil {
				return b.String(), fmt.Errorf("file %q: %w", pb.Title, err)
			}
			_ = r.Log.Add(events.Event{Bead: id, Title: pb.Title, Event: events.BeadFiled, Detail: strings.Join(spec.Labels, " ")})
		} else {
			mode = "groom"
			var stale []string // labels the plan replaces
			replaced := []string{"size:s", "size:m", beads.TierAdvanced}
			for _, rk := range beadtype.Risks {
				replaced = append(replaced, beadtype.RiskLabel(rk.Name))
			}
			for _, l := range replaced {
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
		u := beads.Update{IfAssignee: beads.Ptr("")} // not while a run holds it
		if cur != nil {
			var err error
			if s, err = r.state(ctx, cur); err != nil {
				return b.String(), fmt.Errorf("groom %s: %w", id, err)
			}
			status = cur.Status
			// A draft groomed back to not ready is not a draft any more.
			for _, l := range cur.DraftLabels() {
				if !slices.Contains(gate, l) {
					u.Remove = append(u.Remove, l)
				}
			}
		}
		outcome := gateWord(gate)
		w := runrec.Write{Run: run, Skill: runrec.SkillPlan, Mode: mode, Model: model, Session: session,
			Started: time.Now(), Ended: time.Now(), Outcome: outcome, Handoff: strings.TrimSpace(p.Notes)}
		if branch != "" && draftOf == "" {
			pr, err := adopt(ctx, r, branch, id, pb.Title, pb.Description, pb.Acceptance())
			if err != nil {
				return b.String(), err
			}
			w.Mode, w.PR, w.Head = "adopt", pr.URL, pr.HeadRefOid
			w.Handoff = strings.TrimSpace("adopted branch " + branch + ". " + w.Handoff)
		}
		u.Add = gate
		// bd ready skips a deferred bead: a ready one opens with its stage (a
		// draft when it is queued).
		if strings.HasPrefix(outcome, "stage:") && status == "deferred" {
			u.Status, u.IfStatus = "open", "deferred"
		}
		if _, err := r.commit(ctx, id, actorDispatcher, s, &w, u, time.Now(), func(error) {}); errors.Is(err, beads.ErrGuard) {
			warnings = append(warnings, id+": a run holds it; its stage and the plan's record were not written")
		} else if err != nil {
			return b.String(), err
		}
		if lint := r.BD.Lint(ctx, id); lint != "" {
			warnings = append(warnings, lint)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\t%s\n", id, pb.Title, pb.Size, pb.Priority, outcome, riskList(spec.Labels))
	}
	tw.Flush()
	if len(p.Withdraw) > 0 {
		fmt.Fprintf(&b, "\nwithdrawn: %s\n", strings.Join(p.Withdraw, " "))
	}
	if len(warnings) > 0 {
		b.WriteString("\nbd lint:\n" + strings.Join(warnings, "\n") + "\n")
	}
	return b.String(), nil
}

// riskList is the risks labels carry, for a table cell: "-" for none.
func riskList(labels []string) string {
	if w := beadtype.RiskWords(labels); len(w) > 0 {
		return strings.Join(w, "; ")
	}
	return "-"
}

// gateWord says where the gate puts a bead: its stage, draft, or none.
func gateWord(gate []string) string {
	for _, l := range gate {
		if l == beads.Draft || beads.InPipeline(l) {
			return l
		}
	}
	return "none"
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
	return r.GH.CreatePR(ctx, branch, r.Cfg.Repo.DefaultBranch, title, body)
}

// withdraw deletes the drafts the lead rejected mid-conversation. Check has
// held them against the beads; each is read again just before, as bd's
// delete has no guard.
func withdraw(ctx context.Context, r *Repo, ids []string, conv string) error {
	for _, id := range ids {
		b, err := r.BD.Show(ctx, id)
		if err != nil {
			return fmt.Errorf("withdraw %s: %w", id, err)
		}
		if pipeline.SettleDraft(b, conv, false) != pipeline.SettleDelete {
			return fmt.Errorf("withdraw %s: it is no longer an unassigned draft this conversation filed; nothing was written", id)
		}
		if err := r.BD.Delete(ctx, actorDispatcher, id); err != nil {
			return fmt.Errorf("withdraw %s: %w", id, err)
		}
	}
	return nil
}

// Drafts are the beads waiting for a lead's answer, by the planning
// conversation that holds them: its drafts, and the beads it filed not
// ready.
func Drafts(ctx context.Context, r *Repo) (map[string][]beads.Bead, error) {
	bs, err := r.BD.List(ctx, "open,in_progress,blocked,deferred", "")
	if err != nil {
		return nil, err
	}
	out := map[string][]beads.Bead{}
	for _, b := range bs {
		if c := b.DraftConversation(); c != "" {
			out[c] = append(out[c], b)
		}
	}
	return out, nil
}

// The answers a settled conversation's log event records.
const (
	settledGo      = "go"
	settledDiscard = "discard"
)

// SettleDrafts carries out the lead's answer to conversation conv: go queues
// each of its drafts, anything else discards its beads (pipeline.SettleDraft). It
// returns what it did, one line per bead, and logs the answer when conv held
// any, so a later Go or Discard button can say what already happened.
func SettleDrafts(ctx context.Context, r *Repo, conv string, goAhead bool) (string, error) {
	all, err := Drafts(ctx, r)
	if err != nil {
		return "", err
	}
	if len(all[conv]) > 0 {
		answer := settledDiscard
		if goAhead {
			answer = settledGo
		}
		_ = r.Log.Add(events.Event{Run: conv, Event: events.PlanSettled, Detail: answer})
	}
	run := newID(runrec.RunPrefix+"plan-", time.Now())
	var out strings.Builder
	for _, d := range all[conv] {
		b, err := r.BD.Show(ctx, d.ID) // read just before: bd has no label guard
		if err != nil {
			return out.String(), err
		}
		w := runrec.Write{Run: run, Skill: runrec.SkillPlan, Model: "none", Session: conv, Started: time.Now(), Ended: time.Now()}
		u := beads.Update{IfAssignee: beads.Ptr(""), Remove: b.DraftLabels()} // one guarded write
		var did string
		switch pipeline.SettleDraft(b, conv, goAhead) {
		case pipeline.SettleSkip:
			continue
		case pipeline.SettleDelete:
			if err := r.BD.Delete(ctx, actorDispatcher, b.ID); err != nil {
				return out.String(), err
			}
			fmt.Fprintf(&out, "%s deleted\n", b.ID)
			continue
		case pipeline.SettleQueue:
			w.Mode, w.Outcome, w.Handoff = "queue", b.DraftStage(), "the lead said go"
			// Open, as bd ready skips a deferred bead.
			u.Status, u.Add = "open", []string{b.DraftStage()}
			did = "queued at " + b.DraftStage()
			if branch := b.DraftBranch(); branch != "" {
				pr, err := adopt(ctx, r, branch, b.ID, b.Title, b.Description, b.AcceptanceCriteria)
				switch {
				case errors.Is(err, errPRNotOpen):
					// Kept not ready: a later go would fail the same way.
					u.Status, u.Add = "", nil
					w.Mode, w.Outcome = "keep", "none"
					w.Handoff = fmt.Sprintf("the lead said go; not adopted, kept not ready: %v", err)
					did = "kept, not ready: " + branch + "'s PR is closed or merged"
				case err != nil:
					fmt.Fprintf(&out, "%s could not adopt %s, left a draft: %v\n", b.ID, branch, err)
					continue
				default:
					w.Mode, w.PR, w.Head = "adopt", pr.URL, pr.HeadRefOid
					w.Handoff = "the lead said go; adopted branch " + branch
				}
			}
		case pipeline.SettleUnmark:
			w.Mode, w.Outcome, w.Handoff = "discard", "none", "the lead did not say go; not ready"
			did = "is not ready any more"
			if goAhead {
				w.Mode, w.Handoff = "keep", "the lead said go; filed not ready"
				did = "kept, not ready"
			}
		}
		s, err := r.state(ctx, b)
		if err != nil {
			return out.String(), err
		}
		if _, err := r.commit(ctx, b.ID, actorDispatcher, s, &w, u, time.Now(), func(error) {}); errors.Is(err, beads.ErrGuard) {
			did = "is held by a run; left as it is"
		} else if err != nil {
			return out.String(), err
		}
		fmt.Fprintf(&out, "%s %s\n", b.ID, did)
	}
	return out.String(), nil
}

// NewConversation names a factory plan conversation.
func NewConversation() string { return newID("plan-", time.Now()) }

// LockConversation marks conv live, in dir, until the file is closed: drafts
// of a live conversation are its own, and no other factory plan asks about
// them.
func LockConversation(dir, conv string) (*os.File, error) {
	return lockFile(filepath.Join(dir, conv+".lock"))
}

// Leftover are the conversations in dir whose drafts nobody answered for:
// their factory plan ended without an answer (a killed terminal), or their
// headless plan ended and the lead has not tapped Go or Discard. A headless
// plan still running or being applied (pipeline.HeadlessPlans) is no
// leftover: it holds no lock in dir.
func Leftover(ctx context.Context, r *Repo, dir string) ([]string, error) {
	all, err := Drafts(ctx, r)
	if err != nil {
		return nil, err
	}
	evs, err := events.Read(events.Path(r.Path))
	if err != nil {
		return nil, err
	}
	headless := pipeline.HeadlessPlans(evs)
	var out []string
	for c := range all {
		if !headless[c].Live && !filelock.Held(filepath.Join(dir, c+".lock")) {
			out = append(out, c)
		}
	}
	slices.Sort(out)
	return out, nil
}

// AskGo lists conv's drafts on out and asks the lead once
// (pipeline.ReadAnswer): go queues them all, anything else discards them,
// and no answer leaves them for the next factory plan to ask again.
func AskGo(ctx context.Context, r *Repo, conv string, in *bufio.Reader, out io.Writer) error {
	all, err := Drafts(ctx, r)
	if err != nil || len(all[conv]) == 0 {
		return err
	}
	ds := all[conv]
	evs, err := events.Read(events.Path(r.Path))
	if err != nil {
		return err
	}
	if p, ok := pipeline.HeadlessPlans(evs)[conv]; ok {
		fmt.Fprintf(out, "\nDrafts from the Telegram plan %q (conversation %s); its Go and Discard buttons on Telegram settle them as well:\n", p.Request, conv)
	} else {
		fmt.Fprintf(out, "\nDrafts from planning conversation %s:\n", conv)
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	for _, d := range ds {
		ready := "draft"
		if !d.Has(beads.Draft) {
			ready = "not ready"
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", d.ID, ready, d.Title, riskList(d.Labels))
	}
	tw.Flush()
	fmt.Fprint(out, "Type go to queue the drafts and allow the risks they list; anything else discards them all: ")
	line, _ := in.ReadString('\n') // a read error is no answer
	a := pipeline.ReadAnswer(line)
	if a == pipeline.NoAnswer {
		fmt.Fprintln(out, "\nNo answer: they stay drafts, and factory plan asks again next time.")
		return nil
	}
	done, err := SettleDrafts(ctx, r, conv, a == pipeline.Go)
	fmt.Fprint(out, done)
	return err
}
