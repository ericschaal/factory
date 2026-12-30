package dispatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/filelock"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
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
			reply("Planning moved to the terminal: what a plan files goes to the Backlog, and refinement queues it; one that names a risk waits for your factory approve <id>.")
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
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return
	}
	cmd := fields[0]
	switch cmd {
	case "/status":
		reply(Status(ctx, d.Global(), d.Control, d.Repos, d.Now()))
		return
	case "/pause":
		reply(Pause(d.Control, d.Repos, true))
		return
	case "/resume":
		reply(Pause(d.Control, d.Repos, false))
		d.wake()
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
		reply("I plan only in the terminal now: run factory plan in the repo, and refinement queues the beads it files; one that names a risk waits for your factory approve <id>.")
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
	if step == pipeline.ChoiceAnswer || step == pipeline.ChoiceClose {
		d.wake()
	}
	return msg
}

// Choose answers the bead's question with the option the lead pressed: "ok"
// for the recommended one, or a letter; qid is the question the option was
// shown with, so a press on an older question is refused. An option that
// asks the lead to act first or closes the bead does not reopen it
// (pipeline.Choose).
func Choose(ctx context.Context, r *Repo, id, qid, choice string) (pipeline.ChoiceStep, string, error) {
	unlock, err := r.lockAnswers(ctx)
	if err != nil {
		return 0, "", err
	}
	defer unlock()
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
		now := time.Now()
		u := beads.Update{Status: beads.StatusBlocked}
		s = pipeline.Step(s, pipeline.Event{At: now, Answer: c.Text})
		if err := answered(ctx, r, b, u, s, c.Text, now); err != nil {
			return 0, "", err
		}
		return c.Step, "noted; it waits for you.", nil
	case pipeline.ChoiceHold:
		u, s, err := lifecycleMove(b, s, pipeline.LifecycleAction{Kind: pipeline.MoveTakeOver})
		if err != nil {
			return 0, "", err
		}
		if err := answered(ctx, r, b, u, s, c.Text, time.Now()); err != nil {
			return 0, "", err
		}
		return c.Step, fmt.Sprintf("%s is yours: it stays blocked and nothing runs on it. When you are done, close it, or set it open (bd update %s --status open) for the factory to go on from %s.",
			notify.Tag(r.Name, id), id, strings.TrimPrefix(b.Stage(), "stage:")), nil
	case pipeline.ChoiceClose:
		_ = r.BD.Comment(ctx, id, "", "The lead closed it: "+c.Why)
		msg, err := Drop(ctx, r, id, "")
		return c.Step, msg, err
	}
	msg, err := answer(ctx, r, id, c.Text, c.Grants, c.To)
	return c.Step, msg, err
}

// answered commits the answer with the bead update. The caller holds the
// answers lock from reading b. The log and comment show the committed answer.
func answered(ctx context.Context, r *Repo, b *beads.Bead, u beads.Update, s pipeline.State, text string, at time.Time) error {
	history, err := r.answers(b.ID, s)
	if err != nil {
		return fmt.Errorf("load previous answers for %s: %w", b.ID, err)
	}
	s.LeadAnswers = history
	u.IfStatus, u.IfAssignee = beads.StatusBlocked, beads.Ptr(b.Assignee)
	u.State = pipeline.RecordLeadAnswer(s, text, at)
	if err := r.BD.Update(ctx, b.ID, "", u); err != nil {
		if errors.Is(err, beads.ErrGuard) {
			return errors.New("not waiting on you any more: answered already?")
		}
		return err
	}
	if r.onAnswerWritten != nil {
		r.onAnswerWritten(b.ID)
	}
	ev := events.Event{Time: at, Bead: b.ID, Title: b.Title, Event: events.Answered, Detail: pipeline.OneLine(text, 120), Text: text}
	if err := r.Log.Add(ev); err != nil {
		slog.Warn("write committed answer event", "repo", r.Name, "bead", b.ID, "error", err)
	}
	_ = r.BD.Comment(ctx, b.ID, "", text)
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
	b, s, err := r.read(ctx, id)
	if err != nil {
		return nil, pipeline.State{}, err
	}
	if s.QuestionID() != qid {
		return nil, pipeline.State{}, errors.New("that question was already answered")
	}
	if !b.Has(beads.NeedsHuman) || b.Status != beads.StatusBlocked {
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
	d.wake()
	return msg
}

// Answer gives the bead the lead's answer and reopens it (also `factory
// answer`), in one write guarded on the bead still being blocked: a second
// press of the same answer finds it open and writes nothing. The answer is
// then left as a comment, for people.
func Answer(ctx context.Context, r *Repo, id, text string) (string, error) {
	unlock, err := r.lockAnswers(ctx)
	if err != nil {
		return "", err
	}
	defer unlock()
	return answer(ctx, r, id, text, nil, "")
}

// answer is Answer, adding the labels grants to the bead and moving it to
// stage to (if any) in the same write: an option the factory carries out
// for the lead. The caller holds the repo's answers lock.
func answer(ctx context.Context, r *Repo, id, text string, grants []string, to string) (string, error) {
	b, err := r.BD.Show(ctx, id)
	if err != nil {
		return "", err
	}
	if !b.Has(beads.NeedsHuman) || b.Status != beads.StatusBlocked {
		return "", fmt.Errorf("not waiting on you (status %s)", b.Status)
	}
	s, err := r.state(ctx, b)
	if err != nil {
		return "", err
	}
	u, s, err := lifecycleMove(b, s, pipeline.LifecycleAction{Kind: pipeline.MoveAnswer, Grants: grants, To: to})
	if err != nil {
		return "", err
	}
	now := time.Now()
	s = pipeline.Step(s, pipeline.Event{At: now, Answer: text})
	if err := answered(ctx, r, b, u, s, text, now); err != nil {
		return "", err
	}
	return notify.Tag(r.Name, id) + " answered; back to work.", nil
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

// answers reads the event history only for beads whose answer history has
// yet to be stored in metadata.
func (r *Repo) answers(id string, s pipeline.State) ([]contract.LeadAnswer, error) {
	if s.LeadAnswers != nil {
		return s.LeadAnswers, nil
	}
	evs, err := r.Log.ReadBead(id)
	if err != nil {
		return nil, err
	}
	return pipeline.AnswerHistory(evs), nil
}

// lockAnswers takes repo r's lock on answering the lead's questions, held
// from reading a waiting bead to writing the answer, so two answers (one may
// come from `factory answer`, a process of its own) never both pass the
// check and record an answer only one of them applies. Release it with
// unlock.
func (r *Repo) lockAnswers(ctx context.Context) (unlock func(), err error) {
	f, err := filelock.LockContext(ctx, filepath.Join(runsDir(r), "answers.lock"))
	if err != nil {
		return nil, err
	}
	return func() { f.Close() }, nil
}
