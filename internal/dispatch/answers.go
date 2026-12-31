package dispatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/filelock"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
)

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
		msg, err := closeChoice(ctx, r, id, c.Why)
		return c.Step, msg, err
	}
	msg, err := answer(ctx, r, id, c.Text, c.Grants, c.To)
	return c.Step, msg, err
}

// closeChoice requests the drop of bead id for the lead's close option, whose
// text is why, and replies as Drop does. The bead's history gets the choice
// only when this call recorded the request, so a refused or repeated request
// leaves no comment; a comment that fails leaves the request standing.
func closeChoice(ctx context.Context, r *Repo, id, why string) (string, error) {
	msg, recorded, err := dropReply(ctx, r, id, "")
	if err != nil {
		return "", err
	}
	if recorded {
		r.leadComment(ctx, id, "The lead closed it: "+why)
	}
	return msg, nil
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
// for the lead.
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

// answered commits the answer with the bead update.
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
	r.leadEvent(ev)
	r.leadComment(ctx, b.ID, text)
	return nil
}

func (r *Repo) leadEvent(ev events.Event) {
	if err := r.Log.Add(ev); err != nil {
		logger := slog.With("repo", r.Name)
		if ev.Bead != "" {
			logger = logger.With("bead", ev.Bead)
		}
		logger.Warn("write the lead's event", "event", ev.Event, "error", err)
	}
}

// leadComment leaves the lead's answer or reason on bead id as a comment, for
// people. The write it explains is committed already, so a failure is only
// logged.
func (r *Repo) leadComment(ctx context.Context, id, text string) {
	if err := r.BD.Comment(ctx, id, "", text); err != nil {
		slog.Warn("write the lead's comment", "repo", r.Name, "bead", id, "error", err)
	}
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
