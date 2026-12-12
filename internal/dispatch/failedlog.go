package dispatch

import (
	"context"
	"time"

	"github.com/ericschaal/factory/internal/contract"
	"github.com/ericschaal/factory/internal/github"
)

const diagnosticTime = 15 * time.Second

func (d *Dispatcher) failedLog(ctx context.Context, r *Repo, c github.Check) string {
	if log, ok := r.failedLogs[c.Link()]; ok {
		return log
	}
	id := c.RunID()
	ctx, cancel := context.WithTimeout(ctx, diagnosticTime)
	defer cancel()
	log, err := r.GH.FailedLog(ctx, id, 150)
	if err != nil {
		d.logf("%s: read failed workflow %d: %v", r.Name, id, err)
		return ""
	}
	return log
}

// failedChecks keeps the check names and links even when diagnostics time out.
func (d *Dispatcher) failedChecks(ctx context.Context, r *Repo, pr *github.PR) []contract.CIFailed {
	const diagnosticBytes = 128 << 10
	ctx, cancel := context.WithTimeout(ctx, diagnosticTime)
	defer cancel()
	seen := make(map[int64]bool)
	remaining := diagnosticBytes
	var out []contract.CIFailed
	for _, c := range github.Evaluate(pr.Checks, r.RequiredChecks()).Failed {
		f := contract.CIFailed{Check: c.Label(), Link: c.Link()}
		if id := c.RunID(); id != 0 && !seen[id] && remaining > 0 && ctx.Err() == nil {
			seen[id] = true
			log := d.failedLog(ctx, r, c)
			if len(log) <= remaining {
				f.Log = log
				remaining -= len(log)
			} else {
				const omitted = "[additional CI log output omitted]"
				if remaining >= len(omitted) {
					f.Log = omitted
				}
				remaining = 0
			}
		}
		out = append(out, f)
	}
	return out
}
