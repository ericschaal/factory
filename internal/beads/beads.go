// Package beads drives the bd CLI. Every command and flag used here is in
// `bd <command> --help` at bd v1.3.4.
package beads

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/sh"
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

// Stages are the stages a bead moves through once planned, in pipeline
// order.
var Stages = []string{StageImplement, StageCI, StageReview, StageChanges, StageMerge}

// InPipeline reports whether label is one of Stages.
func InPipeline(label string) bool {
	return slices.Contains(Stages, label)
}

// A factory plan conversation holds the beads it files or grooms until the
// lead answers: each carries DraftOf(the conversation), and DraftFiled when
// the conversation created it, ready or not. Draft labels the ready ones,
// out of the pipeline until the lead's go queues them; they also carry
// DraftTo(the stage go gives them) and, when go adopts a branch,
// DraftBranch(the branch).
const (
	Draft       = "draft"
	DraftFiled  = "draft-filed"
	draftOf     = "draft-of:"
	draftTo     = "draft-to:"
	draftBranch = "draft-branch:"
)

// DraftOf is the label naming a draft's conversation.
func DraftOf(conversation string) string { return draftOf + conversation }

// DraftTo is the label naming the stage a draft is queued to.
func DraftTo(stage string) string { return draftTo + stage }

// DraftBranch is the label naming the branch a draft adopts on go.
func DraftBranch(branch string) string { return draftBranch + branch }

// ErrGuard is bd's exit 13: an --if-assignee / --if-status guard did not hold
// and nothing was written.
var ErrGuard = fmt.Errorf("bd guard did not hold (exit 13)")

// Bead is the part of `bd show --json` the dispatcher reads.
type Bead struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Description, Design and AcceptanceCriteria come with Show only.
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
	StartedAt          time.Time `json:"started_at"`
	CloseReason        string    `json:"close_reason"`
	Dependencies       []Dep     `json:"dependencies"`
	DependentCount     int       `json:"dependent_count"`
	CommentCount       int       `json:"comment_count"`
	// Metadata is the bead's custom metadata by key; the dispatcher keeps its
	// state under MetaKey.
	Metadata map[string]json.RawMessage `json:"metadata"`
}

// Dep is one of a bead's dependencies, as bd list shows it.
type Dep struct {
	DependsOn string `json:"depends_on_id"`
	Type      string `json:"type"`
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

// Stage returns the bead's stage label, "" if none.
func (b *Bead) Stage() string { return b.prefixed("stage:") }

// Area returns the area: label value, "" if none.
func (b *Bead) Area() string { return strings.TrimPrefix(b.prefixed("area:"), "area:") }

// ModelOverride returns the model: label value, "" if none.
func (b *Bead) ModelOverride() string { return strings.TrimPrefix(b.prefixed("model:"), "model:") }

// DraftConversation is the planning conversation holding the bead, "" for
// none.
func (b *Bead) DraftConversation() string { return strings.TrimPrefix(b.prefixed(draftOf), draftOf) }

// DraftStage is the stage the lead's go gives the draft.
func (b *Bead) DraftStage() string { return strings.TrimPrefix(b.prefixed(draftTo), draftTo) }

// DraftBranch is the branch the lead's go adopts for the draft, "" for none.
func (b *Bead) DraftBranch() string {
	return strings.TrimPrefix(b.prefixed(draftBranch), draftBranch)
}

// DraftLabels are the bead's labels that a planning conversation holds it by.
func (b *Bead) DraftLabels() []string {
	var out []string
	for _, l := range b.Labels {
		if l == Draft || l == DraftFiled || strings.HasPrefix(l, draftOf) || strings.HasPrefix(l, draftTo) ||
			strings.HasPrefix(l, draftBranch) {
			out = append(out, l)
		}
	}
	return out
}

func (b *Bead) prefixed(p string) string {
	for _, l := range b.Labels {
		if strings.HasPrefix(l, p) {
			return l
		}
	}
	return ""
}

// Client runs bd in one repo.
type Client struct {
	Dir string
	Bin string // default "bd"
}

func (c *Client) bd(ctx context.Context, args ...string) ([]byte, error) {
	bin := c.Bin
	if bin == "" {
		bin = "bd"
	}
	out, err := sh.Run(ctx, c.Dir, nil, bin, args...)
	if err != nil && sh.Code(err) == 13 {
		return out, ErrGuard
	}
	return out, err
}

func decode[T any](out []byte, err error) (T, error) {
	var v T
	if err != nil {
		return v, err
	}
	if len(strings.TrimSpace(string(out))) == 0 {
		return v, nil
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return v, fmt.Errorf("bd json: %w: %.200s", err, out)
	}
	return v, nil
}

// ErrNotFound is Show's error when bd has no bead with the id.
var ErrNotFound = errors.New("no such bead")

// Show returns one bead.
func (c *Client) Show(ctx context.Context, id string) (*Bead, error) {
	out, err := c.bd(ctx, "show", id, "--json")
	if err != nil && showNotFound(out) {
		return nil, fmt.Errorf("bd show %s: %w", id, ErrNotFound)
	}
	bs, err := decode[[]Bead](out, err)
	if err != nil {
		return nil, err
	}
	if len(bs) == 0 {
		return nil, fmt.Errorf("bd show %s: %w", id, ErrNotFound)
	}
	return &bs[0], nil
}

// showNotFound reports whether out, the stdout of a failed `bd show --json`,
// is bd's answer that no bead has the id.
func showNotFound(out []byte) bool {
	var v struct {
		Error string `json:"error"`
	}
	return json.Unmarshal(out, &v) == nil && v.Error == "no issues found matching the provided IDs"
}

// List returns beads by status (comma-separated, "" for bd's default of not
// closed) and label.
func (c *Client) List(ctx context.Context, status, label string) ([]Bead, error) {
	args := []string{"list", "--json", "--brief", "-n", "0"}
	if status != "" {
		args = append(args, "--status", status)
	}
	if label != "" {
		args = append(args, "--label", label)
	}
	return decode[[]Bead](c.bd(ctx, args...))
}

// ListFull is List with every bead's text: description, design and criteria.
func (c *Client) ListFull(ctx context.Context, status string) ([]Bead, error) {
	return decode[[]Bead](c.bd(ctx, "list", "--json", "-n", "0", "--status", status))
}

// Ready returns unblocked open beads carrying any of the labels, by priority.
func (c *Client) Ready(ctx context.Context, anyLabel []string) ([]Bead, error) {
	args := []string{"ready", "--json", "--brief", "-n", "0"}
	if len(anyLabel) > 0 {
		args = append(args, "--label-any", strings.Join(anyLabel, ","))
	}
	return decode[[]Bead](c.bd(ctx, args...))
}

// Children returns an epic's children.
func (c *Client) Children(ctx context.Context, id string) ([]Bead, error) {
	return decode[[]Bead](c.bd(ctx, "children", id, "--json"))
}

// Blocks returns the beads that bead id blocks: its dependents by a blocks
// dependency.
func (c *Client) Blocks(ctx context.Context, id string) ([]Bead, error) {
	return decode[[]Bead](c.bd(ctx, "dep", "list", id, "--direction", "up", "--type", "blocks", "--json"))
}

// Claim atomically claims the bead for actor.
func (c *Client) Claim(ctx context.Context, id, actor string) error {
	_, err := c.bd(ctx, "--actor", actor, "update", id, "--claim")
	return err
}

// Heartbeat refreshes the claim's lease.
func (c *Client) Heartbeat(ctx context.Context, id, actor string) error {
	_, err := c.bd(ctx, "--actor", actor, "heartbeat", id, "--quiet")
	return err
}

// Comment adds a comment, through a file so newlines survive.
func (c *Client) Comment(ctx context.Context, id, actor, text string) error {
	f, err := os.CreateTemp("", "factory-comment-*.txt")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(text); err != nil {
		f.Close()
		return err
	}
	f.Close()
	args := []string{"comment", id, "--file", f.Name()}
	if actor != "" {
		args = append([]string{"--actor", actor}, args...)
	}
	_, err = c.bd(ctx, args...)
	return err
}

// Update is one guarded `bd update`.
type Update struct {
	IfAssignee *string // nil: no guard; "" requires unassigned
	IfStatus   string
	Status     string
	Assignee   *string
	Add        []string
	Remove     []string
	// Text, when set, replaces the bead's planning fields in the same write.
	Text *Text
	// State, when set, replaces the dispatcher's state (metadata MetaKey) in
	// the same write.
	State any
}

// Text is a bead's planning fields.
type Text struct {
	Title, Description, Acceptance, Design string
	Priority                               int
}

// Ptr returns &s, for Update's optional fields.
func Ptr(s string) *string { return &s }

// Update applies u. A guard that does not hold returns ErrGuard.
func (c *Client) Update(ctx context.Context, id, actor string, u Update) error {
	args := []string{}
	if actor != "" {
		args = append(args, "--actor", actor)
	}
	args = append(args, "update", id)
	if u.IfAssignee != nil {
		args = append(args, "--if-assignee", *u.IfAssignee)
	}
	if u.IfStatus != "" {
		args = append(args, "--if-status", u.IfStatus)
	}
	if u.Status != "" {
		args = append(args, "--status", u.Status)
	}
	if u.Assignee != nil {
		args = append(args, "--assignee", *u.Assignee)
	}
	if t := u.Text; t != nil {
		args = append(args, "--title", t.Title, "--description", t.Description, "--acceptance", t.Acceptance,
			"--design", t.Design, "--priority", strconv.Itoa(t.Priority))
	}
	for _, l := range u.Remove {
		args = append(args, "--remove-label", l)
	}
	for _, l := range u.Add {
		args = append(args, "--add-label", l)
	}
	if u.State != nil {
		js, err := json.Marshal(map[string]any{MetaKey: u.State})
		if err != nil {
			return err
		}
		args = append(args, "--metadata", string(js))
	}
	_, err := c.bd(ctx, args...)
	return err
}

// Close closes a bead with a reason.
func (c *Client) Close(ctx context.Context, id, actor, reason string) error {
	_, err := c.bd(ctx, "--actor", actor, "close", id, "--reason", reason)
	return err
}

// Delete deletes beads for good. bd has no guard on it: check the beads just
// before.
func (c *Client) Delete(ctx context.Context, actor string, ids ...string) error {
	_, err := c.bd(ctx, append([]string{"--actor", actor, "delete"}, append(ids, "--force")...)...)
	return err
}

// Spec is a bead to file with its planning fields.
type Spec struct {
	Title, Type, Description, Acceptance, Design string
	Status                                       string // bd's initial status; "" is open
	Priority                                     int
	Labels, Deps                                 []string
	Parent                                       string
}

// File files a bead from a spec and returns its id.
func (c *Client) File(ctx context.Context, actor string, s Spec) (string, error) {
	args := []string{"--actor", actor, "create", "--title", s.Title, "--silent", "--priority", strconv.Itoa(s.Priority)}
	for _, kv := range [][2]string{{"--type", s.Type}, {"--description", s.Description}, {"--acceptance", s.Acceptance},
		{"--design", s.Design}, {"--parent", s.Parent}, {"--status", s.Status}} {
		if kv[1] != "" {
			args = append(args, kv[0], kv[1])
		}
	}
	if len(s.Labels) > 0 {
		args = append(args, "--labels", strings.Join(s.Labels, ","))
	}
	if len(s.Deps) > 0 {
		args = append(args, "--deps", strings.Join(s.Deps, ","))
	}
	out, err := c.bd(ctx, args...)
	return strings.TrimSpace(string(out)), err
}

// Edit changes a bead's planning fields; labels in Remove go, Labels come.
func (c *Client) Edit(ctx context.Context, actor, id string, s Spec, remove []string) error {
	args := []string{"--actor", actor, "update", id, "--title", s.Title, "--description", s.Description,
		"--acceptance", s.Acceptance, "--design", s.Design, "--priority", strconv.Itoa(s.Priority)}
	if s.Parent != "" {
		args = append(args, "--parent", s.Parent)
	}
	for _, l := range remove {
		args = append(args, "--remove-label", l)
	}
	for _, l := range s.Labels {
		args = append(args, "--add-label", l)
	}
	if _, err := c.bd(ctx, args...); err != nil {
		return err
	}
	for _, d := range s.Deps {
		if _, err := c.bd(ctx, "--actor", actor, "dep", "add", id, d); err != nil {
			return err
		}
	}
	return nil
}

// Lint returns bd's warnings for a bead, "" when it meets its type's bar.
func (c *Client) Lint(ctx context.Context, id string) string {
	out, err := c.bd(ctx, "lint", id)
	if err == nil {
		return ""
	}
	if w := strings.TrimSpace(string(out)); w != "" {
		return w
	}
	return err.Error()
}

// Create files a new bead and returns its id.
func (c *Client) Create(ctx context.Context, actor, title, typ, priority, description string, deps []string) (string, error) {
	args := []string{"--actor", actor, "create", "--title", title, "--silent"}
	if typ != "" {
		args = append(args, "--type", typ)
	}
	if _, err := strconv.Atoi(strings.TrimPrefix(strings.ToUpper(priority), "P")); err == nil {
		args = append(args, "--priority", priority)
	}
	if description != "" {
		args = append(args, "--description", description)
	}
	if len(deps) > 0 {
		args = append(args, "--deps", strings.Join(deps, ","))
	}
	out, err := c.bd(ctx, args...)
	return strings.TrimSpace(string(out)), err
}
