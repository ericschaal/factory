package dispatch

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
	"github.com/ericschaal/factory/internal/runrec"
)

// answerData is a Telegram button's callback data for a question on bead in
// repo. It identifies the repo by an 8-byte hex key so the data stays inside
// Telegram's 64-byte limit whatever the repo is called.
func answerData(repo, bead, qid, choice string) string {
	return "ans|" + repoKey(repo) + "|" + bead + "|" + qid + "|" + choice
}

func repoKey(name string) string {
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:4])
}

// HandleReply acts on one message or button press from the lead.
func (d *Dispatcher) HandleReply(ctx context.Context, rep notify.Reply) {
	reply := func(s string) { d.send(ctx, notify.Message{Text: s}) }
	// about answers in the bead's thread.
	about := func(r *Repo, bead, s string) {
		d.send(ctx, notify.Message{Text: s, Thread: notify.Tag(r.Name, bead)})
	}
	if rep.Data != "" {
		p := strings.Split(rep.Data, "|")
		if len(p) == 3 && p[0] == "plan" {
			reply("Planning moved to the terminal: what a plan filed waits in the Backlog; select a bead with factory select <id>.")
			return
		}
		if len(p) == 4 && p[0] == "ans" && d.repo(p[1]) != nil {
			// A button sent before questions had ids: which one it answers is unknown.
			about(d.repo(p[1]), p[2], notify.Tag(p[1], p[2])+": that button is from an older message; reply to this one with what to do.")
			return
		}
		if len(p) != 5 || p[0] != "ans" {
			return
		}
		r := d.repoByKey(p[1])
		if r == nil {
			return
		}
		id, qid, choice := p[2], p[3], p[4]
		switch choice {
		case "stop":
			about(r, id, d.stop(ctx, r, id, qid))
		case "more":
			d.more(ctx, r, id, qid)
		default: // "ok", or an option's letter from Tell me more
			about(r, id, d.choose(ctx, r, id, qid, choice))
		}
		return
	}
	text := strings.TrimSpace(rep.Text)
	cmd := strings.Fields(text + " ")[0]
	switch cmd {
	case "/status":
		reply(Status(ctx, d.Global, d.Control, d.Repos, d.Now()))
		return
	case "/pause":
		reply(Pause(d.Control, d.Repos, true))
		return
	case "/resume":
		reply(Pause(d.Control, d.Repos, false))
		return
	case "/drop":
		if name, bead, ok := notify.ParseTag(rep.ReplyTo); ok && d.repo(name) != nil {
			about(d.repo(name), bead, d.drop(ctx, d.repo(name), bead))
		} else {
			reply("Reply /drop to a message about a bead.")
		}
		return
	}
	if name, bead, ok := notify.ParseTag(rep.ReplyTo); ok && d.repo(name) != nil && text != "" {
		about(d.repo(name), bead, d.answer(ctx, d.repo(name), bead, text))
		return
	}
	// A new message (not a reply) is not planned here.
	if text != "" && rep.ReplyTo == "" && !strings.HasPrefix(text, "/") {
		reply("I plan only in the terminal now: run factory plan in the repo, then select the beads it files with factory select <id>.")
	}
}

func (d *Dispatcher) repo(name string) *Repo {
	for _, r := range d.Repos {
		if r.Name == name {
			return r
		}
	}
	return nil
}

func (d *Dispatcher) repoByKey(key string) *Repo {
	for _, r := range d.Repos {
		if repoKey(r.Name) == key {
			return r
		}
	}
	return nil
}

// choose answers the bead's question with the option the lead pressed on
// Telegram (Choose), in Telegram's words.
func (d *Dispatcher) choose(ctx context.Context, r *Repo, id, qid, choice string) string {
	tag := notify.Tag(r.Name, id)
	step, msg, err := Choose(ctx, r, id, qid, choice)
	if err != nil {
		return fmt.Sprintf("%s: %v", tag, err)
	}
	if step == pipeline.ChoiceNote || step == pipeline.ChoiceNoted {
		return tag + ": " + msg + " Once you have, reply to this message, and the bead goes back to work with your words."
	}
	return msg
}

// Choose answers the bead's question with the option the lead pressed: "ok"
// for the recommended one, or a letter; qid is the question the option was
// shown with, so a press on an older question is refused. An option that
// asks the lead to act first or closes the bead does not reopen it
// (pipeline.Choose).
func Choose(ctx context.Context, r *Repo, id, qid, choice string) (pipeline.ChoiceStep, string, error) {
	b, s, err := r.question(ctx, id, qid)
	if err != nil {
		return 0, "", err
	}
	c, ok := pipeline.Choose(s, choice)
	if !ok {
		return 0, "", fmt.Errorf("the question has no option %s any more; say what to do", choice)
	}
	switch c.Step {
	case pipeline.ChoiceNoted:
		return c.Step, "noted already.", nil
	case pipeline.ChoiceNote:
		u := beads.Update{IfStatus: "blocked", Status: "blocked", State: pipeline.Step(s, pipeline.Event{At: time.Now(), Answer: c.Text})}
		if err := chosen(ctx, r, b, u, c.Text); err != nil {
			return 0, "", err
		}
		return c.Step, "noted; it waits for you.", nil
	case pipeline.ChoiceHold:
		u := beads.Update{IfStatus: "blocked", Status: "blocked", Remove: []string{beads.NeedsHuman}}
		if err := chosen(ctx, r, b, u, c.Text); err != nil {
			return 0, "", err
		}
		return c.Step, fmt.Sprintf("%s is yours: it stays blocked and nothing runs on it. When you are done, close it, or set it open (bd update %s --status open) for the factory to go on from %s.",
			notify.Tag(r.Name, id), id, strings.TrimPrefix(b.Stage(), "stage:")), nil
	case pipeline.ChoiceClose:
		_ = r.BD.Comment(ctx, id, "", "The lead closed it: "+c.Why)
		msg, err := Drop(ctx, r, id)
		return c.Step, msg, err
	}
	msg, err := answer(ctx, r, id, c.Text, c.Grant)
	return c.Step, msg, err
}

// chosen writes u, the lead's choice text that does not reopen bead b, in a
// write guarded on b still being blocked, then leaves the choice as a comment.
func chosen(ctx context.Context, r *Repo, b *beads.Bead, u beads.Update, text string) error {
	if err := r.BD.Update(ctx, b.ID, "", u); err != nil {
		if errors.Is(err, beads.ErrGuard) {
			return errors.New("not waiting on you any more: answered already?")
		}
		return err
	}
	_ = r.BD.Comment(ctx, b.ID, "", text)
	_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: events.Answered, Detail: oneLine(text, 120)})
	return nil
}

// stop drops the bead from a Stop button, once it has checked that the bead
// still waits on the lead and the button is not stale.
func (d *Dispatcher) stop(ctx context.Context, r *Repo, id, qid string) string {
	if _, _, err := r.waiting(ctx, id, qid); err != nil {
		return fmt.Sprintf("%s: %v", notify.Tag(r.Name, id), err)
	}
	return d.drop(ctx, r, id)
}

// more is Tell me more: the question in full, with a button for each
// option. It changes nothing; the bead keeps waiting.
func (d *Dispatcher) more(ctx context.Context, r *Repo, id, qid string) {
	b, s, err := r.question(ctx, id, qid)
	if err != nil {
		d.send(ctx, notify.Message{Text: fmt.Sprintf("%s: %v", notify.Tag(r.Name, id), err), Thread: notify.Tag(r.Name, id)})
		return
	}
	q := s.Question
	n := notify.Notice{Kind: notify.Decision, Repo: r.Name, Bead: id, Title: b.Title, Line: q.Ask,
		Body: strings.Split(strings.TrimSpace(q.OptionsText()), "\n")}
	for i := range q.Options {
		l := string(rune('A' + i))
		n.Options = append(n.Options, notify.Option{Label: l, Data: answerData(r.Name, id, q.ID, l)})
	}
	n.Options = append(n.Options, notify.Option{Label: "Stop", Data: answerData(r.Name, id, q.ID, "stop")})
	d.send(ctx, n.Message())
}

// waiting is a bead waiting on the lead and its state, provided qid, a
// button's question id, is the id of the bead's latest question: a button
// sent with another question is stale.
func (r *Repo) waiting(ctx context.Context, id, qid string) (*beads.Bead, pipeline.State, error) {
	b, err := r.BD.Show(ctx, id)
	if err != nil {
		return nil, pipeline.State{}, err
	}
	s, err := r.state(ctx, b)
	if err != nil {
		return nil, pipeline.State{}, err
	}
	if s.QuestionID() != qid {
		return nil, pipeline.State{}, errors.New("that question was already answered")
	}
	if !b.Has(beads.NeedsHuman) || b.Status != "blocked" {
		return nil, pipeline.State{}, fmt.Errorf("not waiting on you (status %s)", b.Status)
	}
	return b, s, nil
}

// question is waiting, provided a question was recorded on the bead: its
// state's Question is then set.
func (r *Repo) question(ctx context.Context, id, qid string) (*beads.Bead, pipeline.State, error) {
	b, s, err := r.waiting(ctx, id, qid)
	if err != nil {
		return nil, s, err
	}
	if s.Question == nil || s.Question.Proposal == "" {
		return nil, s, errors.New("no question was recorded; reply with what to do")
	}
	return b, s, nil
}

func (d *Dispatcher) answer(ctx context.Context, r *Repo, id, text string) string {
	msg, err := Answer(ctx, r, id, text)
	if err != nil {
		return fmt.Sprintf("%s: %v", notify.Tag(r.Name, id), err)
	}
	return msg
}

// Answer gives the bead the lead's answer and reopens it (also `factory
// answer`), in one write guarded on the bead still being blocked: a second
// press of the same answer finds it open and writes nothing. The answer is
// then left as a comment, for people.
func Answer(ctx context.Context, r *Repo, id, text string) (string, error) {
	return answer(ctx, r, id, text, "")
}

// answer is Answer, adding label grant (if any) to the bead in the same
// write: an option the factory carries out for the lead.
func answer(ctx context.Context, r *Repo, id, text, grant string) (string, error) {
	b, err := r.BD.Show(ctx, id)
	if err != nil {
		return "", err
	}
	if !b.Has(beads.NeedsHuman) || b.Status != "blocked" {
		return "", fmt.Errorf("not waiting on you (status %s)", b.Status)
	}
	s, err := r.state(ctx, b)
	if err != nil {
		return "", err
	}
	u := beads.Update{IfStatus: "blocked", Status: "open", Remove: []string{beads.NeedsHuman},
		State: pipeline.Step(s, pipeline.Event{At: time.Now(), Answer: text})}
	if grant != "" {
		u.Add = []string{grant}
	}
	if err := r.BD.Update(ctx, id, "", u); err != nil {
		if errors.Is(err, beads.ErrGuard) {
			return "", fmt.Errorf("not waiting on you any more: answered already?")
		}
		return "", err
	}
	_ = r.BD.Comment(ctx, id, "", text)
	_ = r.Log.Add(events.Event{Bead: id, Title: b.Title, Event: events.Answered, Detail: oneLine(text, 120)})
	return notify.Tag(r.Name, id) + " answered; back to work.", nil
}

// drop is the lead's drop: /drop, an escalation's Stop button. It only
// writes the request on the bead, in one update; the tick carries it out
// (dropRequested), in the goroutine that claims, so it never races a claim.
func (d *Dispatcher) drop(ctx context.Context, r *Repo, id string) string {
	tag := notify.Tag(r.Name, id)
	b, step, err := requestDrop(ctx, r, id, func(b *beads.Bead) bool { return d.runOf(r, b) != nil })
	switch {
	case err != nil:
		return tag + ": " + err.Error()
	case step == pipeline.DropClosed:
		return tooLateToDrop(tag, b)
	case step == pipeline.DropStopRun:
		return fmt.Sprintf("%s: drop under way; stopping its run %s.", tag, b.Assignee)
	case step == pipeline.DropWaitRun:
		return fmt.Sprintf("%s: drop under way; it waits for %s to let go of the bead.", tag, b.Assignee)
	}
	return tag + ": drop under way."
}

// Drop is factory drop: the lead's drop from the terminal. It writes the
// same request as /drop, for the dispatcher to carry out. A closed bead is
// no error: the message says why it cannot be dropped.
func Drop(ctx context.Context, r *Repo, id string) (string, error) {
	tag := notify.Tag(r.Name, id)
	// Only the dispatcher knows its live runs; here only DropClosed matters.
	b, step, err := requestDrop(ctx, r, id, func(*beads.Bead) bool { return false })
	if err != nil {
		return "", err
	}
	if step == pipeline.DropClosed {
		return tooLateToDrop(tag, b), nil
	}
	when := "on its next tick"
	if !Running() {
		when = "when factory run starts"
	}
	return tag + ": drop requested; the dispatcher drops it " + when + ".", nil
}

// requestDrop reads bead id and, unless it is closed, writes the lead's drop
// request on it in one update and logs drop.requested when it was not already
// requested. live says whether a claim is a live run of the caller. It
// returns the bead as read and what DropRequest decided.
func requestDrop(ctx context.Context, r *Repo, id string, live func(*beads.Bead) bool) (*beads.Bead, pipeline.DropStep, error) {
	b, err := r.BD.Show(ctx, id)
	if err != nil {
		return nil, 0, err
	}
	step := pipeline.DropRequest(b, live(b))
	if step == pipeline.DropClosed {
		return b, step, nil
	}
	if err := r.BD.Update(ctx, id, "", beads.Update{Add: []string{beads.DropRequested}}); err != nil {
		return nil, 0, err
	}
	if !b.Has(beads.DropRequested) {
		_ = r.Log.Add(events.Event{Bead: id, Title: b.Title, Event: events.DropRequested, Detail: b.Stage()})
	}
	return b, step, nil
}

// tooLateToDrop says why closed bead b, tagged tag, cannot be dropped.
func tooLateToDrop(tag string, b *beads.Bead) string {
	switch pipeline.ClosedAs(b.CloseReason) {
	case pipeline.ClosedMerged:
		return tag + " already merged: too late to drop it."
	case pipeline.ClosedDropped:
		return tag + " is already dropped."
	}
	return tag + " is already closed: " + oneLine(b.CloseReason, 160)
}

// dropBead is the one drop step: close the bead's PR with a comment if it
// is open, remove the workspace and branches, take the beads it blocks out of
// the queue (unreadyDependents), close the bead as dropped for why, and strip
// its pipeline labels: those the next tick does not need to retry the drop
// before the close, the rest after (pipeline.DropLabelsSplit). A PR that
// merged first is closed out as merged instead, and dropped is false; unless
// stateErr says v.State was not read, as the close-out would file none of its
// follow-ups: then the bead is left alone, request and all, and the lead told
// (unreadable). Each step can run twice, and the bead closes last, so a drop
// that stopped halfway is finished by the next one. dependents are the lines
// for the lead's notice about the beads it blocks, none when it blocks
// nothing open.
func (d *Dispatcher) dropBead(ctx context.Context, r *Repo, v pipeline.View, stateErr error, why string) (dropped bool, dependents []string, err error) {
	b, pr := v.Bead, v.PR
	if pr != nil && pr.State == github.PROpen {
		if err := r.GH.ClosePR(ctx, pr.Number, "Closed: the bead "+b.ID+" was dropped ("+why+")."); err != nil {
			// It may have merged under us: read it again.
			if pr, err2 := r.GH.PR(ctx, pr.URL); err2 == nil && pr.State == github.PRMerged {
				v.PR = pr
			} else {
				return false, nil, err
			}
		}
	}
	if _, ok := pipeline.DropPR(v.PR, why).(pipeline.PostMerge); ok {
		if stateErr != nil {
			d.unreadable(ctx, r, b, stateErr)
			return false, nil, nil
		}
		return false, nil, d.mergedFirst(ctx, r, v)
	}
	branch, link := "bead/"+b.ID, ""
	if pr != nil {
		branch, link = pr.HeadRefName, pr.URL
	}
	if err := d.removeBead(ctx, r, b.ID, branch); err != nil {
		d.logf("%s %s: cleanup: %v", r.Name, b.ID, err)
	}
	dependents, err = d.unreadyDependents(ctx, r, b)
	if err != nil {
		return false, nil, err
	}
	before, after := pipeline.DropLabelsSplit(b)
	if len(before) > 0 {
		if err := r.BD.Update(ctx, b.ID, actorDispatcher, beads.Update{Remove: before}); err != nil {
			return false, nil, err
		}
	}
	if err := r.BD.Close(ctx, b.ID, actorDispatcher, pipeline.DroppedReason(why)); err != nil {
		return false, nil, err
	}
	if len(after) > 0 {
		if err := r.BD.Update(ctx, b.ID, actorDispatcher, beads.Update{Remove: after}); err != nil {
			d.logf("%s %s: strip labels: %v", r.Name, b.ID, err)
		}
	}
	_ = r.Log.Add(events.Event{Bead: b.ID, Title: b.Title, Event: events.BeadClosed, Detail: "dropped", Link: link})
	return true, dependents, nil
}

// unreadyDependents takes stage:implement off each bead that b blocks and
// nothing has started (pipeline.DropDependent), in a write guarded on it
// still being open and unassigned, while b is still open and so still blocks
// them. A dependent claimed in between is left as it is. Each put-back is
// logged (events.BeadUnreadied), so a retry of a drop that failed later still
// names it. It returns a line for each bead put back and each left, for the
// lead to re-plan or drop.
func (d *Dispatcher) unreadyDependents(ctx context.Context, r *Repo, b *beads.Bead) ([]string, error) {
	blocked, err := r.BD.Blocks(ctx, b.ID)
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, x := range blocked {
		dep, err := r.BD.Show(ctx, x.ID)
		if err != nil {
			return nil, err
		}
		step := pipeline.DropDependent(dep, r.Log.Seen(dep.ID, events.BeadUnreadied, b.ID))
		putBack := fmt.Sprintf("Not ready any more, as it builds on this: %s %q", dep.ID, dep.Title)
		switch step {
		case pipeline.DependentUnreadied:
			lines = append(lines, putBack)
		case pipeline.DependentUnready:
			// bd's guards need a field to write: the status, unchanged.
			u := beads.Update{IfAssignee: beads.Ptr(""), IfStatus: "open", Status: "open", Remove: []string{beads.StageImplement}}
			switch err := r.BD.Update(ctx, dep.ID, actorDispatcher, u); {
			case errors.Is(err, beads.ErrGuard):
				step = pipeline.DependentLeave // claimed since it was read
			case err != nil:
				return nil, err
			default:
				if err := r.Log.Add(events.Event{Bead: dep.ID, Title: dep.Title, Event: events.BeadUnreadied, Detail: b.ID}); err != nil {
					d.logf("%s %s: log: %v", r.Name, dep.ID, err)
				}
				lines = append(lines, putBack)
			}
		}
		if step == pipeline.DependentLeave {
			where := strings.TrimSpace(strings.TrimPrefix(dep.Stage(), "stage:") + " " + dep.Status)
			if dep.Assignee != "" {
				where += ", held by " + dep.Assignee
			}
			lines = append(lines, fmt.Sprintf("Left as it is (%s): %s %q", where, dep.ID, dep.Title))
		}
	}
	if len(lines) > 0 {
		lines = append(lines, "Re-plan or drop them.")
	}
	return lines, nil
}

// mergedFirst closes out a bead whose PR merged before its drop: the drop
// request goes, and the lead hears why on that write, so once; then
// postMerge, which a later tick finishes if it stops halfway.
func (d *Dispatcher) mergedFirst(ctx context.Context, r *Repo, v pipeline.View) error {
	b := v.Bead
	if b.Has(beads.DropRequested) {
		if err := r.BD.Update(ctx, b.ID, actorDispatcher, beads.Update{Remove: []string{beads.DropRequested}}); err != nil {
			return err
		}
		d.send(ctx, notify.Message{Thread: notify.Tag(r.Name, b.ID),
			Text: notify.Tag(r.Name, b.ID) + " merged before the drop could close its PR " + v.PR.URL + ", so it was not dropped."})
	}
	d.postMerge(ctx, r, v)
	return nil
}

// Pause sets or clears the pause switch. Running agents finish their bead.
func Pause(ctrl config.ControlFile, repos []*Repo, on bool) string {
	if _, err := ctrl.Update(func(c *config.Control) {
		c.Paused = on
		if !on {
			c.Limits = nil // the lead knows the limit was reset
		}
	}); err != nil {
		return err.Error()
	}
	ev, msg := events.FactoryResumed, "Resumed: new runs start again."
	if on {
		ev, msg = events.FactoryPaused, "Paused: no new runs. Running agents finish their current bead."
	}
	for _, r := range repos {
		_ = r.Log.Add(events.Event{Event: ev, Detail: "by the lead"})
	}
	return msg
}

// leadItem is one thing that needs the lead, with the one action it needs.
type leadItem struct {
	Bead, Title string
	Action      string // "answer" or "merge #N"
	Detail      string // the question's first line, for an answer
	Link        string
}

// renderNeedsYou is the section that opens Status.
func renderNeedsYou(items []leadItem) string {
	if len(items) == 0 {
		return "Nothing needs you\n"
	}
	actionW, beadW := 0, 0
	for _, it := range items {
		actionW = max(actionW, len(it.Action))
		beadW = max(beadW, len(it.Bead))
	}
	var b strings.Builder
	b.WriteString("Needs you\n")
	for _, it := range items {
		fmt.Fprintf(&b, "  %-*s %-*s %q", actionW, it.Action, beadW, it.Bead, it.Title)
		if it.Detail != "" {
			fmt.Fprintf(&b, ": %s", it.Detail)
		}
		if it.Link != "" {
			fmt.Fprintf(&b, "  %s", it.Link)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// needsYou lists what waits on the lead in one repo: beads blocked on a
// question, and the PR at the head of the merge line when it is ready and
// auto-merge is off (the same two cases the lead is notified about).
func (r *Repo) needsYou(ctx context.Context, all []beads.Bead, autoMerge bool, now time.Time) []leadItem {
	var items []leadItem
	var merge []pipeline.View
	for i := range all {
		b := &all[i]
		switch {
		case b.Has(beads.DropRequested):
			// listed as dropping: nothing to answer or merge any more
		case b.Has(beads.NeedsHuman):
			it := leadItem{Bead: b.ID, Title: b.Title, Action: "answer"}
			if s, err := r.state(ctx, b); err == nil {
				it.Link = s.PR
				if s.Question != nil {
					it.Detail = oneLine(s.Question.Proposal, 160)
				}
			}
			items = append(items, it)
		case b.Stage() == beads.StageMerge && b.Status == "open" && !autoMerge:
			if v, err := r.observe(ctx, b, true); err == nil && v.PR != nil {
				merge = append(merge, v)
			}
		}
	}
	if len(merge) == 0 {
		return items
	}
	mainCI, _, age, _ := r.mainChecks(ctx, now) // unread: red PRs wait, as in a tick
	for i := range merge {
		merge[i].Main, merge[i].MainAge = mainCI, age
	}
	acts := pipeline.MergeLine(merge, nil, r.policy(autoMerge), now)
	for _, v := range merge {
		if _, ok := pipeline.Final(acts[v.Bead.ID]).(pipeline.ReadyToMerge); ok {
			items = append(items, leadItem{Bead: v.Bead.ID, Title: v.Bead.Title,
				Action: fmt.Sprintf("merge #%d", v.PR.Number), Link: v.PR.URL})
		}
	}
	return items
}

// Status opens with what needs the lead, then describes live runs and the
// merge line. It reads beads, GitHub and the control state, so the CLI and the
// bot share it, each with its clock's now. The caller loads each repo's
// branch rules first (LoadRules).
func Status(ctx context.Context, g *config.Global, ctrl config.ControlFile, repos []*Repo, now time.Time) string {
	var b strings.Builder
	if c, err := ctrl.Load(); err == nil {
		state := "running"
		switch {
		case !Running():
			state = "stopped (no factory run)"
		case c.Paused:
			state = "paused"
		}
		var limits []string
		for s, l := range pipeline.InForce(c.Limits, now) {
			limits = append(limits, s+" usage limit until "+l.Until.Local().Format("Mon 15:04"))
		}
		slices.Sort(limits)
		if len(limits) > 0 {
			state += "; " + strings.Join(limits, ", ")
		}
		fmt.Fprintf(&b, "factory: %s, cap %d, auto-merge %v\n", state, c.Cap, g.AutoMerge)
	}
	var items []leadItem
	var rest strings.Builder
	for _, r := range repos {
		fmt.Fprintf(&rest, "\n%s\n", r.Name)
		all, err := r.BD.List(ctx, "open,in_progress,blocked", "")
		if err != nil {
			fmt.Fprintf(&rest, "  bd unavailable: %v\n", err)
			continue
		}
		// The beads the tick reads for busy areas, with a working run's.
		holders := pipeline.AreaHolders(all)
		// The tick drops deferred beads too, so they show while dropping.
		deferred, err := r.BD.List(ctx, "deferred", beads.DropRequested)
		if err != nil {
			fmt.Fprintf(&rest, "  bd unavailable: %v\n", err)
			continue
		}
		all = append(all, deferred...)
		items = append(items, r.needsYou(ctx, all, g.AutoMerge, now)...)
		rank := map[string]int{}
		for i, s := range beads.Stages {
			rank[s] = i // sorted high first: merge first, implement last
		}
		slices.SortStableFunc(all, func(a, b beads.Bead) int {
			return cmp.Or(cmp.Compare(rank[b.Stage()], rank[a.Stage()]), strings.Compare(a.ID, b.ID))
		})
		// Only the beads bd ready returns can start (startRuns); the rest of the
		// queue waits on an open blocker. If the query fails, all count as queued.
		isReady := map[string]bool{}
		ready, readyErr := r.BD.Ready(ctx, []string{beads.StageImplement, beads.StageChanges, beads.StageReview})
		for _, x := range ready {
			isReady[x.ID] = true
		}
		queued, depWait, unplanned, selectable := 0, 0, 0, 0
		areaWait := map[string]int{} // area -> beads that wait on its holder
		for _, x := range all {
			stage := x.Stage()
			if pipeline.Unplanned(&x) && !x.Has(beads.DropRequested) {
				unplanned++ // follow-ups, flaky checks, discovered: not planned yet
			}
			if x.Has(beads.Ready) && x.Stage() == "" && x.Status != "closed" {
				selectable++
			}
			if !x.Has(beads.DropRequested) && (!pipeline.Dispatchable(&x) || x.Has(beads.NeedsHuman)) {
				continue // a bead waiting on the lead is in the section above
			}
			state := statusWord(&x)
			pr := ""
			if s, err := r.state(ctx, &x); err == nil {
				pr = s.PR
			}
			if state == "queued" && pr == "" { // not started: counted, not listed
				switch {
				case readyErr == nil && !isReady[x.ID]:
					depWait++
				case pipeline.AreaWait(&x, holders) != "":
					areaWait[x.Area()]++
				default:
					queued++
				}
				continue
			}
			fmt.Fprintf(&rest, "  %-8s %-9s %-14s %q", strings.TrimPrefix(stage, "stage:"), state, x.ID, x.Title)
			if pr != "" {
				fmt.Fprintf(&rest, "  %s", pr)
			}
			rest.WriteString("\n")
		}
		if queued > 0 {
			fmt.Fprintf(&rest, "  %d more bead(s) waiting for an agent slot\n", queued)
		}
		if depWait > 0 {
			fmt.Fprintf(&rest, "  %d bead(s) waiting on a dependency\n", depWait)
		}
		for _, a := range slices.Sorted(maps.Keys(areaWait)) {
			fmt.Fprintf(&rest, "  %d bead(s) waiting on area:%s, held by %s\n", areaWait[a], a, holders[a])
		}
		if selectable > 0 {
			fmt.Fprintf(&rest, "  %d bead(s) ready in the Backlog, waiting for you to select them (factory select <id>)\n", selectable)
		}
		if unplanned > 0 {
			fmt.Fprintf(&rest, "  %d bead(s) with no stage, waiting for planning\n", unplanned)
		}
	}
	out := b.String() + "\n" + renderNeedsYou(items) + rest.String()
	return strings.TrimSpace(out)
}

// statusWord says what a pipeline bead is doing now: the lead asked to drop
// it (dropping), an agent is working on it, someone holds it by hand (a
// claim, or blocked without a question), it waits to start (queued: Status
// splits these into waiting for an agent slot and waiting on a dependency), or it waits on CI or the merge line (waiting). A bead waiting on
// the lead is not in the list.
func statusWord(b *beads.Bead) string {
	switch {
	case b.Has(beads.DropRequested):
		return "dropping"
	case b.Status == "in_progress" && strings.HasPrefix(b.Assignee, runrec.RunPrefix):
		return "working"
	case b.Status == "in_progress":
		return "held:" + b.Assignee
	case b.Status == "blocked":
		return "held"
	}
	switch b.Stage() {
	case beads.StageImplement, beads.StageChanges, beads.StageReview:
		return "queued"
	}
	return "waiting"
}
