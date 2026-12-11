// Package events writes and reads the live event log, .factory/events.jsonl in
// each repo. Only the dispatcher writes it, one line per transition it sees.
package events

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
)

// Event names, as listed in the design.
const (
	BeadFiled      = "bead.filed"
	BeadSelected   = "bead.selected"  // the lead queued a Backlog bead (Queue it); Detail is the stage it took
	BeadQueued     = "bead.queued"    // a shaped bead with no risk joined the queue by itself
	QueueAsked     = "queue.asked"    // the lead queued a Later bead not shaped yet: it joins once shaped
	BeadApproved   = "bead.approved"  // the lead approved the risks a shaped bead names; Detail lists them
	QueueRefused   = "queue.refused"  // a shaped bead could not join the queue; Detail says why
	BeadLeveled    = "bead.leveled"   // code computed a new priority for a rated bead; Detail is the move
	BeadUncovered  = "bead.uncovered" // the brief no longer backs risks a Backlog bead had as covered by its goal, so they wait for the lead; Detail lists them
	BriefUpdated   = "brief.updated"  // the product owner changed the product brief, or the lead said a goal is done; Detail is the new one
	GoalNotYet     = "goal.notyet"    // the lead said a goal with no open work is not done yet; Detail is its id
	BriefMigrated  = "brief.migrated" // .factory/charter.md became the product brief's purpose
	RunStarted     = "run.started"
	RunEnded       = "run.ended"
	BranchPushed   = "branch.pushed"
	PROpened       = "pr.opened"
	CIPassed       = "ci.passed"
	CIFailed       = "ci.failed"
	ReviewVerdict  = "review.verdict"
	PRMerged       = "pr.merged"
	BeadClosed     = "bead.closed"
	Escalated      = "escalated"
	Answered       = "answered"
	AnswerVoided   = "answer.voided"  // the bead did not take the preceding answer
	HandedUp       = "handed.up"      // an implementer handed its bead up to the advanced models
	BeadReshaped   = "bead.reshaped"  // an implementer sent a stale spec back to Shaping; Detail is its reason
	BeadRespecced  = "bead.respecced" // a plan rewrote a bead's spec, so it went back to Shaping; Detail is the labels it lost
	RunRetried     = "run.retried"
	RunCrashed     = "run.crashed"
	RunProblem     = "run.problem" // a run reported something broken about the run itself; Detail is its words
	FactoryPaused  = "factory.paused"
	FactoryResumed = "factory.resumed"
	ReadyToMerge   = "merge.ready" // auto-merge off: a merge verdict waits for the lead
	MainRed        = "main.red"    // checks fail at the default branch's head; no bead
	MainUnreadable = "main.unreadable"
	MainStalled    = "main.stalled" // checks still run at the default branch's head past the limit; no bead

	CIPending       = "ci.pending"
	CIRerun         = "ci.rerun"
	CIRestart       = "ci.restart"
	CINone          = "ci.none"
	CIWaiting       = "ci.waiting" // a check at the PR head waits for approval of its environment deployment
	PRConflict      = "pr.conflict"
	PRUpdated       = "pr.updated"
	PRMissing       = "pr.missing"
	ReviewStale     = "review.stale"
	MergeQueued     = "merge.queued"
	MergePending    = "merge.pending"
	MergeRefused    = "merge.refused"
	MergeStuck      = "merge.stuck"
	MergeHeld       = "merge.held" // a stage:merge bead could not be observed, so no PR in its repo merges
	StateUnreadable = "state.unreadable"
	DropRequested   = "drop.requested"
	DropFailed      = "drop.failed"
	BeadUnreadied   = "bead.unreadied" // a drop took stage:implement off a bead it blocks; Detail is the dropped bead
	RefineStarted   = "refine.started"
	RefineMove      = "refine.move"
	RefineEnded     = "refine.ended"
	RefineNotes     = "refine.notes"
	RefineWaited    = "refine.waited"  // a new build took the free slot a due round also wanted: the round goes next
	ReplanAsked     = "replan.asked"   // the lead sent the planner answers for a bead
	ReplanStarted   = "replan.started" // the planner started on them
	ReplanEnded     = "replan.ended"   // it ended; Detail says how
	BeadParked      = "bead.parked"    // the lead said Not now on a Backlog bead
	AuditStarted    = "audit.started"  // a code audit started
	AuditEnded      = "audit.ended"    // it ended; Detail is the commit it read, or why it failed
	RetroStarted    = "retro.started"  // the daily retro asked its model, logged in the factory's repo
	BugEscaped      = "bug.escaped"    // a filed bug traced to a PR the factory merged; Link is that PR, Detail the commit
)

// Event is one line of the log.
type Event struct {
	Time   time.Time `json:"time"`
	Repo   string    `json:"repo"`
	Bead   string    `json:"bead,omitempty"`
	Title  string    `json:"title,omitempty"`
	Event  string    `json:"event"`
	Detail string    `json:"detail,omitempty"`
	// Text is an answered event's answer in full; Detail cuts it to a line.
	Text string `json:"text,omitempty"`
	Link string `json:"link,omitempty"`
	Run  string `json:"run,omitempty"`
	// NoticeID distinguishes separate notices with identical event details.
	NoticeID string `json:"notice_id,omitempty"`
	Model    string `json:"model,omitempty"`
	// Usage is what the run used, on the one event that ends it.
	Usage *agentrun.Usage `json:"usage,omitempty"`
	// Version is the factory build that wrote the event (Build), so friction
	// can be traced to the revision that caused it.
	Version string `json:"version,omitempty"`
}

// Build is this binary's factory revision: the commit it was built from,
// short, with "+dirty" for uncommitted changes, else the module version.
// Empty when the build carries neither, as in tests.
var Build = build()

func build() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	var rev, dirty string
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			if s.Value == "true" {
				dirty = "+dirty"
			}
		}
	}
	if len(rev) > 12 {
		rev = rev[:12]
	}
	if rev != "" {
		return rev + dirty
	}
	return Revision(bi.Main.Version)
}

// pseudo is a Go pseudo-version, which `go install …@latest` of a commit
// stamps: its last part is the commit.
var pseudo = regexp.MustCompile(`^v\d+\.\d+\.\d+-(?:\w+\.)?(?:0\.)?\d{14}-([0-9a-f]{12})(?:\+dirty)?$`)

// Revision is the factory revision a module version names: the commit of a
// pseudo-version, else the version itself, "" for a development build.
func Revision(version string) string {
	if m := pseudo.FindStringSubmatch(version); m != nil {
		return m[1]
	}
	if version == "(devel)" {
		return ""
	}
	return version
}

// Path is the repo's event log.
func Path(repo string) string { return filepath.Join(repo, ".factory", "events.jsonl") }

// Log appends events to one repo's log.
type Log struct {
	mu   sync.Mutex
	path string
	repo string
	now  func() time.Time
	// Tee, when set, also receives every event (the dispatcher's stdout).
	Tee io.Writer
	// seen indexes bead/event/detail for Once, seeded from the file.
	seen map[string]bool
	// seenEvent indexes bead/event (any detail) for SeenEvent, seeded from the file.
	seenEvent map[string]bool
	// starts is, by start event (startEvents), the time of each model's
	// latest such event, seeded from the file.
	starts map[string]map[string]time.Time
	// First is the time of the oldest event, or when the log was opened.
	First time.Time
}

// DedupKey identifies an event within one repo for recording and delivery.
func (e Event) DedupKey() string {
	key := e.Bead + "\x00" + e.Event + "\x00" + e.Detail
	if e.NoticeID != "" {
		key += "\x00" + e.NoticeID
	}
	return key
}

func eventKey(bead, ev string) string { return bead + "\x00" + ev }

// Open returns the log for a repo.
func Open(repoPath, repoName string) *Log {
	l := &Log{path: Path(repoPath), repo: repoName, now: time.Now, seen: map[string]bool{}, seenEvent: map[string]bool{}, starts: map[string]map[string]time.Time{}, First: time.Now()}
	evs, _ := Read(l.path)
	for i, e := range evs {
		if i == 0 {
			l.First = e.Time
		}
		l.index(e)
	}
	return l
}

// index records e in the in-memory indexes. l.mu is held, or l is not
// shared yet.
func (l *Log) index(e Event) {
	l.seen[e.DedupKey()] = true
	if e.NoticeID != "" {
		e.NoticeID = ""
		l.seen[e.DedupKey()] = true
	}
	l.seenEvent[eventKey(e.Bead, e.Event)] = true
	if e.Model == "" || !slices.Contains(startEvents, e.Event) {
		return
	}
	s := l.starts[e.Event]
	if s == nil {
		s = map[string]time.Time{}
		l.starts[e.Event] = s
	}
	if e.Time.After(s[e.Model]) {
		s[e.Model] = e.Time
	}
}

// startEvents start a run on a model. Each keeps its own history, so one
// role's starts do not shift another role's rotation over its models.
var startEvents = []string{RunStarted, RefineStarted, AuditStarted, RetroStarted, ReplanStarted}

// LastStarts is, by model, the time of its latest event of kind start (one
// of startEvents) in the log.
func (l *Log) LastStarts(start string) map[string]time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := maps.Clone(l.starts[start])
	if out == nil {
		out = map[string]time.Time{}
	}
	return out
}

// Seen reports whether an event with the same bead, name and detail is in the log.
func (l *Log) Seen(bead, event, detail string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.seen[(Event{Bead: bead, Event: event, Detail: detail}).DedupKey()]
}

// SeenEvent reports whether an event with the same bead and name is in the
// log, with any detail.
func (l *Log) SeenEvent(bead, event string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.seenEvent[eventKey(bead, event)]
}

// Once adds e unless the log already has its deduplication key.
// It reports whether the event was added.
func (l *Log) Once(e Event) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.seen[e.DedupKey()] {
		return false, nil
	}
	err := l.append(e)
	return err == nil, err
}

// Add appends one event. Errors are returned but callers usually only report
// them: a lost log line must not stop the factory.
func (l *Log) Add(e Event) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.append(e)
}

// append writes and indexes e with l.mu held.
func (l *Log) append(e Event) error {
	if e.Time.IsZero() {
		e.Time = l.now()
	}
	e.Repo = l.repo
	if e.Version == "" {
		e.Version = Build
	}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(l.path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(append(b, '\n')); err != nil {
		return err
	}
	l.index(e)
	if l.Tee != nil {
		fmt.Fprintln(l.Tee, Format(e))
	}
	return nil
}

// Read returns every event in a log file. A missing file is empty.
func Read(path string) ([]Event, error) {
	return read(path, func([]byte) bool { return true }, func(Event) bool { return true })
}

// ReadBead returns bead id's events in a log file, without decoding the
// lines that do not mention id. A missing file is empty.
func ReadBead(path, id string) ([]Event, error) {
	key := []byte(id)
	return read(path,
		func(line []byte) bool { return bytes.Contains(line, key) },
		func(e Event) bool { return e.Bead == id })
}

// read returns the events in a log file whose line passes scan and whose
// decoded event passes keep, skipping lines that do not parse.
func read(path string, scan func([]byte) bool, keep func(Event) bool) ([]Event, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		if !scan(sc.Bytes()) {
			continue
		}
		var e Event
		if json.Unmarshal(sc.Bytes(), &e) == nil && keep(e) {
			out = append(out, e)
		}
	}
	return out, sc.Err()
}

// Format renders one event for a terminal:
// 16:42 prysm prysm-a1b2 "Add CSV export"  ci.failed  2 tests → changes
func Format(e Event) string {
	var b strings.Builder
	b.WriteString(e.Time.Local().Format("15:04"))
	b.WriteString(" " + e.Repo)
	if e.Bead != "" {
		b.WriteString(" " + e.Bead)
	}
	if e.Title != "" {
		fmt.Fprintf(&b, " %q", e.Title)
	}
	b.WriteString("  " + e.Event)
	if e.Detail != "" {
		b.WriteString("  " + e.Detail)
	}
	if e.Model != "" {
		b.WriteString(" (" + e.Model + ")")
	}
	if e.Usage != nil && e.Usage.CostUSD > 0 {
		fmt.Fprintf(&b, " $%.2f", e.Usage.CostUSD)
	}
	if e.Link != "" {
		b.WriteString("  " + e.Link)
	}
	return b.String()
}

// Filter selects events by bead and event name; empty matches all.
type Filter struct {
	Bead, Event string
}

// Match reports whether e passes the filter. Event matches a prefix, so
// "ci" selects ci.passed and ci.failed.
func (f Filter) Match(e Event) bool {
	if f.Bead != "" && e.Bead != f.Bead {
		return false
	}
	if f.Event != "" && !strings.HasPrefix(e.Event, f.Event) {
		return false
	}
	return true
}

// Decode parses JSON lines, skipping any that do not parse.
func Decode(b []byte) []Event {
	var out []Event
	for _, ln := range strings.Split(string(b), "\n") {
		var e Event
		if strings.TrimSpace(ln) != "" && json.Unmarshal([]byte(ln), &e) == nil {
			out = append(out, e)
		}
	}
	return out
}
