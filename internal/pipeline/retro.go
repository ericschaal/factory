package pipeline

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/schema"
)

// The daily retro reads the event logs of every repo the factory serves for
// friction that recurs, and files what it finds as unready beads in the
// factory repo's own backlog, for refinement to shape. Code decides
// everything here; the model only names the patterns in a summary it is
// given and says what happened.
const (
	// RetroEvery is how long after the newest retro marker the next retro is due.
	RetroEvery = 24 * time.Hour
	// RetroWindow is how far back the retro reads: enough to see a pattern.
	RetroWindow = 7 * 24 * time.Hour
	// RetroCostly is what a bead must cost in the window to count as friction
	// on cost alone.
	RetroCostly = 5.0
	// retroItems caps the summary the model reads.
	retroItems = 120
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
	Notes                []string // why, from the details; public repos only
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
	if e.Time.After(last) {
		it.New = true
	}
	if public && noted[e.Event] && e.Detail != "" && len(it.Notes) < 3 {
		it.Notes = append(it.Notes, e.Event+": "+clip(e.Detail, 200))
	}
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

// RetroBead is one of the retro's own beads, read back from the factory
// repo's backlog.
type RetroBead struct {
	Metric      string
	ID          string
	Title       string
	Description string
	Open        bool
	ClosedAt    time.Time
	Key         string    // the pattern it tracks, from its marker
	Last        time.Time // its newest retro marker, in its description or a comment
	// Cited is every item the bead and its retro comments already name.
	Cited map[string]bool
}

// retroMarker ends every bead description and comment the retro writes. It
// is how the retro finds its own work again: the pattern's key and when it
// wrote.
var (
	measureMarker = regexp.MustCompile(`<!-- factory-measure ([a-z.-]+) -->`)
	retroMarker   = regexp.MustCompile(`<!-- factory-retro key=([a-z0-9-]+) at=(\S+) -->`)
	// retroCited is the line that lists the items a bead or comment cites.
	retroCited = regexp.MustCompile(`(?m)^Items: (.*)$`)
)

func marker(key string, at time.Time) string {
	return fmt.Sprintf("<!-- factory-retro key=%s at=%s -->", key, at.UTC().Format(time.RFC3339))
}

// RetroComments reports whether the retro needs a bead's comments: an open
// one takes more evidence, and a bead closed within the window may hold the
// newest marker. A comment on a bead closed before that is older than
// anything the window reads.
func RetroComments(b beadtype.Bead, now time.Time) bool {
	return b.Status != beadtype.StatusClosed || now.Sub(b.ClosedAt) < RetroWindow
}

// RetroBeads reads the markers in retro beads and their comments. It returns
// each bead's key and newest marker,
// and the newest marker of all, when the last retro ran. Only markers in the
// description or in comments by ActorRetro count; a bead with none was
// labelled by hand.
func RetroBeads(list []beadtype.Bead, comments map[string][]beadtype.Note) (out []RetroBead, last time.Time) {
	for _, b := range list {
		rb, ok := parseRetroBead(b, comments[b.ID])
		if !ok {
			continue
		}
		if rb.Last.After(last) {
			last = rb.Last
		}
		out = append(out, rb)
	}
	return out, last
}

func parseRetroBead(b beadtype.Bead, notes []beadtype.Note) (RetroBead, bool) {
	rb := RetroBead{
		ID:          b.ID,
		Title:       b.Title,
		Description: b.Description,
		Open:        b.Status != beadtype.StatusClosed,
		ClosedAt:    b.ClosedAt,
		Cited:       map[string]bool{},
	}
	rb.scanText(b.Description)
	if m := measureMarker.FindStringSubmatch(b.Description); m != nil {
		rb.Metric = m[1]
	}
	for _, n := range notes {
		if n.Author == ActorRetro {
			rb.scanText(n.Text)
		}
	}
	return rb, rb.Key != ""
}

func (rb *RetroBead) scanText(s string) {
	if rb.Cited == nil {
		rb.Cited = map[string]bool{}
	}
	for _, m := range retroCited.FindAllStringSubmatch(s, -1) {
		for _, id := range strings.Split(m[1], ", ") {
			rb.Cited[strings.TrimSpace(id)] = true
		}
	}
	for _, m := range retroMarker.FindAllStringSubmatch(s, -1) {
		at, err := time.Parse(time.RFC3339, m[2])
		if err != nil {
			continue
		}
		if rb.Key == "" {
			rb.Key = m[1]
		}
		if at.After(rb.Last) {
			rb.Last = at
		}
	}
}

// KeepRetroTrail is a retro bead's new description with the old one's
// Items lines and retro markers added at its end when the new text lacks
// them, so a bead refinement reshapes is still the retro's: the next run
// finds its key, its cited items and when it was written.
func KeepRetroTrail(old, shaped string) string {
	var trail []string
	for _, re := range []*regexp.Regexp{retroCited, retroMarker, measureMarker} {
		for _, m := range re.FindAllString(old, -1) {
			if !strings.Contains(shaped, m) && !slices.Contains(trail, m) {
				trail = append(trail, m)
			}
		}
	}
	if len(trail) == 0 {
		return shaped
	}
	return strings.TrimRight(shaped, "\n") + "\n\n" + strings.Join(trail, "\n")
}

// RetroDue reports whether a retro should run: none ran within RetroEvery.
func RetroDue(last, now time.Time) bool { return now.Sub(last) >= RetroEvery }

// RetroBeadsSummary renders the retro's beads for the model: open ones it
// may add to, and ones closed within the window, which it files again only
// on friction newer than the close.
func RetroBeadsSummary(rbs []RetroBead, now time.Time) string {
	var b strings.Builder
	for _, rb := range rbs {
		switch {
		case rb.Open:
			fmt.Fprintf(&b, "- %s open key=%s %q\n    %s\n", rb.ID, rb.Key, rb.Title, clip(retroMarker.ReplaceAllString(rb.Description, ""), 500))
		case now.Sub(rb.ClosedAt) < RetroWindow:
			fmt.Fprintf(&b, "- %s closed %s key=%s %q\n", rb.ID, rb.ClosedAt.UTC().Format("2006-01-02"), rb.Key, rb.Title)
		}
	}
	if b.Len() == 0 {
		return "(none)\n"
	}
	return b.String()
}

// RetroFinding is one pattern as the model reports it (plugin/skills/retro). An
// empty Bead files a new bead from the rest; otherwise the finding adds its
// items to that bead and the rest is ignored.
type RetroFinding struct {
	Metric  string   `json:"metric,omitempty" desc:"The friction event to watch from the cited lines, or changes-requested, rework or cost. Choose the closest match to the check."`
	Key     string   `json:"key" pattern:"^[a-z0-9][a-z0-9-]{2,39}$" desc:"A short kebab-case name for the pattern, such as review-rounds-on-most-beads. Keep it stable: the same pattern gets the same key tomorrow."`
	Bead    string   `json:"bead,omitempty" desc:"Empty for a new bead; else the id of the open retro bead that tracks the pattern, and the fields after items are ignored, since code writes the comment."`
	Items   []string `json:"items" min:"1" desc:"The ids of the friction lines that show the pattern, at least one of them NEW."`
	Title   string   `json:"title,omitempty" desc:"What happens, in a sentence a person scanning the backlog understands. A new bead without it is dropped."`
	Problem string   `json:"problem,omitempty" desc:"What happened and what it cost, in two or three sentences, with the numbers from the lines and in the words of the notes. No cause and no fix. A new bead without it is dropped."`
	Check   string   `json:"check,omitempty" desc:"How to tell next week that the pattern is gone, in terms of these lines: which friction should drop, and on what kind of bead. A new bead without it is dropped."`
}

// RetroAnswer is what the retro skill returns.
type RetroAnswer struct {
	Findings []RetroFinding `json:"findings" max:"3" desc:"The recurring patterns, the costliest first. None is a fine answer."`
}

// RetroSchema is the JSON Schema the retro's answer must match.
var RetroSchema = schema.For[RetroAnswer]()

// RetroAction is a finding the dispatcher files: a new bead when Bead is
// "", else a comment on it. Body ends with the marker. A comment is written
// by code, not the model: the new items the bead does not name yet, so it
// never restates the bead. Related is the closed retro bead a new one
// follows, "" for none.
type RetroAction struct {
	Bead       string
	Key, Title string
	Body       string
	Items      []string
	Related    string
}

// Spec is the new bead an action files: an unready task in the backlog,
// for refinement to shape.
func (a RetroAction) Spec() beadtype.Spec {
	s := beadtype.Spec{Source: beadtype.Retro, Title: a.Title, Type: "task", Priority: 3, Description: a.Body}
	if a.Related != "" {
		s.Deps = []string{"related:" + a.Related}
	}
	return s
}

// PlanRetro checks the model's answer and turns it into actions, written at
// now. A finding is dropped, with the reason in dropped, when it cites no new
// item, it names a bead that is not an open retro bead, or its pattern's
// retro bead was closed after all its friction; a new bead also needs a
// title, a problem and a check. A new finding whose key an open bead
// already tracks becomes a comment on it; one whose key a closed bead
// tracked is filed new, related to that bead. Every body names the factory
// commits its friction happened on, linked to their source on repo, so
// whoever takes it sees the code as it was. An answer that does not match
// RetroSchema is an error.
func PlanRetro(answer string, items []RetroItem, rbs []RetroBead, repo string, now time.Time) (acts []RetroAction, dropped []string, err error) {
	got, err := schema.Decode[RetroAnswer]([]byte(answer))
	if err != nil {
		return nil, nil, fmt.Errorf("retro answer: %w", err)
	}
	idx := newRetroPlanIndex(items, rbs)
	done := map[string]bool{}
	for _, f := range got.Findings {
		a, why := planRetroFinding(f, idx, done, repo, now)
		if why != "" {
			dropped = append(dropped, fmt.Sprintf("%q: %s", f.Key, why))
			continue
		}
		acts = append(acts, a)
	}
	return acts, dropped, nil
}

type retroPlanIndex struct {
	byItem map[string]RetroItem
	byID   map[string]RetroBead
	byKey  map[string]RetroBead
}

// newRetroPlanIndex indexes the beads by id and by key; a key's bead is the
// open one, else the one closed last.
func newRetroPlanIndex(items []RetroItem, rbs []RetroBead) retroPlanIndex {
	idx := retroPlanIndex{
		byItem: make(map[string]RetroItem, len(items)),
		byID:   make(map[string]RetroBead, len(rbs)),
		byKey:  make(map[string]RetroBead, len(rbs)),
	}
	for _, it := range items {
		idx.byItem[it.ID] = it
	}
	for _, rb := range rbs {
		idx.byID[rb.ID] = rb
		prev, ok := idx.byKey[rb.Key]
		if !ok || (rb.Open && !prev.Open) || (!rb.Open && !prev.Open && rb.ClosedAt.After(prev.ClosedAt)) {
			idx.byKey[rb.Key] = rb
		}
	}
	return idx
}

func planRetroFinding(f RetroFinding, idx retroPlanIndex, done map[string]bool, repo string, now time.Time) (RetroAction, string) {
	cited, fresh := citedRetroItems(f.Items, idx.byItem)
	if !fresh {
		return RetroAction{}, "cites no friction since the last retro"
	}
	target, related, why := matchRetroBead(f, idx.byKey, cited)
	if why != "" {
		return RetroAction{}, why
	}
	var a RetroAction
	if target != "" {
		a, cited, why = planCommentAction(target, idx.byID, cited)
	} else {
		a, why = planNewBeadAction(f)
		a.Related = related
	}
	if why != "" {
		return RetroAction{}, why
	}
	if done[a.Key] {
		return RetroAction{}, "a second finding on the same pattern"
	}
	done[a.Key] = true
	formatRetroAction(&a, f, cited, repo, now)
	return a, ""
}

func citedRetroItems(ids []string, byItem map[string]RetroItem) (cited []RetroItem, fresh bool) {
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if seen[id] {
			continue
		}
		it, ok := byItem[id]
		if !ok {
			continue
		}
		seen[id] = true
		cited = append(cited, it)
		fresh = fresh || it.New
	}
	return cited, fresh
}

// matchRetroBead says which bead a finding adds to (target), or which
// closed bead a new one follows (related), or why it is dropped. A pattern
// whose bead was closed after every new item it cites was settled by the
// lead or refinement: only friction since the close is news.
func matchRetroBead(f RetroFinding, byKey map[string]RetroBead, cited []RetroItem) (target, related, why string) {
	if f.Bead != "" {
		return f.Bead, "", ""
	}
	rb, ok := byKey[f.Key]
	if !ok {
		return "", "", ""
	}
	if rb.Open {
		return rb.ID, "", ""
	}
	for _, it := range cited {
		if it.New && it.Last.After(rb.ClosedAt) {
			return "", rb.ID, ""
		}
	}
	return "", "", fmt.Sprintf("%s tracked it and was closed after this friction", rb.ID)
}

func planCommentAction(id string, byID map[string]RetroBead, cited []RetroItem) (RetroAction, []RetroItem, string) {
	rb, ok := byID[id]
	if !ok || !rb.Open {
		return RetroAction{}, nil, fmt.Sprintf("%s is not an open retro bead", id)
	}
	// A bead the retro bead names is old news; a repo-wide item recurs
	// under the same id, so it is news whenever it is new.
	var kept []RetroItem
	for _, it := range cited {
		if it.New && (!rb.Cited[it.ID] || it.Repowide) {
			kept = append(kept, it)
		}
	}
	if len(kept) == 0 {
		return RetroAction{}, nil, fmt.Sprintf("nothing %s does not already name", rb.ID)
	}
	return RetroAction{Bead: rb.ID, Key: rb.Key, Title: rb.Title}, kept, ""
}

func planNewBeadAction(f RetroFinding) (RetroAction, string) {
	if why := incomplete(f); why != "" {
		return RetroAction{}, why
	}
	return RetroAction{Key: f.Key, Title: clip(Defang(f.Title), 100)}, ""
}

func formatRetroAction(a *RetroAction, f RetroFinding, cited []RetroItem, repo string, now time.Time) {
	var versions []string
	for _, it := range cited {
		a.Items = append(a.Items, it.ID)
		for _, v := range it.Versions {
			if !slices.Contains(versions, v) {
				versions = append(versions, v)
			}
		}
	}
	slices.Sort(versions)
	if a.Bead != "" {
		a.Body = "Seen again since the last retro:\n\n" + Defang(RetroSummary(cited))
	} else {
		a.Body = a3(f, cited)
		if metric := retroMetric(f.Metric, cited); metric != "" {
			a.Body += "\n\n<!-- factory-measure " + metric + " -->"
		}
	}
	if len(versions) > 0 {
		a.Body += "\n\nFactory commits: " + commits(repo, versions)
	}
	a.Body += "\nItems: " + strings.Join(a.Items, ", ") + "\n\n" + marker(a.Key, now)
}

// incomplete says why a new finding cannot be filed, or "" if it can.
func incomplete(f RetroFinding) string {
	for _, field := range []struct{ name, v string }{{"title", f.Title}, {"problem", f.Problem}, {"check", f.Check}} {
		if strings.TrimSpace(field.v) == "" {
			return "no " + field.name
		}
	}
	return ""
}

// a3 is a new bead's description, after the A3 report of lean practice cut
// to what the retro can know without the source: the problem as it
// happened, the evidence (written by code from the items) and how to check
// the pattern is gone. Its cause and the steps are refinement's to write
// from the code.
func a3(f RetroFinding, cited []RetroItem) string {
	return fmt.Sprintf("## Problem\n%s\n\n## Evidence\n%s\n## Check\n%s",
		clip(Defang(f.Problem), 1200), Defang(RetroSummary(cited)), clip(Defang(f.Check), 600))
}

var revision = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// commits renders the factory versions as links to the source at each one.
// A dirty build links to the commit it was based on.
func commits(repo string, versions []string) string {
	out := make([]string, len(versions))
	for i, v := range versions {
		rev := strings.TrimSuffix(v, "+dirty")
		if !revision.MatchString(rev) {
			out[i] = v
			continue
		}
		out[i] = fmt.Sprintf("[%s](https://github.com/%s/tree/%s)", v, repo, rev)
	}
	return strings.Join(out, ", ")
}

var mention = regexp.MustCompile(`@([A-Za-z0-9])`)

// Defang makes model text safe to file: no @mention pings anyone and no HTML
// comment can forge or hide a retro marker.
func Defang(s string) string {
	s = strings.NewReplacer("<!--", "&lt;!--", "-->", "--&gt;").Replace(s)
	return mention.ReplaceAllString(s, "@\u200b$1")
}

// clip cuts s to n runes.
func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
