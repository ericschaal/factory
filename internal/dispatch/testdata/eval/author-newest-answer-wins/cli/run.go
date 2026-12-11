package cli

import "time"

// Run is one recorded command run.
type Run struct {
	ID      string
	Status  string
	Started time.Time
	Seconds int
}
