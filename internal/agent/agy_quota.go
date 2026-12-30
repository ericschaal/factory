package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
)

// agyUsage is agy usage --json: each quota group, the models in it, and
// its buckets (a weekly and a 5-hour share).
type agyUsage struct {
	Status  string `json:"status"`
	Command struct {
		Data struct {
			Groups []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Buckets     []struct {
					Name string `json:"name"`
					// A bucket without it counts as used up, so a 0 left out
					// of the JSON still stops runs.
					Remaining *float64 `json:"remaining_fraction"`
					ResetTime string   `json:"reset_time"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

// agyQuota distinguishes a known limit, a positive balance for this
// model and an inconclusive reading. Only the first explains a failed
// run, and only the second can lift a pause.
func agyQuota(raw []byte, model string) error {
	var u agyUsage
	if err := json.Unmarshal(raw, &u); err != nil {
		return fmt.Errorf("agy usage: %w", err)
	}
	if u.Status != "" && u.Status != "SUCCESS" {
		return fmt.Errorf("agy usage: status %q", u.Status)
	}
	var (
		known  bool
		reset  time.Time
		quotas []agentrun.Quota
		lines  []string
	)
	normalize := strings.NewReplacer(" ", "-", ".", "-")
	for _, g := range u.Command.Data.Groups {
		_, list, _ := strings.Cut(g.Description, ":")
		var ids []string
		for _, name := range strings.Split(list, ",") {
			if id := normalize.Replace(strings.ToLower(strings.TrimSpace(name))); id != "" {
				ids = append(ids, id)
			}
		}
		if !agentrun.InQuota(model, ids) {
			continue
		}
		used := false
		for _, b := range g.Buckets {
			known = true
			if b.Remaining != nil && *b.Remaining > 0 {
				continue
			}
			used = true
			line := fmt.Sprintf("agy usage: %s, %s: 0%%", g.Name, b.Name)
			if t, err := time.Parse(time.RFC3339, b.ResetTime); err == nil && t.Unix() > 0 {
				line += ", resets " + t.Format(time.RFC3339)
				if t.After(reset) {
					reset = t
				}
			}
			lines = append(lines, line)
		}
		if used {
			quotas = append(quotas, agentrun.Quota{Name: g.Name, Models: ids})
		}
	}
	if len(lines) > 0 {
		return &agentrun.LimitError{Quotas: quotas, Reset: reset, Line: strings.Join(lines, "; ")}
	}
	if !known {
		return fmt.Errorf("agy usage: no quota for %q", model)
	}
	return nil
}
