package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/ericschaal/factory/internal/filelock"
)

// Control is the dispatcher's control state: what `factory pause` and
// `resume` set, and the usage-limit pauses. It is the only state the factory
// keeps outside beads and git, and it is a switch, not a record of work.
type Control struct {
	Paused bool `json:"paused"`
	// Limits are the usage limits, by quota scope (see Limit). The old
	// limit_until key held one time for every provider and is ignored.
	Limits map[string]Limit `json:"limits,omitempty"`
	// Refine lists the checkout paths with pending `factory refine` requests.
	Refine []string `json:"refine,omitempty"`
	// Audit lists the checkout paths of the repos `factory audit` asked a
	// code audit for; the dispatcher clears a repo when it starts the audit.
	Audit []string `json:"audit,omitempty"`
}

// Limit is a usage limit on one quota scope: a provider ("claude"), or one
// quota of it ("agy:Gemini Models"). Until it resets, no run on a model the
// scope covers starts.
type Limit struct {
	Until time.Time `json:"until"`
	// Model is the pinned id of the model that hit the limit: the one that
	// probes whether it still holds.
	Model string `json:"model,omitempty"`
	// Confirmation is new each time an answer of the provider set or
	// confirmed the limit, in whichever process: an answer that says it is
	// over counts only against the confirmation it was asked about.
	Confirmation string `json:"confirmation,omitempty"`
	// Models are the provider's ids of the models the quota covers (see
	// agentrun.InQuota); none for a scope that is the whole provider.
	Models []string `json:"models,omitempty"`
}

// UnmarshalJSON also reads a bare time, as control files written when limits
// were keyed by provider hold: a limit on the whole provider.
func (l *Limit) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		*l = Limit{}
		return json.Unmarshal(b, &l.Until)
	}
	type plain Limit
	return json.Unmarshal(b, (*plain)(l))
}

// ControlFile is where the control state is kept. The dispatcher takes it as
// a value so that tests can each keep their own.
type ControlFile string

// DefaultControl is state.json in Home.
func DefaultControl() ControlFile { return ControlFile(filepath.Join(Home(), "state.json")) }

// LoadControl reads the control state from DefaultControl.
func LoadControl() (*Control, error) { return DefaultControl().Load() }

// Load reads the control state. Missing: running. The cap key that files
// written before the cap moved to the config hold is ignored.
func (p ControlFile) Load() (*Control, error) {
	b, err := os.ReadFile(string(p))
	if errors.Is(err, fs.ErrNotExist) {
		return &Control{}, nil
	}
	if err != nil {
		return nil, err
	}
	var c *Control
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	if c == nil {
		return nil, fmt.Errorf("%s: expected a control object", p)
	}
	return c, nil
}

// lock takes the exclusive lock that serializes writes to the control state,
// across goroutines and processes: each call opens its own descriptor.
func (p ControlFile) lock(ctx context.Context) (unlock func(), err error) {
	f, err := filelock.LockContext(ctx, string(p)+".lock")
	if err != nil {
		return nil, err
	}
	return func() { f.Close() }, nil
}

// Save writes the control state atomically, under the control lock.
func (p ControlFile) Save(c *Control) error {
	unlock, err := p.lock(context.Background())
	if err != nil {
		return err
	}
	defer unlock()
	return p.save(c)
}

// save writes the control state; the caller holds the control lock.
func (p ControlFile) save(c *Control) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := string(p) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, string(p))
}

// Update loads, changes and saves the control state under the control lock,
// so concurrent updates from this or another process lose nothing.
func (p ControlFile) Update(f func(*Control)) (*Control, error) {
	return p.UpdateContext(context.Background(), f)
}

// UpdateContext stops waiting for the control lock when ctx ends.
func (p ControlFile) UpdateContext(ctx context.Context, f func(*Control)) (*Control, error) {
	unlock, err := p.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	c, err := p.Load()
	if err != nil {
		return nil, err
	}
	f(c)
	return c, p.save(c)
}
