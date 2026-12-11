// Package beads drives the bd CLI. Every command and flag used here is in
// `bd <command> --help` at bd v1.3.4.
package beads

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/sh"
)

// The bead data, labels and statuses live in beadtype, which starts no
// processes; these names keep the package's callers unchanged.
type (
	Bead = beadtype.Bead
	Dep  = beadtype.Dep
	Spec = beadtype.Spec
	Note = beadtype.Note
)

const (
	StatusOpen       = beadtype.StatusOpen
	StatusInProgress = beadtype.StatusInProgress
	StatusBlocked    = beadtype.StatusBlocked
	StatusDeferred   = beadtype.StatusDeferred
	StatusClosed     = beadtype.StatusClosed
	StatusAll        = beadtype.StatusAll
	StageImplement   = beadtype.StageImplement
	StageCI          = beadtype.StageCI
	StageReview      = beadtype.StageReview
	StageChanges     = beadtype.StageChanges
	StageMerge       = beadtype.StageMerge
	NeedsHuman       = beadtype.NeedsHuman
	DropRequested    = beadtype.DropRequested
	TierAdvanced     = beadtype.TierAdvanced
	Ready            = beadtype.Ready
	Replan           = beadtype.Replan
	SetAside         = beadtype.SetAside
	MetaKey          = beadtype.MetaKey
)

// Stages is beadtype.Stages.
var Stages = beadtype.Stages

// Settled is beadtype.Settled.
func Settled() []string { return beadtype.Settled() }

// AdoptLabel is beadtype.AdoptLabel.
func AdoptLabel(branch string) string { return beadtype.AdoptLabel(branch) }

// ErrGuard is bd's exit 13: a guarded precondition did not hold
// and nothing was written.
var ErrGuard = fmt.Errorf("bd guard did not hold (exit 13)")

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
	bs, err := c.show(ctx, []string{id}, false)
	if err != nil {
		return nil, err
	}
	if len(bs) == 0 {
		return nil, fmt.Errorf("bd show %s: %w", id, ErrNotFound)
	}
	return &bs[0], nil
}

// ShowMany returns the beads found for ids without changing the last-touched bead.
func (c *Client) ShowMany(ctx context.Context, ids ...string) ([]Bead, error) {
	return c.show(ctx, ids, true)
}

func (c *Client) show(ctx context.Context, ids []string, readonly bool) ([]Bead, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	args := append([]string{"show"}, ids...)
	args = append(args, "--json")
	if readonly {
		args = append(args, "--readonly")
	}
	out, err := c.bd(ctx, args...)
	if err != nil && showNotFound(out) && (!readonly || allShowIDsMissing(err, ids)) {
		return nil, fmt.Errorf("bd show %s: %w", strings.Join(ids, " "), ErrNotFound)
	}
	return decode[[]Bead](out, err)
}

// showNotFound reports whether out, the stdout of a failed `bd show --json`,
// is bd's answer that no bead has the id.
func showNotFound(out []byte) bool {
	var v struct {
		Error string `json:"error"`
	}
	return json.Unmarshal(out, &v) == nil && v.Error == "no issues found matching the provided IDs"
}

func allShowIDsMissing(err error, ids []string) bool {
	command, ok := errors.AsType[*sh.Error](err)
	if !ok {
		return false
	}
	missing := make(map[string]bool, len(ids))
	for line := range strings.SplitSeq(command.Stderr, "\n") {
		if strings.HasPrefix(line, "Error fetching ") {
			return false
		}
		if id, ok := strings.CutPrefix(line, "Issue "); ok {
			if id, ok := strings.CutSuffix(id, " not found"); ok {
				missing[id] = true
			}
		}
	}
	for _, id := range ids {
		if !missing[id] {
			return false
		}
	}
	return true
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
func (c *Client) ListFull(ctx context.Context, status, label string) ([]Bead, error) {
	args := []string{"list", "--json", "-n", "0", "--status", status}
	if label != "" {
		args = append(args, "--label", label)
	}
	return decode[[]Bead](c.bd(ctx, args...))
}

// Ready returns unblocked open beads carrying any of the labels, by priority.
func (c *Client) Ready(ctx context.Context, anyLabel []string) ([]Bead, error) {
	args := []string{"ready", "--json", "--brief", "-n", "0"}
	if len(anyLabel) > 0 {
		args = append(args, "--label-any", strings.Join(anyLabel, ","))
	}
	return decode[[]Bead](c.bd(ctx, args...))
}

// Children returns bead id's children in every status, the repo's custom
// ones and closed included. It lists them with -n 0 because `bd children`
// honours the repo's list.limit.
func (c *Client) Children(ctx context.Context, id string) ([]Bead, error) {
	return decode[[]Bead](c.bd(ctx, "list", "--parent", id, "--status", "all", "--json", "--brief", "-n", "0"))
}

// Blocks returns the beads that bead id blocks: its dependents by a blocks
// dependency.
func (c *Client) Blocks(ctx context.Context, id string) ([]Bead, error) {
	return decode[[]Bead](c.bd(ctx, "dep", "list", id, "--direction", "up", "--type", "blocks", "--json"))
}

// Deps returns bead id's outgoing dependencies with their types.
func (c *Client) Deps(ctx context.Context, id string) ([]Dep, error) {
	return decode[[]Dep](c.bd(ctx, "dep", "list", id, "--direction", "down", "--json"))
}

// Unblock removes id's dependency on dependsOn.
func (c *Client) Unblock(ctx context.Context, actor, id, dependsOn string) error {
	_, err := c.bd(ctx, "--actor", actor, "dep", "remove", id, dependsOn)
	return err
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

// Comments returns a bead's comments, oldest first.
func (c *Client) Comments(ctx context.Context, id string) ([]Note, error) {
	return decode[[]Note](c.bd(ctx, "comments", id, "--json"))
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
	IfRevision string // from Show; empty leaves the revision unchecked
	Status     string
	Assignee   *string
	Add        []string
	Remove     []string
	// Text, when set, replaces the bead's planning fields in the same write.
	Text *Text
	// State, when set, replaces the dispatcher's state (metadata MetaKey) in
	// the same write.
	State any
	// Priority, when set, is the bead's new priority, over Text's.
	Priority *int
}

// Text is a bead's planning fields. An empty Type or Parent leaves the
// bead's as it is.
type Text struct {
	Title, Description, Acceptance, Design string
	Priority                               int
	Type, Parent                           string
}

// Ptr returns &s, for Update's optional fields.
func Ptr(s string) *string { return &s }

// Update applies u. A guard that does not hold returns ErrGuard.
func (c *Client) Update(ctx context.Context, id, actor string, u Update) error {
	// bd requires an issue field for a guarded edit. Reassert a guarded
	// value so the same command can apply the labels.
	if len(u.Add)+len(u.Remove) > 0 && u.Status == "" && u.Assignee == nil && u.Text == nil && u.Priority == nil && u.State == nil {
		if u.IfStatus != "" {
			u.Status = u.IfStatus
		} else {
			u.Assignee = u.IfAssignee
		}
	}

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
	if u.IfRevision != "" {
		args = append(args, "--if-revision", u.IfRevision)
	}
	if u.Status != "" {
		args = append(args, "--status", u.Status)
	}
	if u.Assignee != nil {
		args = append(args, "--assignee", *u.Assignee)
	}
	if t := u.Text; t != nil {
		args = append(args, "--title", t.Title, "--description", t.Description, "--acceptance", t.Acceptance, "--design", t.Design)
		if u.Priority == nil {
			args = append(args, "--priority", strconv.Itoa(t.Priority))
		}
		for _, kv := range [][2]string{{"--type", t.Type}, {"--parent", t.Parent}} {
			if kv[1] != "" {
				args = append(args, kv[0], kv[1])
			}
		}
	}
	if u.Priority != nil {
		args = append(args, "--priority", strconv.Itoa(*u.Priority))
	}
	for _, l := range u.Remove {
		args = append(args, "--remove-label", l)
	}
	for _, l := range u.Add {
		args = append(args, "--add-label", l)
	}
	if u.State != nil {
		path, err := writeMetadata(map[string]any{MetaKey: u.State})
		if err != nil {
			return err
		}
		defer os.Remove(path)
		args = append(args, "--metadata", "@"+path)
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

// File files a bead from a spec and returns its id.
func (c *Client) File(ctx context.Context, actor string, s Spec) (string, error) {
	if !s.Source.Known() || s.Source == beadtype.ByHand {
		return "", fmt.Errorf("file %q: invalid source %q", s.Title, s.Source)
	}
	for _, l := range s.Labels {
		for label := range strings.SplitSeq(l, ",") {
			if strings.HasPrefix(strings.TrimSpace(label), beadtype.SourcePrefix) {
				return "", fmt.Errorf("file %q: invalid label %q", s.Title, l)
			}
		}
	}
	args := []string{"--actor", actor, "create", "--title", s.Title, "--silent", "--priority", strconv.Itoa(s.Priority)}
	for _, kv := range [][2]string{{"--type", s.Type}, {"--description", s.Description}, {"--acceptance", s.Acceptance},
		{"--design", s.Design}, {"--parent", s.Parent}, {"--status", s.Status}} {
		if kv[1] != "" {
			args = append(args, kv[0], kv[1])
		}
	}
	args = append(args, "--labels", strings.Join(s.FiledLabels(), ","))
	if len(s.Deps) > 0 {
		args = append(args, "--deps", strings.Join(s.Deps, ","))
	}
	if len(s.Metadata) > 0 {
		path, err := writeMetadata(s.Metadata)
		if err != nil {
			return "", fmt.Errorf("file %q: %w", s.Title, err)
		}
		defer os.Remove(path)
		args = append(args, "--metadata", "@"+path)
	}
	out, err := c.bd(ctx, args...)
	return strings.TrimSpace(string(out)), err
}

// Passing the metadata by file keeps accumulated state out of the command
// line and avoids the operating system's argument length limit.
func writeMetadata(metadata any) (string, error) {
	file, err := os.CreateTemp("", "factory-metadata-*.json")
	if err != nil {
		return "", fmt.Errorf("create bead metadata file: %w", err)
	}
	name := file.Name()
	if err := errors.Join(json.NewEncoder(file).Encode(metadata), file.Close()); err != nil {
		os.Remove(name)
		return "", fmt.Errorf("write bead metadata: %w", err)
	}
	return name, nil
}

// BlockOn makes id blocked by each of deps, replacing a link of another type
// to the same bead and leaving an existing blocks link as is. It is safe to
// run again.
func (c *Client) BlockOn(ctx context.Context, actor, id string, deps []string) error {
	if len(deps) == 0 {
		return nil
	}
	cur, err := c.Deps(ctx, id)
	if err != nil {
		return err
	}
	have := make(map[string]string, len(cur))
	for _, d := range cur {
		have[d.DependsOn] = d.Type
	}
	for _, d := range deps {
		if have[d] == "blocks" {
			continue
		}
		if have[d] != "" {
			if _, err := c.bd(ctx, "--actor", actor, "dep", "remove", id, d); err != nil {
				return err
			}
		}
		if _, err := c.bd(ctx, "--actor", actor, "dep", "add", id, d); err != nil {
			return err
		}
		have[d] = "blocks"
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

// KVGet returns the value bd keeps under key, and whether one is set; bd
// reads a value set to "" as never set.
func (c *Client) KVGet(ctx context.Context, key string) (value string, found bool, err error) {
	out, err := c.bd(ctx, "kv", "get", key, "--json")
	var kv struct {
		Found bool   `json:"found"`
		Value string `json:"value"`
	}
	if jerr := json.Unmarshal(out, &kv); jerr != nil {
		if err == nil {
			err = fmt.Errorf("bd json: %w: %.200s", jerr, out)
		}
		return "", false, err
	}
	return kv.Value, kv.Found, nil // bd exits 1 for a key not set
}

// KVSet keeps value under key.
func (c *Client) KVSet(ctx context.Context, key, value string) error {
	_, err := c.bd(ctx, "kv", "set", "--", key, value)
	return err
}
