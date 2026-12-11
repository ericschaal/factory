package pipeline

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/schema"
)

// The code audit reads what merged on a repo's default branch since the
// last commit it audited, and files at most AuditMax proposals as unready
// beads in that repo's backlog, for refinement to shape and rate like any
// found work. Its event-log entries are its only record: audit.started, and
// audit.ended with the commit it read, or why it failed.
const (
	// AuditMerges is how many merges, its own fixes aside, make an audit due.
	AuditMerges = 50
	// AuditRetry is how long the next audit waits after one that failed.
	AuditRetry = time.Hour
	// AuditMax caps the proposals one audit files.
	AuditMax = 3
	// AuditLabel marks the audit's beads.
	AuditLabel = "audit"
	// ActorAudit files the audit's beads, so refinement may close them as
	// the factory's own.
	ActorAudit = "factory-audit"
	// auditFailed starts the detail of an audit.ended that read nothing.
	auditFailed = "failed: "
)

// LastAudit is the last audit, as the event log shows it.
type LastAudit struct {
	// Started is when the newest audit started, ended or not.
	Started time.Time
	// Commit is the commit the newest successful audit read.
	Commit string
	// OK says the newest audit ended having read its commit. One that
	// failed, or never ended (a restart), is not OK.
	OK bool
	// Merged are the beads merged since the newest successful audit
	// started, in order: a merge during its run is past the commit it read.
	Merged []string
	// atStart is how many of Merged had merged when the newest audit
	// started.
	atStart int
}

// Next is l after e, the next event in the log.
func (l LastAudit) Next(e events.Event) LastAudit {
	switch e.Event {
	case events.AuditStarted:
		l.Started, l.OK, l.atStart = e.Time, false, len(l.Merged)
	case events.AuditEnded:
		if !strings.HasPrefix(e.Detail, auditFailed) && e.Detail != "" {
			l.Commit, l.OK, l.Merged = e.Detail, true, slices.Clone(l.Merged[l.atStart:])
			l.atStart = 0
		}
	case events.PRMerged:
		if e.Bead != "" {
			l.Merged = append(l.Merged, e.Bead)
		}
	}
	return l
}

// ReadLastAudit is the last audit in a repo's event log.
func ReadLastAudit(evs []events.Event) LastAudit {
	var l LastAudit
	for _, e := range evs {
		l = l.Next(e)
	}
	return l
}

// AuditFailedDetail is the detail of an audit.ended for a run that failed.
func AuditFailedDetail(why string) string { return auditFailed + why }

// AuditNow is what decides whether an audit starts.
type AuditNow struct {
	Fetched  bool // this tick's git fetch worked
	Paused   bool // paused or at a usage limit
	FreeSlot bool // a run slot is free
	Planning bool // a planning round (refinement, replan, audit) holds the repo
	Forced   bool // the lead asked for one (`factory audit`), whatever the merges
	Last     LastAudit
	Now      time.Time
}

// Possible is AuditDue before the audit's beads are read: false means no
// audit starts whatever they hold. An audit that did not end well waits
// AuditRetry from its start, so a usage limit or a bad answer does not
// spend a run every tick.
func (n AuditNow) Possible() bool {
	if !n.Fetched || n.Paused || !n.FreeSlot || n.Planning {
		return false
	}
	return n.Last.OK || n.Last.Started.IsZero() || n.Now.Sub(n.Last.Started) >= AuditRetry
}

// AuditDue says whether an audit starts now: it is possible, the lead
// forced it or AuditMerges beads merged since the last one that are not its
// own fixes, and none of
// its own beads is still open. own are the beads labelled AuditLabel, any
// status. A bead the lead set aside does not hold it, so the audit cannot
// chase its own tail and a proposal nobody wants does not stop it for good.
func AuditDue(n AuditNow, own []beadtype.Bead) bool {
	if !n.Possible() || AuditOpen(own) > 0 {
		return false
	}
	return n.Forced || AuditMerged(n.Last, own) >= AuditMerges
}

// AuditOpen counts the audit's beads that hold the next audit: not closed,
// and not set aside.
func AuditOpen(own []beadtype.Bead) int {
	n := 0
	for _, b := range own {
		if b.Status != beadtype.StatusClosed && !b.Has(beadtype.SetAside) {
			n++
		}
	}
	return n
}

// AuditMerged counts the merges since the last audit that were not the
// fix of one of its own beads.
func AuditMerged(l LastAudit, own []beadtype.Bead) int {
	mine := map[string]bool{}
	for _, b := range own {
		mine[b.ID] = true
	}
	n := 0
	for _, id := range l.Merged {
		if !mine[id] {
			n++
		}
	}
	return n
}

// AuditFinding is one proposal as the model reports it (plugin/skills/audit).
type AuditFinding struct {
	Title    string   `json:"title" desc:"What is wrong, in a sentence a person scanning the backlog understands."`
	Type     string   `json:"type" enum:"bug,task,chore" desc:"bug: code that behaves wrongly. task: a design or structure problem worth fixing. chore: dead code, drift between docs and code, and other cleanup."`
	Problem  string   `json:"problem" desc:"What is wrong and what it costs, in two to four sentences. No fix yet."`
	Evidence []string `json:"evidence" min:"1" desc:"Where it shows: each a file path with a line (internal/x/y.go:42) or a commit sha from the audited range, with a few words on what it shows there."`
	Proposal string   `json:"proposal" desc:"What to change, in one to three sentences; refinement writes the spec."`
}

// AuditAnswer is what the audit skill returns.
type AuditAnswer struct {
	Findings []AuditFinding `json:"findings" max:"3" desc:"The problems most worth fixing, the costliest first. None is a fine answer."`
}

// AuditSchema is the JSON Schema the audit's answer must match.
var AuditSchema = schema.For[AuditAnswer]()

// PlanAudit checks the model's answer and turns it into unready beads in
// the backlog, each naming the range it audited (from..to; from is "" on
// the first audit). A finding with a blank title, problem or proposal is
// dropped, with the reason in dropped. An answer that does not match
// AuditSchema, which caps the findings at AuditMax and asks evidence of
// each, is an error.
func PlanAudit(answer []byte, from, to string) (specs []beadtype.Spec, dropped []string, err error) {
	got, err := schema.Decode[AuditAnswer](answer)
	if err != nil {
		return nil, nil, fmt.Errorf("audit answer: %w", err)
	}
	for _, f := range got.Findings {
		if why := f.incomplete(); why != "" {
			dropped = append(dropped, fmt.Sprintf("%q: %s", f.Title, why))
			continue
		}
		specs = append(specs, beadtype.Spec{Title: clip(Defang(f.Title), 100), Type: f.Type, Priority: 3,
			Description: f.body(from, to), Labels: []string{AuditLabel}})
	}
	return specs, dropped, nil
}

func (f AuditFinding) incomplete() string {
	switch {
	case strings.TrimSpace(f.Title) == "":
		return "no title"
	case strings.TrimSpace(f.Problem) == "":
		return "no problem"
	case strings.TrimSpace(f.Proposal) == "":
		return "no proposal"
	}
	return ""
}

// body is a proposal's description: the problem, where it shows, what to
// change, and the range audited, so whoever shapes it sees the code as the
// audit read it.
func (f AuditFinding) body(from, to string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## Problem\n\n%s\n\n## Evidence\n\n", clip(Defang(f.Problem), 1200))
	for _, e := range f.Evidence {
		fmt.Fprintf(&b, "- %s\n", clip(Defang(strings.TrimSpace(e)), 300))
	}
	fmt.Fprintf(&b, "\n## Proposal\n\n%s\n\nAudited: ", clip(Defang(f.Proposal), 600))
	if from != "" {
		b.WriteString(from + "..")
	}
	b.WriteString(to)
	return b.String()
}
