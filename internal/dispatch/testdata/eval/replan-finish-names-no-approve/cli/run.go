package cli

import "time"

// Run is one recorded test run.
type Run struct {
	ID      string    `json:"id"`
	Project string    `json:"project"`
	Status  string    `json:"status"` // "passed" or "failed"
	Started time.Time `json:"started"`
	Seconds int       `json:"seconds"`
}
