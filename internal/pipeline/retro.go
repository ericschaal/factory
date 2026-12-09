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

	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github/ghtype"
	"github.com/ericschaal/factory/internal/schema"
)

// The daily retro reads the event logs of every repo the factory serves for
// friction that recurs, and files what it finds as issues on the factory's
// own repo. Code decides everything here; the model only names the patterns
// in a summary it is given and writes their issues.
const (
	// RetroEvery is how long after the newest retro marker the next retro is due.
	RetroEvery = 24 * time.Hour
	// RetroWindow is how far back the retro reads: enough to see a pattern.
	RetroWindow = 7 * 24 * time.Hour
	// RetroLabel marks the retro's issues.
	RetroLabel = "retro"
	// RetroKeepClosed is how long a closed retro issue keeps its pattern from
	// being filed again: the lead closed it as fixed or as not worth it.
	RetroKeepClosed = 14 * 24 * time.Hour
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
// titles and details may go into the factory's public tracker; a private
// repo shows only counts, under a made-up name.
type RetroRepo struct {
	Name   string
	Public bool
	Events []events.Event
}

// RetroItem is the friction on one bead, or on one repo where no bead is
// involved (a red main), over the window.
type RetroItem struct {
	ID, Repo, Title string
	Counts          map[string]int // friction event → times
	Rounds          int            // review rounds that asked for changes
	USD             float64
	Notes           []string // why, from the details; public repos only
	Last            time.Time
	// New: friction after the last retro. A finding must cite a new item,
	// so the same evidence is never reported twice.
	New bool
	// Repowide: no bead, such as a red main. Its id names the repo and the
	// event, so it is the same item every time it recurs.
	Repowide bool
	// Versions are the factory builds its friction happened on, sorted.
	Versions []string
	spentNew bool // usage after the last retro: new if the item is costly
}

func (it RetroItem) weight() int {
	n := it.Rounds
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
		if e.Usage != nil && e.Bead != "" {
			set.get(e).recordUsage(e, last)
		}
		if friction[e.Event] || isChangesVerdict(e) {
			set.get(e).recordFriction(e, last, r.Public)
		}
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

func (it *RetroItem) recordUsage(e events.Event, last time.Time) {
	it.USD += e.Usage.CostUSD
	it.spentNew = it.spentNew || e.Time.After(last)
	if e.Time.After(it.Last) {
		it.Last = e.Time
	}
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
	if e.Time.After(it.Last) {
		it.Last = e.Time
	}
	if e.Time.After(last) {
		it.New = true
	}
	if v := cmp.Or(e.Version, "unknown"); !slices.Contains(it.Versions, v) {
		it.Versions = append(it.Versions, v)
		slices.Sort(it.Versions)
	}
	if public && noted[e.Event] && e.Detail != "" && len(it.Notes) < 3 {
		it.Notes = append(it.Notes, e.Event+": "+clip(e.Detail, 200))
	}
}

func (it *RetroItem) qualify() bool {
	costly := it.USD >= RetroCostly
	if it.weight() == 0 && !costly {
		return false
	}
	it.New = it.New || (costly && it.spentNew)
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
			fmt.Fprintf(&b, " $%.2f", it.USD)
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

// RetroIssue is one of the retro's own issues, read back from GitHub.
type RetroIssue struct {
	Number   int
	Title    string
	Body     string
	Open     bool
	ClosedAt time.Time
	URL      string
	Key      string    // the pattern it tracks, from its marker
	Last     time.Time // its newest retro marker, in its body or a comment
	// Cited is every item the issue and its retro comments already name.
	Cited map[string]bool
}

// retroMarker ends every issue body and comment the retro writes. It is how
// the retro finds its own work again: the pattern's key and when it wrote.
var (
	retroMarker = regexp.MustCompile(`<!-- factory-retro key=([a-z0-9-]+) at=(\S+) -->`)
	// retroCited is the line that lists the items an issue or comment cites.
	retroCited = regexp.MustCompile(`(?m)^Items: (.*)$`)
)

func marker(key string, at time.Time) string {
	return fmt.Sprintf("<!-- factory-retro key=%s at=%s -->", key, at.UTC().Format(time.RFC3339))
}

// RetroIssues reads the retro's issues from gh's list: each one's key and
// newest marker, and the newest marker of all, when the last retro ran.
// Only markers in the issue's body or its author's comments count.
func RetroIssues(list []ghtype.Issue) (out []RetroIssue, last time.Time) {
	for _, is := range list {
		ri, ok := parseRetroIssue(is)
		if !ok {
			continue // labelled by hand, not the retro's
		}
		if ri.Last.After(last) {
			last = ri.Last
		}
		out = append(out, ri)
	}
	return out, last
}

func parseRetroIssue(is ghtype.Issue) (RetroIssue, bool) {
	ri := RetroIssue{
		Number:   is.Number,
		Title:    is.Title,
		Body:     is.Body,
		Open:     is.State == "OPEN",
		ClosedAt: is.ClosedAt,
		URL:      is.URL,
		Cited:    map[string]bool{},
	}
	ri.scanText(is.Body)
	for _, c := range is.Comments {
		if c.Author.Login == is.Author.Login {
			ri.scanText(c.Body)
		}
	}
	return ri, ri.Key != ""
}

func (ri *RetroIssue) scanText(s string) {
	if ri.Cited == nil {
		ri.Cited = map[string]bool{}
	}
	for _, m := range retroCited.FindAllStringSubmatch(s, -1) {
		for _, id := range strings.Split(m[1], ", ") {
			ri.Cited[strings.TrimSpace(id)] = true
		}
	}
	for _, m := range retroMarker.FindAllStringSubmatch(s, -1) {
		at, err := time.Parse(time.RFC3339, m[2])
		if err != nil {
			continue
		}
		if ri.Key == "" {
			ri.Key = m[1]
		}
		if at.After(ri.Last) {
			ri.Last = at
		}
	}
}

// RetroSince is the issues the retro wrote to after since, newest first.
func RetroSince(issues []RetroIssue, since time.Time) []RetroIssue {
	var out []RetroIssue
	for _, is := range issues {
		if is.Last.After(since) {
			out = append(out, is)
		}
	}
	slices.SortStableFunc(out, func(a, b RetroIssue) int { return b.Last.Compare(a.Last) })
	return out
}

// RetroDue reports whether a retro should run: none ran within RetroEvery.
func RetroDue(last, now time.Time) bool { return now.Sub(last) >= RetroEvery }

// RetroIssuesSummary renders the retro's issues for the model: open ones it
// may add to, recently closed ones it must not file again.
func RetroIssuesSummary(issues []RetroIssue, now time.Time) string {
	var b strings.Builder
	for _, is := range issues {
		switch {
		case is.Open:
			fmt.Fprintf(&b, "- #%d open key=%s %q\n    %s\n", is.Number, is.Key, is.Title, clip(retroMarker.ReplaceAllString(is.Body, ""), 500))
		case now.Sub(is.ClosedAt) < RetroKeepClosed:
			fmt.Fprintf(&b, "- #%d closed by the lead key=%s %q\n", is.Number, is.Key, is.Title)
		}
	}
	if b.Len() == 0 {
		return "(none)\n"
	}
	return b.String()
}

// RetroFinding is one pattern as the model reports it (skills/retro). Issue 0
// files a new issue from the rest; otherwise the finding adds its items to
// that issue and the rest is ignored.
type RetroFinding struct {
	Key     string   `json:"key" pattern:"^[a-z0-9][a-z0-9-]{2,39}$" desc:"A short kebab-case name for the pattern, such as review-rounds-on-most-beads. Keep it stable: the same pattern gets the same key tomorrow."`
	Issue   int      `json:"issue,omitempty" min:"0" desc:"0 for a new issue; else the number of the open retro issue that tracks the pattern, and the fields after items are ignored, since code writes the comment."`
	Items   []string `json:"items" min:"1" desc:"The ids of the friction lines that show the pattern, at least one of them NEW."`
	Title   string   `json:"title,omitempty" desc:"What goes wrong, in a sentence a person scanning issues understands."`
	Problem string   `json:"problem,omitempty" desc:"What happens and what it costs, in two or three sentences, with the numbers from the lines, in the words of the notes where they say why."`
	Check   string   `json:"check,omitempty" desc:"How to tell next week that a fix worked, in terms of these lines: which friction should drop, and on what kind of bead."`
}

// RetroAnswer is what the retro skill returns.
type RetroAnswer struct {
	Findings []RetroFinding `json:"findings" max:"3" desc:"The recurring patterns, the costliest first. None is a fine answer."`
}

// RetroSchema is the JSON Schema the retro's answer must match.
var RetroSchema = schema.For[RetroAnswer]()

// RetroAction is a finding the dispatcher files: a new issue when Issue is 0,
// else a comment on it. Body ends with the marker. A comment is written by
// code, not the model: the new items the issue does not name yet, so it
// never restates the issue.
type RetroAction struct {
	Issue      int
	Key, Title string
	Body       string
	Items      []string
	IssueTitle string // the title of the issue commented on
	IssueURL   string
}

// PlanRetro checks the model's answer and turns it into actions, written at
// now. A finding is dropped, with the reason in dropped, when it cites no new
// item, it names an issue that is not an open retro issue, or its pattern was
// closed by the lead lately; a new issue also needs a title, a problem and a
// check. A new finding whose
// key an open issue already tracks becomes a comment on it. Every body names
// the factory commits its friction happened on, linked to their source on
// repo, so whoever fixes it sees the code as it was. An answer that does not
// match RetroSchema is an error.
func PlanRetro(answer string, items []RetroItem, issues []RetroIssue, repo string, now time.Time) (acts []RetroAction, dropped []string, err error) {
	got, err := schema.Decode[RetroAnswer]([]byte(answer))
	if err != nil {
		return nil, nil, fmt.Errorf("retro answer: %w", err)
	}
	idx := newRetroPlanIndex(items, issues)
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
	byItem   map[string]RetroItem
	byNumber map[int]RetroIssue
	byKey    map[string]RetroIssue
}

func newRetroPlanIndex(items []RetroItem, issues []RetroIssue) retroPlanIndex {
	idx := retroPlanIndex{
		byItem:   make(map[string]RetroItem, len(items)),
		byNumber: make(map[int]RetroIssue, len(issues)),
		byKey:    make(map[string]RetroIssue, len(issues)),
	}
	for _, it := range items {
		idx.byItem[it.ID] = it
	}
	for _, is := range issues {
		idx.byNumber[is.Number] = is
		if prev, ok := idx.byKey[is.Key]; !ok || (is.Open && !prev.Open) {
			idx.byKey[is.Key] = is
		}
	}
	return idx
}

func planRetroFinding(f RetroFinding, idx retroPlanIndex, done map[string]bool, repo string, now time.Time) (RetroAction, string) {
	cited, fresh := citedRetroItems(f.Items, idx.byItem)
	if !fresh {
		return RetroAction{}, "cites no friction since the last retro"
	}
	issueNum, why := matchRetroIssue(f, idx.byKey, now)
	if why != "" {
		return RetroAction{}, why
	}
	var a RetroAction
	if issueNum != 0 {
		a, cited, why = planCommentAction(issueNum, idx.byNumber, cited)
	} else {
		a, why = planNewIssueAction(f)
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

func matchRetroIssue(f RetroFinding, byKey map[string]RetroIssue, now time.Time) (int, string) {
	if f.Issue != 0 {
		return f.Issue, ""
	}
	is, ok := byKey[f.Key]
	if !ok {
		return 0, ""
	}
	if is.Open {
		return is.Number, ""
	}
	if now.Sub(is.ClosedAt) < RetroKeepClosed {
		return 0, fmt.Sprintf("#%d tracked it and was closed lately", is.Number)
	}
	return 0, ""
}

func planCommentAction(issueNum int, byNumber map[int]RetroIssue, cited []RetroItem) (RetroAction, []RetroItem, string) {
	is, ok := byNumber[issueNum]
	if !ok || !is.Open {
		return RetroAction{}, nil, fmt.Sprintf("#%d is not an open retro issue", issueNum)
	}
	// A bead the issue names is old news; a repo-wide item recurs
	// under the same id, so it is news whenever it is new.
	var kept []RetroItem
	for _, it := range cited {
		if it.New && (!is.Cited[it.ID] || it.Repowide) {
			kept = append(kept, it)
		}
	}
	if len(kept) == 0 {
		return RetroAction{}, nil, fmt.Sprintf("nothing #%d does not already name", is.Number)
	}
	return RetroAction{Issue: is.Number, Key: is.Key, IssueTitle: is.Title, IssueURL: is.URL}, kept, ""
}

func planNewIssueAction(f RetroFinding) (RetroAction, string) {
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
	if a.Issue != 0 {
		a.Body = "Seen again since the last retro:\n\n" + Defang(RetroSummary(cited))
	} else {
		a.Body = a3(f, cited)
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

// a3 is a new issue's body, after the A3 report of lean practice cut to what
// the retro can know without the source: the problem, the evidence (written
// by code from the items) and how to check a fix worked.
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
