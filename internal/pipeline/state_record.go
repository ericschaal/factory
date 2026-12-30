package pipeline

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/runrec"
)

// stepRecord keeps what any record may carry, whoever wrote it.
func stepRecord(s State, d *runrec.Doc, at time.Time) State {
	s.Updated = at
	if d.PR != "" && d.PR != s.PR {
		s.PR, s.ObservedPaths = d.PR, nil
	}
	if d.Question != nil {
		s.Question = d.Question
	}
	if d.Skill == runrec.SkillPlan {
		s.Planning, s.ReplanFailed = d.Planning, ""
	}
	if d.WritesSpec() {
		s.Covered = d.Covered
	}
	if len(d.Discovered) > 0 {
		m := maps.Clone(s.Discovered)
		if m == nil {
			m = map[string]string{}
		}
		for _, f := range d.Discovered {
			m[strings.ToLower(f.Title)] = f.ID
		}
		s.Discovered = m
	}
	if d.Skill == runrec.SkillDispatch && d.Mode == runrec.ModeReplan {
		s.ReplanFailed = d.Handoff
	}
	return s
}

// stepAttempt counts how the run the record is about ended: the failures
// and infra interruptions in a row, the session an interruption left to
// resume, and whether the lead's answer was handed on.
func stepAttempt(s State, d *runrec.Doc) State {
	dispatcher := d.Skill == runrec.SkillDispatch
	interrupted := dispatcher && d.Mode == runrec.ModeInterrupted
	infra := s.Infra
	s.Infra = 0
	if interrupted && d.Infra {
		s.Infra = infra + 1
	}
	s.Stopped = nil
	if interrupted && d.Session != "" && d.Model != "" {
		s.Stopped = &Stopped{Model: d.Model, Session: d.Session}
	}
	switch {
	case dispatcher && (d.Mode == runrec.ModeCrash || d.Mode == runrec.ModeTimeout):
		s.Failures++
		s.FailedModel = d.Model
	case interrupted:
	default:
		s.Failures, s.FailedModel = 0, ""
	}
	// A hand-up hands nothing on either: the next run still owes the
	// lead's answer.
	if !dispatcher && !handedUp(d) {
		s.Answer = ""
	}
	return s
}

// handedUp reports whether the record is an implement run's hand-up.
func handedUp(d *runrec.Doc) bool {
	return d.Implement != nil && d.Implement.Outcome.Kind == contract.OutcomeAdvanced
}

func stepImplement(s State, d *runrec.Doc) State {
	up := handedUp(d)
	// An escalation or a hand-up hands nothing on: the next run still
	// owes the review items, CI failures or update.
	if d.Outcome != beadtype.NeedsHuman && !up {
		s.Changes = ""
	}
	s.HandedUp = ""
	if up {
		s.HandedUp = d.Implement.Outcome.Advanced
	}
	if d.Implement != nil && d.Implement.Outcome.Kind == contract.OutcomeReshape && d.Outcome != beadtype.NeedsHuman {
		s.Reshaped = strings.TrimSpace(d.Implement.Outcome.Reshape)
	}
	a := &Author{Model: d.Model, Head: d.Head}
	if d.Implement != nil {
		if d.Outcome == beadtype.StageCI && d.Implement.Outcome.Kind == contract.OutcomeDone {
			s.ObservedPaths = d.ObservedPaths
		}
		a.Flaky = d.Implement.Outcome.Flaky
		if d.Session != "none" {
			a.Session = d.Session
		}
	}
	s.Author = a
	if d.Model != "" && d.Model != "none" && !slices.Contains(s.Authors, d.Model) {
		s.Authors = append(s.Authors, d.Model)
	}
	return s
}

func stepDispatch(s State, d *runrec.Doc) State {
	switch d.Mode {
	case runrec.ModeCrash, runrec.ModeTimeout, runrec.ModeInterrupted:
	case runrec.ModeModel:
		// Asked before any run: the run after the answer still owes them.
	case runrec.ModeRerun:
		s.Reruns = stepRerun(s.Reruns, d)
	case runrec.ModeMergeTry:
		s.Merges = stepMerge(s.Merges, d)
	case runrec.ModeStalled:
		s.Merges = stepStalled(s.Merges, d)
	case runrec.ModeCI:
		s.Changes = ChangesCI
	case runrec.ModeUpdate:
		s.Changes = ChangesUpdate
	default:
		s.Changes = ""
	}
	if d.Mode == runrec.ModeNoPR && d.Outcome == beadtype.StageImplement {
		s.NoPR = true
		s.ObservedPaths = nil
	}
	return s
}

func stepReview(r Review, d *runrec.Doc, at time.Time) Review {
	if d.PR == "" || d.Review == nil || !d.Review.Reviewed() {
		return r
	}
	if r.PR != d.PR {
		r = Review{PR: d.PR}
	}
	rr := d.Review
	r.Verdict, r.Head, r.Items = rr.Verdict, d.Head, rr.Items
	switch rr.Verdict {
	case contract.VerdictChanges:
		r.Changes++
	case contract.VerdictMerge:
		if r.Since.IsZero() {
			r.Since = at
		}
	}
	for _, it := range rr.Items {
		r.LastItem = max(r.LastItem, it.N)
	}
	return r
}

func stepRerun(r Reruns, d *runrec.Doc) Reruns {
	if d.Rerun == nil || d.Head == "" {
		return r
	}
	if r.Head != d.Head {
		r = Reruns{Head: d.Head}
	}
	r.Requested, r.Links = d.Ended, d.Rerun.Links
	switch d.Rerun.Kind {
	case RerunInfra:
		r.Infra++
	case RerunFlaky:
		r.Flaky = d.Rerun
		r.Flakies++
	}
	return r
}

func stepMerge(m Merges, d *runrec.Doc) Merges {
	if d.MergeTry == nil || d.Head == "" {
		return m
	}
	if m.Head != d.Head {
		m = Merges{Head: d.Head}
	}
	m.Count++
	if m.First.IsZero() {
		m.First = d.Ended
	}
	m.Last, m.Refused = d.Ended, d.MergeTry.Refused
	return m
}

// stepStalled counts a CI restart, at the head it left; the question to the
// lead only keys the group to its head, for the answer to start over.
func stepStalled(m Merges, d *runrec.Doc) Merges {
	if d.Head == "" {
		return m
	}
	if m.Head != d.Head {
		m = Merges{Head: d.Head}
	}
	if d.Outcome != beadtype.NeedsHuman {
		m.Restarts++
		m.Since = d.Ended
	}
	return m
}

// stepFound adds the beads found (once per title) and marks the flaky rerun
// at the record's head confirmed, or takes out the beads filed.
func stepFound(s State, d *runrec.Doc) State {
	has := func(bs []runrec.Bead, title string) bool {
		return slices.ContainsFunc(bs, func(b runrec.Bead) bool { return b.Title == title })
	}
	if d.Mode == runrec.ModeFiled {
		s.Found = slices.DeleteFunc(slices.Clone(s.Found), func(b runrec.Bead) bool { return has(d.Found, b.Title) })
		return s
	}
	if d.Head != "" && s.Reruns.Head == d.Head {
		s.Reruns.Confirmed = true
	}
	for _, b := range d.Found {
		if !has(s.Found, b.Title) {
			s.Found = append(s.Found, b)
		}
	}
	return s
}
