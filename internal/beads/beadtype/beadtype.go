// Package beadtype holds the bead data the factory reads, its labels and
// statuses. It starts no processes, so internal/pipeline can decide on beads
// without linking the bd client in internal/beads.
package beadtype

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// Bead statuses.
const (
	StatusOpen       = "open"
	StatusInProgress = "in_progress"
	StatusBlocked    = "blocked"
	StatusDeferred   = "deferred"
	StatusClosed     = "closed"
	// StatusAll is every status, as a bd --status filter.
	StatusAll = StatusOpen + "," + StatusInProgress + "," + StatusBlocked + "," + StatusDeferred + "," + StatusClosed
)

// Stage labels.
const (
	StageImplement = "stage:implement"
	StageCI        = "stage:ci"
	StageReview    = "stage:review"
	StageChanges   = "stage:changes"
	StageMerge     = "stage:merge"
	NeedsHuman     = "needs-human"
	// DropRequested asks the dispatcher to drop the bead; its tick carries
	// the drop out, so nothing else races its claims.
	DropRequested = "drop-requested"
	// TierAdvanced runs the bead's implement runs on the advanced models.
	// The planner sets it on a bead it judges hard; an implementer sets it,
	// once, by handing the bead up.
	TierAdvanced = "tier:advanced"
)

type Source string

const (
	SourcePrefix = "source:"
	Planned      = "planned"
	Refine       = "refine"
	FollowUp     = "follow-up"
	Retro        = "retro"
	Audit        = "audit"
	ByHand       = "by-hand"
)

var Sources = []struct{ Name, Tag, Means string }{
	{Planned, Planned, "Planned with the lead through the planner."},
	{Refine, Refine, "Refinement’s own proposals, filed to Later for the lead to pick up."},
	{FollowUp, FollowUp, "Filed off another bead’s work."},
	{Retro, Retro, "The factory’s retro on its own process."},
	{Audit, Audit, "The code audit’s proposals."},
	{ByHand, "by hand", "Made directly with bd by a person."},
}

func SourceLabel(s Source) string { return SourcePrefix + string(s) }

func (s Source) Known() bool {
	for _, entry := range Sources {
		if entry.Name == string(s) {
			return true
		}
	}
	return false
}

func DiscoveredFrom(id string) string { return "discovered-from:" + id }

// Risks are what a change may need the lead to allow, each with the words
// the lead reads and what it means to the agents that name it: the planner
// and refinement name them on a bead, queueing the bead allows them, and the
// reviewer names those the change at the PR's head carries. The factory
// writes the words, not the agents, so a risk cannot be softened in the
// telling.
var Risks = []struct{ Name, Words, Means string }{
	{"factory-rules", "changes agent instructions, the environment agents run in, or the rules for approval and merge", "changes the instructions agents read (plugin/, AGENTS.md, CLAUDE.md, .claude/, .factory/), the text of the briefs or contracts agents receive, sandbox or container settings, or code that decides which risks need the lead’s approval, handles those approvals, or gates merges"},
	{"ci-workflows", "changes CI workflows, which run with the repository's secrets", "edits .github/"},
	{"stored-data", "changes or migrates stored data", "migrates, rewrites or bulk-edits existing data, removes, renames or repurposes a stored field, or changes a format in a way that breaks existing data or its readers. A new optional field or extra text in new records is not stored-data if existing data still reads the same and existing readers still work"},
	{"dependency", "adds or upgrades a dependency", "adds or upgrades one"},
	{"security", "touches security: auth, secrets or permissions", "auth, secrets, permissions"},
	{"deletes-data", "deletes data", "removes something that cannot come back"},
	{"design", "works against a product goal or restructures code without a goal that calls for it", "works against a goal of the product brief, or restructures code (moves, splits or merges packages, or introduces a new architecture) in a way no goal asks for. A small fix or cleanup that serves no goal is not design"},
}

// GoalPrefix labels the product brief goal a bead serves, by the goal's id.
const GoalPrefix = "goal:"

// AllowWorkflows is the bead label that lets a run's change touch .github/:
// the ci-workflows risk.
const AllowWorkflows = "allow:github"

// RiskLabel is the label a bead carries for risk.
func RiskLabel(risk string) string {
	if risk == "ci-workflows" {
		return AllowWorkflows
	}
	return "risk:" + risk
}

// ApprovedLabel marks risk as approved by the lead, on a bead that names it.
func ApprovedLabel(risk string) string { return "approved:" + risk }

// CoveredLabel marks risk as one the bead's product brief goal asks for in
// its own words, on a bead that names it: the lead's yes on the brief stands
// for their yes on the risk.
func CoveredLabel(risk string) string { return "covered:" + risk }

// Unapproved are the names of the risks a bead's labels carry that wait for
// the lead's yes: neither approved by the lead nor covered by the bead's
// goal.
func Unapproved(labels []string) []string {
	return slices.DeleteFunc(RiskNames(labels), func(r string) bool {
		return slices.Contains(labels, ApprovedLabel(r)) || slices.Contains(labels, CoveredLabel(r))
	})
}

// GoalCovered are the names of the risks a bead's labels carry that its goal
// covers.
func GoalCovered(labels []string) []string {
	return slices.DeleteFunc(RiskNames(labels), func(r string) bool { return !slices.Contains(labels, CoveredLabel(r)) })
}

// LeadAllowed are the names of the risks a queued bead's labels carry that
// the lead allowed by queueing or approving it: all but those its goal
// covers.
func LeadAllowed(labels []string) []string {
	return slices.DeleteFunc(RiskNames(labels), func(r string) bool { return slices.Contains(labels, CoveredLabel(r)) })
}

// Settled are the labels that settle a bead's risks without asking again:
// the lead's approval of each, and its goal's cover of each. A bead sent
// back to be shaped loses them.
func Settled() []string {
	var out []string
	for _, r := range Risks {
		out = append(out, ApprovedLabel(r.Name), CoveredLabel(r.Name))
	}
	return out
}

// RiskLabels are the labels of every risk.
func RiskLabels() []string {
	var out []string
	for _, r := range Risks {
		out = append(out, RiskLabel(r.Name))
	}
	return out
}

// RiskNames are the names of the risks a bead's labels carry.
func RiskNames(labels []string) []string {
	var out []string
	for _, r := range Risks {
		if slices.Contains(labels, RiskLabel(r.Name)) {
			out = append(out, r.Name)
		}
	}
	return out
}

// RiskWords are the lead's words for the risks a bead's labels carry.
func RiskWords(labels []string) []string {
	var out []string
	for _, r := range Risks {
		if slices.Contains(labels, RiskLabel(r.Name)) {
			out = append(out, r.Words)
		}
	}
	return out
}

// Stages are the stages a bead moves through once planned, in pipeline
// order.
var Stages = []string{StageImplement, StageCI, StageReview, StageChanges, StageMerge}

// InPipeline reports whether label is one of Stages.
func InPipeline(label string) bool {
	return slices.Contains(Stages, label)
}

// A Backlog bead (a bead with no stage) the planner judged to meet the bar
// carries Ready: the lead may queue it. One that adopts
// a branch when queued also carries AdoptLabel(the branch).
const (
	Ready = "ready"
	adopt = "adopt:"
)

// Replan marks a Backlog bead sent to the dispatcher's planner, by the lead
// (with their answers, or none) or by refinement: the planner plans it, and
// until it has, nothing else plans it.
const Replan = "replan"

// SetAside marks a Backlog bead the lead set aside, by saying Not now or taking
// it back from the planner: refinement leaves it until the lead sends it to
// the planner again.
const SetAside = "set-aside"

// AdoptLabel is the label naming the branch a bead adopts when queued.
func AdoptLabel(branch string) string { return adopt + branch }

// Bead is the part of `bd show --json` the dispatcher reads.
type Bead struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Description, Design and AcceptanceCriteria come with Show and ListFull.
	Description        string    `json:"description"`
	Design             string    `json:"design"`
	AcceptanceCriteria string    `json:"acceptance_criteria"`
	Status             string    `json:"status"`
	Priority           int       `json:"priority"`
	Type               string    `json:"issue_type"`
	Assignee           string    `json:"assignee"`
	Labels             []string  `json:"labels"`
	Parent             string    `json:"parent"`
	CreatedAt          time.Time `json:"created_at"`
	CreatedBy          string    `json:"created_by"`
	UpdatedAt          time.Time `json:"updated_at"`
	Revision           string    `json:"revision,omitempty"`
	StartedAt          time.Time `json:"started_at"`
	ClosedAt           time.Time `json:"closed_at"`
	CloseReason        string    `json:"close_reason"`
	Dependencies       []Dep     `json:"dependencies"`
	DependentCount     int       `json:"dependent_count"`
	CommentCount       int       `json:"comment_count"`
	// Metadata is the bead's custom metadata by key; the dispatcher keeps its
	// state under MetaKey.
	Metadata map[string]json.RawMessage `json:"metadata"`
}

// Dep is one of a bead's dependencies. It marshals as bd list shows it.
type Dep struct {
	DependsOn string `json:"depends_on_id"`
	Type      string `json:"type"`
}

// UnmarshalJSON reads a dependency in either shape bd gives: bd list's link
// (depends_on_id, type) or bd show's bead depended on (id, dependency_type).
func (d *Dep) UnmarshalJSON(data []byte) error {
	var v struct {
		DependsOn      string `json:"depends_on_id"`
		Type           string `json:"type"`
		ID             string `json:"id"`
		DependencyType string `json:"dependency_type"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*d = Dep{DependsOn: cmp.Or(v.DependsOn, v.ID), Type: cmp.Or(v.Type, v.DependencyType)}
	return nil
}

// MetaKey is the metadata key that holds the dispatcher's state for a bead.
const MetaKey = "factory"

// Has reports whether the bead has a label.
func (b *Bead) Has(label string) bool {
	for _, l := range b.Labels {
		if l == label {
			return true
		}
	}
	return false
}

// MetadataString returns the string stored under a metadata key, "" when the
// key is absent or holds something else.
func (b *Bead) MetadataString(key string) string {
	var value string
	if err := json.Unmarshal(b.Metadata[key], &value); err != nil {
		return ""
	}
	return value
}

// Stage returns the bead's stage label, "" if none.
func (b *Bead) Stage() string { return b.prefixed("stage:") }

// Area returns the area: label value, "" if none.
func (b *Bead) Area() string { return strings.TrimPrefix(b.prefixed("area:"), "area:") }

// ModelOverride returns the model: label value, "" if none.
func (b *Bead) ModelOverride() string { return strings.TrimPrefix(b.prefixed("model:"), "model:") }

// Adopts is the branch the bead adopts when queued, "" for none.
func (b *Bead) Adopts() string { return strings.TrimPrefix(b.prefixed(adopt), adopt) }

func (b *Bead) prefixed(p string) string {
	for _, l := range b.Labels {
		if strings.HasPrefix(l, p) {
			return l
		}
	}
	return ""
}

// Note is one comment on a bead, as bd shows it.
type Note struct {
	Author    string    `json:"author"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"created_at"`
}

// Spec is a bead to file with its planning fields.
type Spec struct {
	Source                                       Source `json:",omitempty"`
	Title, Type, Description, Acceptance, Design string
	Status                                       string // bd's initial status; "" is open
	Priority                                     int
	Labels, Deps                                 []string
	Parent                                       string
	Metadata                                     map[string]json.RawMessage
}

func (s Spec) FiledLabels() []string {
	return append(slices.Clone(s.Labels), SourceLabel(s.Source))
}
