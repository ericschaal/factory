package pipeline

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/events"
)

const (
	// RetroCostly is what a bead must cost in the window to count as friction
	// on cost alone.
	RetroCostly = 5.0
	// retroItems caps the summary the model reads.
	retroItems = 120
	// retroNotes caps indented note lines per item in the summary.
	retroNotes = 3
	// retroNoteLimit caps each indented note line in the summary.
	retroNoteLimit = 200
)

// friction are the events that count as friction on a bead or a repo. A
// review verdict counts only when it asks for changes.
var friction = map[string]bool{
	events.Escalated: true, events.RunRetried: true, events.RunCrashed: true, events.HandedUp: true, events.BeadReshaped: true,
	events.CIFailed: true, events.CIRerun: true, events.CIRestart: true, events.CINone: true,
	events.PRConflict: true, events.ReviewStale: true, events.DropRequested: true, events.DropFailed: true,
	events.MergeRefused: true, events.MergeStuck: true, events.MergeHeld: true, events.StateUnreadable: true,
	events.MainRed: true, events.MainUnreadable: true, events.MainStalled: true, events.RunProblem: true,
}

// noted are the friction events whose detail says why, in an agent's or the
// dispatcher's words: worth showing the model, from a public repo only.
var noted = map[string]bool{
	events.Escalated: true, events.HandedUp: true, events.BeadReshaped: true, events.RunRetried: true, events.RunCrashed: true,
	events.MergeRefused: true, events.DropFailed: true, events.RunProblem: true,
}

// RetroRepo is one repo's event log for the retro. Public says whether its
// titles and details may go into the factory repo's backlog; a private
// repo shows only counts, under a made-up name.
type RetroRepo struct {
	Name   string
	Public bool
	Events []events.Event
}

// RetroItem is the friction on one bead, or on one repo where no bead is
// involved (a red main), over the window.
type RetroItem struct {
	ID, Repo, Title      string
	Counts               map[string]int // friction event → times
	Rounds               int            // review rounds that asked for changes
	USD                  float64
	ReworkUSD, Estimated float64
	Changes, Unknown     int
	Notes                []RetroNote // why, from the details; public repos only
	Last                 time.Time
	// New: friction after the last retro. A finding must cite a new item,
	// so the same evidence is never reported twice.
	New bool
	// Repowide: no bead, such as a red main. Its id names the repo and the
	// event, so it is the same item every time it recurs.
	Repowide bool
	// Versions are the factory builds its friction happened on, sorted.
	Versions            []string
	spentNew, reworkNew bool
}

// RetroNote is one event's own words on why the friction happened.
type RetroNote struct {
	Event string
	Text  string
	New   bool // happened after the last retro
}

func (n RetroNote) String() string {
	if n.New {
		return n.Event + ": " + n.Text
	}
	return n.Event + " (before the last retro): " + n.Text
}

// rank orders notes by how much they deserve one of an item's few lines. An
// operational failure outranks any review reason, so repeated review rounds
// never hide an escalation, crash, retry or refused merge.
func (n RetroNote) rank() int {
	rank := 0
	if noted[n.Event] {
		rank += 2
	}
	if n.New {
		rank++
	}
	return rank
}

func (it RetroItem) weight() int {
	n := it.Rounds + max(0, it.Changes-1)
	for _, c := range it.Counts {
		n += c
	}
	return n
}

// RetroItems condenses the repos' events from since onwards (the window) to
// the items that show friction, the new ones first, then the heaviest. An
// item is new when it has friction after last, the newest retro marker.
func RetroItems(repos []RetroRepo, since, last time.Time) []RetroItem {
	var out []RetroItem
	for _, r := range repos {
		out = append(out, repoRetroItems(r, since, last)...)
	}
	slices.SortStableFunc(out, compareRetroItems)
	if len(out) > retroItems {
		out = out[:retroItems]
	}
	return out
}

func repoRetroItems(r RetroRepo, since, last time.Time) []RetroItem {
	set := repoItemSet{repo: r, name: retroRepoName(r), byID: map[string]*RetroItem{}}
	for _, e := range r.Events {
		if e.Time.Before(since) {
			continue
		}
		if friction[e.Event] || isChangesVerdict(e) {
			set.get(e).recordFriction(e, last, r.Public)
		}
	}
	for _, run := range UsageRuns(r.Events) {
		if run.Bead == "" || run.Time.Before(since) {
			continue
		}
		it := set.get(events.Event{Bead: run.Bead, Title: run.Title})
		it.recordUsage(run, last)
	}
	var out []RetroItem
	for _, id := range set.order {
		if it := set.byID[id]; it.qualify() {
			out = append(out, *it)
		}
	}
	return out
}

type repoItemSet struct {
	repo  RetroRepo
	name  string
	byID  map[string]*RetroItem
	order []string
}

func (s *repoItemSet) get(e events.Event) *RetroItem {
	id := retroItemID(s.repo, s.name, e)
	it := s.byID[id]
	if it == nil {
		it = &RetroItem{ID: id, Repo: s.name, Counts: map[string]int{}, Repowide: e.Bead == ""}
		s.byID[id] = it
		s.order = append(s.order, id)
	}
	if s.repo.Public && e.Title != "" {
		it.Title = e.Title
	}
	return it
}

func retroRepoName(r RetroRepo) string {
	if !r.Public {
		return "private-" + pseudonym(r.Name)
	}
	return r.Name
}

func retroItemID(r RetroRepo, repoName string, e events.Event) string {
	if e.Bead == "" {
		return repoName + ":" + e.Event
	}
	if !r.Public {
		return repoName + "/" + pseudonym(r.Name+"\x00"+e.Bead)
	}
	return e.Bead
}

func isChangesVerdict(e events.Event) bool {
	return e.Event == events.ReviewVerdict && strings.HasPrefix(e.Detail, "changes")
}

// isNoted reports whether e's detail explains the friction. Older changes
// verdicts recorded only the round, so they add no note.
func isNoted(e events.Event) bool {
	if noted[e.Event] {
		return e.Detail != ""
	}
	if !isChangesVerdict(e) {
		return false
	}
	_, rest, ok := strings.Cut(e.Detail, ")")
	return ok && strings.TrimSpace(strings.TrimPrefix(rest, ":")) != ""
}

func (it *RetroItem) recordUsage(e UsageRun, last time.Time) {
	it.USD += e.Total.USD
	it.Estimated += e.Total.Estimated
	it.Unknown += e.Total.Unknown
	it.ReworkUSD += e.Total.ReworkUSD
	it.Changes += e.Total.Changes
	if e.Total.USD == 0 && e.Total.Changes == 0 {
		return
	}
	if e.Time.After(last) {
		it.spentNew = it.spentNew || e.Total.USD > 0
		it.reworkNew = it.reworkNew || e.Total.Changes > 0
	}
	it.observe(e.Time, e.Version)
}

func (it *RetroItem) recordFriction(e events.Event, last time.Time, public bool) {
	if isChangesVerdict(e) {
		it.Rounds++
	} else {
		if it.Counts == nil {
			it.Counts = map[string]int{}
		}
		it.Counts[e.Event]++
	}
	it.observe(e.Time, e.Version)
	isNew := e.Time.After(last)
	it.New = it.New || isNew
	if public && isNoted(e) {
		it.recordNote(RetroNote{Event: e.Event, Text: clip(e.Detail, retroNoteLimit), New: isNew})
	}
}

// recordNote adds note and, past the cap, drops the lowest-ranked one, the
// latest of them on a tie.
func (it *RetroItem) recordNote(note RetroNote) {
	it.Notes = append(it.Notes, note)
	if len(it.Notes) <= retroNotes {
		return
	}
	drop := 0
	for i, n := range it.Notes {
		if n.rank() <= it.Notes[drop].rank() {
			drop = i
		}
	}
	it.Notes = slices.Delete(it.Notes, drop, drop+1)
}

func (it *RetroItem) observe(at time.Time, version string) {
	if at.After(it.Last) {
		it.Last = at
	}
	if v := cmp.Or(version, "unknown"); !slices.Contains(it.Versions, v) {
		it.Versions = append(it.Versions, v)
		slices.Sort(it.Versions)
	}
}

func (it *RetroItem) qualify() bool {
	costly := it.USD >= RetroCostly
	if it.weight() == 0 && !costly {
		return false
	}
	it.New = it.New || (costly && it.spentNew) || (it.Changes > 1 && it.reworkNew)
	return true
}

func compareRetroItems(a, b RetroItem) int {
	if a.New != b.New {
		if a.New {
			return -1
		}
		return 1
	}
	return cmp.Or(cmp.Compare(b.weight(), a.weight()), cmp.Compare(b.USD, a.USD))
}

// pseudonym is a short stable name for s, so a private repo's bead keeps its
// id from one retro to the next without the id itself leaving the machine.
func pseudonym(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:3])
}

// AnyNew reports whether any item has friction since the last retro: with
// none, there is nothing to ask the model.
func AnyNew(items []RetroItem) bool {
	return slices.ContainsFunc(items, func(it RetroItem) bool { return it.New })
}

// RetroSummary renders the items for the model, one line each.
func RetroSummary(items []RetroItem) string {
	var b strings.Builder
	for _, it := range items {
		fmt.Fprintf(&b, "- %s [%s]", it.ID, it.Repo)
		if it.Title != "" {
			fmt.Fprintf(&b, " %q", it.Title)
		}
		keys := make([]string, 0, len(it.Counts))
		for k := range it.Counts {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, " %s×%d", k, it.Counts[k])
		}
		if it.Rounds > 0 {
			fmt.Fprintf(&b, " changes-rounds×%d", it.Rounds)
		}
		if it.USD > 0 {
			fmt.Fprintf(&b, " $%.2f API equivalent", it.USD)
		}
		if it.Estimated > 0 {
			fmt.Fprintf(&b, " ($%.2f estimated)", it.Estimated)
		}
		if it.Unknown > 0 {
			fmt.Fprintf(&b, " unpriced-runs×%d", it.Unknown)
		}
		if it.Changes > 0 {
			fmt.Fprintf(&b, " rework×%d", it.Changes)
			if it.ReworkUSD > 0 {
				fmt.Fprintf(&b, " ($%.2f of total)", it.ReworkUSD)
			}
		}
		fmt.Fprintf(&b, " last %s", it.Last.UTC().Format("2006-01-02"))
		if len(it.Versions) > 0 {
			fmt.Fprintf(&b, " on %s", strings.Join(it.Versions, ","))
		}
		if it.New {
			b.WriteString(" NEW")
		}
		b.WriteString("\n")
		for _, n := range it.Notes {
			fmt.Fprintf(&b, "    %s\n", n)
		}
	}
	return b.String()
}
