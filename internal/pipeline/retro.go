package pipeline

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/beads/beadtype"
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
)

// RetroDue reports whether a retro should run: none ran within RetroEvery.
func RetroDue(last, now time.Time) bool { return now.Sub(last) >= RetroEvery }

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

var revision = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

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

// OneLine collapses whitespace in s and cuts it to n runes.
func OneLine(s string, n int) string {
	return clip(strings.Join(strings.Fields(s), " "), n)
}
