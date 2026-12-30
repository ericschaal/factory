package pipeline

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/events"
)

// The six states a bead is in, as the board shows them: refinement shapes
// it, the lead decides what only they can (Needs you), it waits shaped
// (Later) or in the queue (Queued), the factory builds it, and it is Done.
// Every other fact about it, such as the step of a build or what it waits
// on, is a detail (Signal).
const (
	ColNeedsYou = "needs-you"
	ColShaping  = "shaping"
	ColLater    = "later"
	ColQueued   = "queued"
	ColBuilding = "building"
	ColDone     = "done"
)

// Columns are the board's columns in order.
var Columns = []string{ColNeedsYou, ColShaping, ColLater, ColQueued, ColBuilding, ColDone}

// DoneFor is how long a closed bead stays in Done.
const DoneFor = 7 * 24 * time.Hour

// Column is the state bead b, with state s, is in at now; dropFailed says a
// drop of it failed. "" is none: epics are only names on their beads, and a
// bead closed longer than DoneFor has left the board, unless it is in a state
// Lifecycle refuses. A shaped bead must
// carry its full text (ListFull or Show), so its bar is checked whole.
func Column(b *beadtype.Bead, s State, dropFailed bool, now time.Time) string {
	switch {
	case b.Type == "epic":
		return ""
	case dropFailed, b.Has(beadtype.NeedsHuman) && !b.Has(beadtype.DropRequested),
		illegal(b, s) != "":
		return ColNeedsYou
	case b.Status == beadtype.StatusClosed && now.Sub(closedAt(b)) > DoneFor:
		return ""
	case b.Status == beadtype.StatusClosed:
		return ColDone
	case s.PlanEdit != nil && s.PlanEdit.Conflict != "":
		return ColNeedsYou
	case b.Has(PlanEditPending):
		return ColShaping
	}
	switch b.Stage() {
	case "":
	case beadtype.StageImplement:
		if b.Assignee == "" {
			return ColQueued
		}
		return ColBuilding
	case beadtype.StageChanges, beadtype.StageCI, beadtype.StageReview, beadtype.StageMerge:
		return ColBuilding
	default:
		return ""
	}
	switch {
	case s.ReplanFailed != "", len(s.Planning) > 0, Shaped(b) && !joins(b):
		return ColNeedsYou
	case b.Status == beadtype.StatusDeferred, b.Has(beadtype.SetAside), Shaped(b):
		return ColLater
	}
	return ColShaping
}

// illegal is why Lifecycle refuses bead b, with state s, when it does.
func illegal(b *beadtype.Bead, s State) string {
	if _, err := Lifecycle(LifecycleInput{Bead: *b, State: s}); err != nil {
		return err.Error()
	}
	return ""
}

// joins reports whether shaped bead b joins the queue on its turn without
// the lead: no risk left to approve, no branch to adopt, and a spec that
// still meets the bar.
func joins(b *beadtype.Bead) bool {
	if !Queueable(b) {
		return false
	}
	_, err := QueueStage(b)
	return err == nil
}

// ErrStale refuses the lead's move on a bead that changed since they saw
// it (Seen).
var ErrStale = errors.New("it changed since you saw it")

// BoardCovered is a risk a bead's goal covers, as the board shows it: the
// lead's words for the risk, the goal's id and the goal's words quoted.
type BoardCovered struct {
	Risk  string `json:"risk"`
	Goal  string `json:"goal"`
	Quote string `json:"quote"`
}

// BoardBead is a bead as the board shows it.
type BoardBead struct {
	Usage       *UsageTotals `json:"usage,omitempty"`
	ID          string       `json:"id"`
	Title       string       `json:"title"`
	Type        string       `json:"type"`
	Priority    int          `json:"priority"`
	Source      string       `json:"source,omitempty"`
	SourceMeans string       `json:"sourceMeans,omitempty"`
	From        *Ref         `json:"from,omitempty"`
	FromPR      string       `json:"fromPR,omitempty"`
	Size        string       `json:"size,omitempty"`
	Column      string       `json:"column"`
	Risks       []string     `json:"risks,omitempty"` // the lead's words for the risks it names

	FromPRNumber          string `json:"fromPRNumber,omitempty"`
	FromPRSource          string `json:"fromPRSource,omitempty"`
	FromDescriptionUnread bool   `json:"fromDescriptionUnread,omitempty"`
	FromOriginRead        bool   `json:"fromOriginRead,omitempty"`

	// ToApprove are the lead's words for the risks it names that they have
	// not approved yet.
	ToApprove []string `json:"toApprove,omitempty"`
	// Covered are the risks it names that need no yes: its goal covers them.
	Covered  []BoardCovered `json:"covered,omitempty"`
	Waiting  bool           `json:"waiting,omitempty"`  // it waits for the lead's answer
	Dropping bool           `json:"dropping,omitempty"` // the lead asked to drop it
	// DropFailed: a drop of it failed, and it is still being dropped.
	DropFailed bool   `json:"dropFailed,omitempty"`
	Holder     string `json:"holder,omitempty"` // the run or person holding it
	Ready      bool   `json:"ready,omitempty"`  // the planner judged it ready
	// Shaped: it is shaped (Shaped), so it joins the queue by itself unless
	// it names a risk or adopts a branch.
	Shaped bool `json:"shaped,omitempty"`
	// SetAside: the lead said Not now to it, so it waits for them to queue
	// it even when shaped.
	SetAside bool   `json:"setAside,omitempty"`
	Parent   string `json:"parent,omitempty"` // its epic
	Epic     string `json:"epic,omitempty"`   // its epic's title
	// Questions counts the planner's questions waiting for the lead.
	// Replanning: the planner is replanning it with the lead's answers;
	// ReplanFailed is why the latest replan failed.
	Questions    int            `json:"questions,omitempty"`
	PlanQuestion *BoardQuestion `json:"planQuestion,omitempty"`
	Replanning   bool           `json:"replanning,omitempty"`
	ReplanFailed string         `json:"replanFailed,omitempty"`
	// Owner is whose turn a bead with no stage is (Owner).
	Owner string `json:"owner,omitempty"`
	// Signal is the one thing the board says about it, and Needs that it
	// waits on the lead: those go first, and only those stand out.
	Signal string `json:"signal,omitempty"`
	Tone   string `json:"tone,omitempty"`
	Needs  bool   `json:"needs,omitempty"`
	// Created is when it was filed.
	Created time.Time `json:"-"`
	// Updated is when it last changed, to show the latest Done first.
	Updated time.Time `json:"updated"`
	// MeetsBar: it meets the bar, so the lead may put it in the queue now
	// (Queue it, or Approve when it has risks to approve). Seen is its
	// content as the board showed it; a move or guarded drop with another
	// Seen is refused. NotWhy says why a ready bead cannot be queued.
	MeetsBar bool   `json:"meetsBar,omitempty"`
	Seen     string `json:"seen,omitempty"`
	NotWhy   string `json:"notWhy,omitempty"`
	// CanQueue: the lead may Queue it (DecideQueue), in Later or Shaping, or
	// in Needs you only to adopt its branch; ShapeFirst, when Queue it asks
	// refinement to shape it first. CanLater: the lead may say Not now.
	CanQueue   bool `json:"canQueue,omitempty"`
	ShapeFirst bool `json:"shapeFirst,omitempty"`
	CanLater   bool `json:"canLater,omitempty"`
	// StaleLater: a Backlog bead in Later untouched for StaleLaterFor.
	StaleLater bool `json:"staleLater,omitempty"`
	// WaitsOn are the open beads this bead waits on (blocks links), and Unlocks
	// are the open beads waiting on it.
	WaitsOn []Ref `json:"waitsOn,omitempty"`
	Unlocks []Ref `json:"unlocks,omitempty"`
	// Goal is the brief's goal refinement rated it as serving (GoalOf).
	Goal string `json:"goal,omitempty"`
	// Urgent: refinement rated it urgent (Urgent).
	Urgent bool `json:"urgent,omitempty"`
	// Place is a Queued bead's 1-based place in StartOrder (BoardPlaces); a
	// bead that waits on an open bead has none.
	Place int    `json:"place,omitempty"`
	Stage string `json:"stage,omitempty"`
	// AtMerge identifies beads in the merge line.
	AtMerge bool   `json:"atMerge,omitempty"`
	Rework  string `json:"rework,omitempty"`
	Rounds  int    `json:"rounds,omitempty"`
	Items   int    `json:"items,omitempty"`
	PR      string `json:"pr,omitempty"`
	// Question is what it asks while it waits for the lead's answer.
	Question *BoardQuestion `json:"question,omitempty"`
	// Illegal is why its labels and status are a state no move makes.
	Illegal string `json:"-"`

	planEditConflict string
}

// The stages of a Building bead.
const (
	BuildBuild  = "build"
	BuildCI     = "ci"
	BuildReview = "review"
	BuildMerge  = "merge"
)

func buildStage(b *beadtype.Bead, s State) (stage, rework string, rounds, items int) {
	current := b.Stage()
	review := s.ReviewOf(s.PR)
	rounds, items = review.Changes, len(review.Items)
	switch {
	case current == beadtype.StageMerge,
		current == beadtype.StageChanges && s.Changes == ChangesUpdate && review.Verdict == contract.VerdictMerge:
		stage = BuildMerge
	case current == beadtype.StageReview:
		stage = BuildReview
	case current == beadtype.StageCI,
		current == beadtype.StageChanges && (s.Changes == ChangesCI || s.Changes == ChangesUpdate):
		stage = BuildCI
	case current == beadtype.StageChanges, current == beadtype.StageImplement && b.Assignee != "":
		stage = BuildBuild
	}

	if current == beadtype.StageChanges {
		switch s.Changes {
		case ChangesReview:
			rework = "Fixing"
			if items == 1 {
				rework = "Fixing 1 item"
			} else if items > 1 {
				rework = fmt.Sprintf("Fixing %d items", items)
			}
		case ChangesCI:
			rework = "Fixing CI"
		case ChangesUpdate:
			rework = "Updating branch"
		}
	}
	return stage, rework, rounds, items
}

// Signal tones.
const (
	ToneAct   = "act"   // the lead can move it on: it is ready
	ToneAsk   = "ask"   // a question for the lead
	ToneAlarm = "alarm" // it waits on the lead because something went wrong
	ToneQuiet = "quiet" // the factory is on it
)

// Signal is the one detail the board says about bead b, shown as v: what
// waits on the lead first, then what the factory is doing with it. needs
// is whether it waits on the lead.
func Signal(b *beadtype.Bead, v BoardBead) (signal, tone string, needs bool) {
	switch {
	case v.Column == ColDone:
		return "", "", false
	case v.Dropping && v.DropFailed && v.Illegal != "":
		return "Drop failed · " + v.Illegal, ToneAlarm, true
	case v.Dropping && v.DropFailed:
		return "Drop failed", ToneAlarm, true
	case v.Illegal != "":
		return v.Illegal, ToneAlarm, true
	case v.Dropping:
		return "Dropping", ToneQuiet, false
	case v.planEditConflict != "":
		return "Plan edit conflict · " + v.planEditConflict, ToneAlarm, true
	case b.Has(PlanEditPending):
		return "Applying plan edit", ToneQuiet, false
	case v.Waiting:
		return "Answer needed", ToneAlarm, true
	case v.ReplanFailed != "":
		return "Replan failed", ToneAlarm, true
	case v.Questions == 1:
		return "1 question", ToneAsk, true
	case v.Questions > 1:
		return fmt.Sprintf("%d questions", v.Questions), ToneAsk, true
	case v.Column == ColNeedsYou && len(v.ToApprove) == 1:
		return "Approve · 1 risk", ToneAct, true
	case v.Column == ColNeedsYou && len(v.ToApprove) > 1:
		return fmt.Sprintf("Approve · %d risks", len(v.ToApprove)), ToneAct, true
	case v.Column == ColNeedsYou && v.CanQueue:
		return "Queue it to adopt its branch", ToneAct, true
	case v.Column == ColNeedsYou && v.NotWhy != "":
		return "Spec falls short", ToneAlarm, true
	case v.Replanning:
		return "With the planner", ToneQuiet, false
	case v.StaleLater:
		return "Not now · 2+ weeks", ToneQuiet, false
	case v.Column == ColLater && v.SetAside:
		return "You said not now", ToneQuiet, false
	case v.Column == ColLater && v.Shaped:
		return "Waits for room", ToneQuiet, false
	case v.Column == ColShaping && b.Has(QueueRequest):
		return "You queued it · once shaped", ToneQuiet, false
	}
	if v.Column == ColBuilding && v.Rework != "" {
		return v.Rework, ToneQuiet, false
	}
	switch b.Stage() {
	case beadtype.StageImplement:
		if b.Assignee != "" {
			return "Implementing", ToneQuiet, false
		}
	case beadtype.StageChanges:
		return "Making changes", ToneQuiet, false
	case beadtype.StageCI:
		return "In CI", ToneQuiet, false
	case beadtype.StageReview:
		return "In review", ToneQuiet, false
	case beadtype.StageMerge:
		return "Merging", ToneQuiet, false
	}
	return "", "", false
}

// Board is b as the board shows it in column col at now. b must carry its
// full text (ListFull or Show) when it is ready, deferred, set aside or
// waits on the lead, so that QueueStage checks the whole bar and Seen is the
// hash Queue, Approve and guarded Drop compare. The question is there only
// while the bead waits for the lead, so an answer to it is never late.
func Board(b *beadtype.Bead, col string, now time.Time) BoardBead {
	s, _, err := LoadState(b) // an unreadable state shows no questions
	return boardWith(b, col, s, err == nil, now)
}

// BoardFromBrief builds a card whose follow-up description has not been read.
func BoardFromBrief(b *beadtype.Bead, col string, now time.Time) BoardBead {
	v := Board(b, col, now)
	v.FromDescriptionUnread = SourceOf(b) == beadtype.FollowUp
	return v
}

// boardWith is Board with b's state s; readable says s could be read.
func boardWith(b *beadtype.Bead, col string, s State, readable bool, now time.Time) BoardBead {
	v := BoardBead{ID: b.ID, Title: b.Title, Type: b.Type, Priority: b.Priority, Column: col, Risks: beadtype.RiskWords(b.Labels),
		Waiting: b.Status != beadtype.StatusClosed && b.Has(beadtype.NeedsHuman), Dropping: b.Has(beadtype.DropRequested), Holder: b.Assignee,
		Ready: b.Has(beadtype.Ready), Shaped: Shaped(b), SetAside: b.Has(beadtype.SetAside), Parent: b.Parent, Created: b.CreatedAt, Updated: b.UpdatedAt,
		Goal: GoalOf(b), Urgent: Urgent(b), Illegal: illegal(b, s)}
	v.setSource(b)
	if s.PlanEdit != nil {
		v.planEditConflict = s.PlanEdit.Conflict
	}
	v.ToApprove = beadtype.RiskWords(riskLabels(beadtype.Unapproved(b.Labels)))
	for _, c := range CoveredRisks(b, s) {
		words := beadtype.RiskWords(riskLabels([]string{string(c.Risk)}))
		v.Covered = append(v.Covered, BoardCovered{Risk: strings.Join(words, ""), Goal: c.Goal, Quote: c.Quote})
	}
	for _, l := range b.Labels {
		if size, ok := strings.CutPrefix(l, "size:"); ok {
			v.Size = size
		}
	}
	switch col {
	case ColNeedsYou:
		v.Seen = Hash(b)
	case ColBuilding:
		v.AtMerge = b.Stage() == beadtype.StageMerge
		if readable {
			v.Stage, v.Rework, v.Rounds, v.Items = buildStage(b, s)
			v.PR = s.PR
		} else {
			v.Stage, _, _, _ = buildStage(b, State{})
		}
	}
	if q := s.Question; v.Waiting && q != nil && q.Proposal != "" {
		bq := boardQuestion(*q)
		bq.ID = s.QuestionID()
		v.Question = &bq
	}
	backlog := unstaged(b, col)
	if backlog {
		v.Questions, v.Replanning, v.ReplanFailed, v.Owner = len(s.Planning), b.Has(beadtype.Replan), s.ReplanFailed, Owner(b, s)
		if v.Questions == 1 && !v.Replanning && !s.lastPlanRound() {
			q := boardQuestion(s.Planning[0])
			v.PlanQuestion = &q
		}
		if readable && StaleLater(b, s, now) {
			v.StaleLater, v.Seen = true, Hash(b)
		}
		v.CanLater = b.Status != beadtype.StatusDeferred && !v.SetAside && Replannable(b) == nil && !b.Has(beadtype.DropRequested)
		// Queue it on a shaped bead allows the risks it names, so in Later it
		// needs no Approve first; in Needs you a risk is approved instead.
		if m, err := DecideQueue(b, s); readable && err == nil &&
			(col == ColLater || col == ColShaping || col == ColNeedsYou && m.Stage != "" && len(v.ToApprove) == 0 && b.Adopts() != "") {
			v.CanQueue, v.ShapeFirst, v.Seen = true, m.Request, Hash(b)
		}
	}
	if backlog && v.Ready {
		if _, err := QueueStage(b); err != nil {
			v.NotWhy = err.Error()
		} else {
			v.MeetsBar, v.Seen = true, Hash(b)
		}
	}
	v.Signal, v.Tone, v.Needs = Signal(b, v)
	return v
}

// A closed bead with leftover questions can still appear in Needs you.
// It has left the backlog even when it never had a stage.
func unstaged(b *beadtype.Bead, col string) bool {
	return b.Status != beadtype.StatusClosed && b.Stage() == "" && col != ColDone && col != ""
}

const pullRequestURL = `https?://[A-Za-z0-9.-]+(?::[0-9]+)?/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/pull/[0-9]+`

var (
	flakyOriginPR     = regexp.MustCompile(`^CI check "(?:[^"\\]|\\.)*" failed on (` + pullRequestURL + `) at `)
	originPR          = regexp.MustCompile(`^` + pullRequestURL + `$`)
	describedOriginPR = regexp.MustCompile(`(?m)^(?:Escaped from |Follow-up from (?:the review of )?)(` + pullRequestURL + `|(?:PR )?#[0-9]+)(?:[ :.,)]|$)`)
)

const (
	prFromDescription = "description"
	prFromOrigin      = "origin"
)

func (v *BoardBead) setSource(b *beadtype.Bead) {
	source := SourceOf(b)
	for _, entry := range beadtype.Sources {
		if entry.Name == string(source) {
			v.Source, v.SourceMeans = entry.Tag, entry.Means
			break
		}
	}
	if id := OriginID(b); id != "" {
		v.From = &Ref{ID: id}
	}
	if source == beadtype.FollowUp {
		if match := describedOriginPR.FindStringSubmatch(b.Description); match != nil {
			v.FromPR = strings.TrimPrefix(match[1], "PR ")
		} else if match := flakyOriginPR.FindStringSubmatch(b.Description); match != nil {
			v.FromPR = match[1]
		}
		if v.FromPR != "" {
			v.FromPRSource = prFromDescription
			if strings.HasPrefix(v.FromPR, "#") {
				v.FromPRNumber = v.FromPR
			}
		}
	}
}

// OriginID returns the bead from which b was discovered.
func OriginID(b *beadtype.Bead) string {
	for _, dep := range b.Dependencies {
		if dep.Type == "discovered-from" && dep.DependsOn != "" {
			return dep.DependsOn
		}
	}
	return ""
}

func (v *BoardBead) SetOrigin(b *beadtype.Bead) {
	s, _, err := LoadState(b)
	v.setOrigin(&Ref{ID: b.ID, Title: b.Title}, s.PR, err == nil)
}

func (v *BoardBead) SetOriginFromBoard(seen BoardBead) {
	pr := ""
	if seen.FromPRSource == prFromOrigin {
		pr = seen.FromPR
	}
	v.setOrigin(seen.From, pr, seen.FromOriginRead)
}

func (v *BoardBead) setOrigin(origin *Ref, pr string, read bool) {
	if v.From == nil || origin == nil || v.From.ID != origin.ID {
		return
	}
	v.From = origin
	v.FromOriginRead = read
	if v.FromPRSource == prFromDescription && v.FromPRNumber == "" {
		return
	}
	v.FromPR = v.FromPRNumber
	v.FromPRSource = ""
	if v.FromPRNumber != "" {
		v.FromPRSource = prFromDescription
	}
	if read && originPR.MatchString(pr) &&
		(v.FromPRNumber == "" || strings.HasSuffix(pr, "/"+v.FromPRNumber[1:])) {
		v.FromPR = pr
		v.FromPRSource = prFromOrigin
	}
}

// boardLinks builds the open-bead blocks graph from all: for each open
// (non-closed, non-epic) bead, the open beads it waits on and the open beads
// that wait on it.
func boardLinks(all []beadtype.Bead) (open map[string]beadtype.Bead, waitsOn, unlocks map[string][]Ref) {
	open = make(map[string]beadtype.Bead, len(all))
	for _, b := range all {
		if b.Status == beadtype.StatusClosed || b.Type == "epic" {
			continue
		}
		open[b.ID] = b
	}
	waitsOn = map[string][]Ref{}
	unlocks = map[string][]Ref{}
	// A bead being dropped neither waits on nor unlocks anything.
	for _, b := range open {
		if b.Has(beadtype.DropRequested) {
			continue
		}
		seen := map[string]bool{}
		for _, dep := range b.Dependencies {
			if dep.Type != "blocks" || dep.DependsOn == b.Parent || dep.DependsOn == b.ID || seen[dep.DependsOn] {
				continue
			}
			target, ok := open[dep.DependsOn]
			if !ok || target.Has(beadtype.DropRequested) {
				continue
			}
			seen[dep.DependsOn] = true
			waitsOn[b.ID] = append(waitsOn[b.ID], Ref{ID: target.ID, Title: target.Title})
			unlocks[target.ID] = append(unlocks[target.ID], Ref{ID: b.ID, Title: b.Title})
		}
	}
	cmpRef := func(a, b Ref) int {
		ba, bb := open[a.ID], open[b.ID]
		return cmp.Or(
			cmp.Compare(ba.Priority, bb.Priority),
			ba.CreatedAt.Compare(bb.CreatedAt),
			cmp.Compare(a.ID, b.ID),
		)
	}
	for id := range waitsOn {
		slices.SortFunc(waitsOn[id], cmpRef)
	}
	for id := range unlocks {
		slices.SortFunc(unlocks[id], cmpRef)
	}
	return open, waitsOn, unlocks
}

// BeadLinks returns the open beads id waits on and the open beads that wait on
// it, from the blocks links among open beads in all.
func BeadLinks(id string, all []beadtype.Bead) (waitsOn, unlocks []Ref) {
	_, w, u := boardLinks(all)
	return w[id], u[id]
}

// BoardDeps fills the dependency links and resolves origins, preferring the
// later provenance reads over the listing.
func BoardDeps(board []BoardBead, all, provenance []beadtype.Bead) []BoardBead {
	res := slices.Clone(board)
	open, waitsOn, unlocks := boardLinks(all)
	byID := make(map[string]*beadtype.Bead, len(all)+len(provenance))
	for i := range all {
		byID[all[i].ID] = &all[i]
	}
	for i := range provenance {
		byID[provenance[i].ID] = &provenance[i]
	}
	for i := range res {
		if from := res[i].From; from != nil {
			if origin := byID[from.ID]; origin != nil {
				res[i].SetOrigin(origin)
			}
		}
		res[i].WaitsOn = waitsOn[res[i].ID]
		res[i].Unlocks = unlocks[res[i].ID]
		if res[i].Created.IsZero() {
			res[i].Created = open[res[i].ID].CreatedAt
		}
	}
	return res
}

// BoardPlaces fills each Queued bead's Place, from the beads in all. A bead
// that waits on an open bead (WaitsOn, so call it after BoardDeps) cannot
// start, so it has no place.
func BoardPlaces(board []BoardBead, all []beadtype.Bead) []BoardBead {
	res := slices.Clone(board)
	byID := make(map[string]*beadtype.Bead, len(all))
	for i := range all {
		byID[all[i].ID] = &all[i]
	}
	var queued []*beadtype.Bead
	at := map[string]int{}
	for i, v := range res {
		if b, ok := byID[v.ID]; ok && v.Column == ColQueued && len(v.WaitsOn) == 0 {
			queued = append(queued, b)
			at[v.ID] = i
		}
	}
	slices.SortStableFunc(queued, StartOrder)
	for n, b := range queued {
		res[at[b.ID]].Place = n + 1
	}
	return res
}

// Ref names another bead.
type Ref struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// BoardQuestion is the question a waiting bead asks the lead, with its
// options lettered as Choose reads them.
type BoardQuestion struct {
	ID       string        `json:"id"`
	Ask      string        `json:"ask"`
	Proposal string        `json:"proposal"`
	Why      string        `json:"why"`
	Pick     string        `json:"pick"`
	Options  []BoardOption `json:"options"`
}

// BoardOption is one answer to a BoardQuestion.
type BoardOption struct {
	Letter      string `json:"letter"`
	Choice      string `json:"choice"`
	Consequence string `json:"consequence"`
	// Waits: the lead acts first, so the bead keeps waiting for them.
	Waits bool `json:"waits,omitempty"`
	// Then: picking it sets the bead for later or closes it
	// (contract.ThenPark, contract.ThenClose) rather than sending it back to an agent.
	Then string `json:"then,omitempty"`
}

// Entry is one line of a bead's history: an event or a comment.
type Entry struct {
	Time   time.Time `json:"time"`
	Who    string    `json:"who,omitempty"`
	What   string    `json:"what"`
	Detail string    `json:"detail,omitempty"`
	Link   string    `json:"link,omitempty"`
}

// BeadDetail is one bead in full, as the board's panel shows it.
type BeadDetail struct {
	Runs []UsageRun `json:"runs,omitempty"`
	BoardBead
	Description string `json:"description,omitempty"`
	Acceptance  string `json:"acceptance,omitempty"`
	Design      string `json:"design,omitempty"`
	Parent      *Ref   `json:"parent,omitempty"`
	Children    []Ref  `json:"children,omitempty"`
	// Planning are the planner's questions, and Answers what the lead last
	// sent it, kept while the planner has not replanned with it.
	Planning []BoardQuestion `json:"planning,omitempty"`
	Answers  string          `json:"answers,omitempty"`
	// NotReplannable is why the lead cannot send the planner answers now,
	// "" when they can.
	NotReplannable string `json:"notReplannable,omitempty"`
	// LastRound: the planner has asked as many rounds as it may, so only an
	// answer that sets the bead for later or closes it goes through
	// (PlanSend).
	LastRound bool `json:"lastRound,omitempty"`
	// PlannerSince is when the planner started on the lead's answers, zero
	// while they wait for a run slot (PlannerSince).
	PlannerSince time.Time `json:"plannerSince,omitzero"`
	// Hash is the bead as the panel shows it, for a replan sent from it.
	Hash    string  `json:"hash,omitempty"`
	History []Entry `json:"history,omitempty"`
}

// Detail is b in full in column col at now, with its state s; title names the
// other beads it refers to.
func Detail(b *beadtype.Bead, col string, s State, now time.Time, title func(id string) string) BeadDetail {
	d := BeadDetail{BoardBead: boardWith(b, col, s, true, now), Description: b.Description, Acceptance: b.AcceptanceCriteria,
		Design: b.Design}
	d.PR = s.PR
	if b.Parent != "" {
		d.Parent = &Ref{ID: b.Parent, Title: title(b.Parent)}
	}
	if col == ColNeedsYou {
		d.Hash = d.Seen
	}
	if unstaged(b, col) {
		for _, q := range s.Planning {
			d.Planning = append(d.Planning, boardQuestion(q))
		}
		d.Answers, d.Hash, d.LastRound = s.Answer, Hash(b), len(s.Planning) > 0 && s.lastPlanRound()
	}
	if err := Replannable(b); err != nil {
		d.NotReplannable = err.Error()
	}
	return d
}

func boardQuestion(q contract.Question) BoardQuestion {
	bq := BoardQuestion{Ask: q.Ask, Proposal: q.Proposal, Why: q.Why, Pick: q.Pick}
	for i, o := range q.Options {
		bq.Options = append(bq.Options, BoardOption{Letter: string(rune('A' + i)), Choice: o.Choice,
			Consequence: o.Consequence, Waits: o.Lead == contract.LeadActs, Then: o.Then})
	}
	return bq
}

// Replannable says why the lead cannot send bead b's planner answers, nil
// when they can: only a Backlog bead nobody holds, and not an epic, which
// is planned through its beads.
func Replannable(b *beadtype.Bead) error {
	switch {
	case b.Has(PlanEditPending):
		return errPlanEditPending
	case b.Type == "epic":
		return errors.New("an epic is planned through its beads")
	case b.Status == beadtype.StatusClosed:
		return errors.New("it is closed")
	case b.Stage() != "":
		return errors.New("it is queued or being built; only dropping it is left")
	case b.Assignee != "":
		return fmt.Errorf("%s holds it", b.Assignee)
	case b.Has(beadtype.Replan):
		return errors.New("the planner is replanning it already")
	}
	return nil
}

// LeadAnswer is the lead's answer to one of the planner's questions: "ok"
// for the recommendation, an option's letter, or their own words.
type LeadAnswer struct {
	Choice string `json:"choice"`
	Text   string `json:"text"`
}

// ReplanAnswer renders the lead's answers to the planner's questions qs,
// in order, and their note, as the planner reads them. An answer may be
// left out (no choice, no words), but not all of them with no note, unless
// the planner asked nothing: then it is "", and the lead only sends the
// bead to the planner.
func ReplanAnswer(qs []contract.Question, as []LeadAnswer, note string) (string, error) {
	if len(as) > len(qs) {
		return "", fmt.Errorf("%d answers to %d questions; look again", len(as), len(qs))
	}
	var b strings.Builder
	for i, a := range as {
		q := qs[i]
		var ans string
		switch t := strings.TrimSpace(a.Text); {
		case a.Choice == "ok":
			o, _ := q.Choice(q.Pick)
			ans = "OK, as you recommend: " + o.Choice
		case a.Choice != "":
			o, ok := q.Choice(a.Choice)
			if !ok {
				return "", fmt.Errorf("question %d has no option %s", i+1, a.Choice)
			}
			ans = a.Choice + ") " + o.Choice
		case t != "":
			ans = t
		default:
			continue
		}
		fmt.Fprintf(&b, "%d. %s\n   %s\n", i+1, strings.Join(strings.Fields(q.Ask), " "), ans)
	}
	if n := strings.TrimSpace(note); n != "" {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(n + "\n")
	}
	switch {
	case b.Len() == 0 && len(qs) == 0:
		return "", nil
	case b.Len() == 0:
		return "", errors.New("answer a question or say what to change")
	}
	return "The lead's answers for the planner:\n\n" + b.String(), nil
}

// Send is what the lead's send on a Backlog bead does.
type Send struct {
	// Then is "" to send the bead to the planner, with Answer (which may be
	// "": plan it with nothing new), or contract.ThenPark or ThenClose, done
	// at once, with no planner round.
	Then   string
	Answer string
	// Why is the option that sets it for later or closes it, in the lead's
	// words.
	Why string
}

// PlanSend decides what the lead's answers as to the planner's questions qs
// and their note do, after rounds sends with answers. An option that closes
// the bead wins over one that sets it for later, and either over the
// rest; the planner asks at most contract.MaxPlanRounds times.
func PlanSend(qs []contract.Question, as []LeadAnswer, note string, rounds int) (Send, error) {
	var send Send
	for i, a := range as {
		if i >= len(qs) {
			break
		}
		letter := a.Choice
		if letter == "ok" {
			letter = qs[i].Pick
		}
		o, ok := qs[i].Choice(letter)
		if !ok || o.Then == "" || send.Then == contract.ThenClose {
			continue
		}
		send.Then, send.Why = o.Then, o.Choice
	}
	if send.Then != "" {
		return send, nil
	}
	text, err := ReplanAnswer(qs, as, note)
	if err != nil {
		return Send{}, err
	}
	if text != "" && rounds >= contract.MaxPlanRounds {
		return Send{}, fmt.Errorf("the planner has asked %d times already; say not now, drop it, or plan it with the planner in your terminal", rounds)
	}
	return Send{Answer: text}, nil
}

// PlannerSince is when the planner started on the lead's latest answers,
// from a bead's events oldest first; zero when it has not started, or has
// ended.
func PlannerSince(evs []Entry) time.Time {
	var since time.Time
	for _, e := range evs {
		switch e.What {
		case events.ReplanStarted:
			since = e.Time
		case events.ReplanAsked, events.ReplanEnded:
			since = time.Time{}
		}
	}
	return since
}

// said is an event in the lead's words.
var said = map[string]string{
	events.BeadFiled: "Filed", events.BeadSelected: "You queued it", events.BeadQueued: "Joined the queue", events.QueueAsked: "You queued it, to join once shaped", events.BeadApproved: "You approved its risks", events.BeadLeveled: "Priority computed", events.BeadUncovered: "Its goal no longer covers a risk", events.RunStarted: "A run started",
	events.RunEnded: "The run ended", events.BranchPushed: "Pushed its branch", events.PROpened: "Opened a PR",
	events.CIPassed: "CI passed", events.CIFailed: "CI failed", events.CIPending: "CI running", events.CIRerun: "CI ran again",
	events.CIRestart: "CI restarted", events.CINone: "No CI checks", events.CIWaiting: "CI waits for your approval", events.ReviewVerdict: "Reviewed",
	events.ReviewStale: "The review is out of date", events.PRConflict: "The PR conflicts", events.PRUpdated: "Updated the PR",
	events.PRMissing: "The PR is missing", events.PRMerged: "Merged", events.BeadClosed: "Closed", events.Escalated: "Asked you",
	events.Answered: "You answered", events.AnswerVoided: "Your answer was withdrawn",
	events.HandedUp: "Handed up to the advanced models", events.BeadReshaped: "Sent back to Shaping", events.BeadRespecced: "Its spec changed: back to Shaping", events.RunRetried: "Ran again",
	events.RunCrashed: "The run crashed", events.ReadyToMerge: "Ready to merge", events.MergeQueued: "Queued to merge",
	events.MergePending: "Merging", events.MergeRefused: "The merge was refused", events.MergeStuck: "The merge is stuck",
	events.MergeHeld: "Merges held", events.StateUnreadable: "Its state could not be read", events.DropRequested: "You asked to drop it",
	events.DropFailed: "Dropping failed", events.BeadUnreadied: "No longer ready", events.RefineStarted: "Refinement started",
	events.RefineMove: "Refined", events.RefineEnded: "Refinement ended", events.RefineNotes: "Refinement notes",
	events.ReplanAsked: "Sent to the planner", events.ReplanStarted: "The planner started", events.BeadParked: "Not now",
	events.ReplanEnded: "The planner ended", events.RunProblem: "The run reported a problem",
	events.BugEscaped: "Traced to a merged PR",
}

// History is a bead's events, in the lead's words, and its comments, newest
// first. An event that only repeats a comment written with it, as an
// answer's does, is left out.
func History(evs, comments []Entry) []Entry {
	out := slices.Clone(comments)
	for _, e := range evs {
		if !slices.ContainsFunc(comments, func(c Entry) bool {
			return e.Detail != "" && strings.HasPrefix(strings.Join(strings.Fields(c.Detail), " "), strings.TrimSuffix(e.Detail, "…")) &&
				c.Time.Sub(e.Time).Abs() < time.Minute
		}) {
			if w, ok := said[e.What]; ok {
				e.What = w
			}
			out = append(out, e)
		}
	}
	slices.SortStableFunc(out, func(a, b Entry) int { return b.Time.Compare(a.Time) })
	return out
}

// riskLabels are the labels of the named risks.
func riskLabels(names []string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = beadtype.RiskLabel(n)
	}
	return out
}
