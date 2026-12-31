package pipeline

import "time"

// AwakeDelta estimates work time between ticks, discounting long gaps
// when the machine may have been asleep.
func AwakeDelta(lastTick, now time.Time, interval time.Duration) time.Duration {
	if lastTick.IsZero() {
		return 0
	}
	return min(now.Sub(lastTick), 2*interval)
}

// ShouldTimeoutRun reports whether to stop a live run for exceeding its time budget.
func ShouldTimeoutRun(active, timeout time.Duration, timedOut bool) bool {
	return !timedOut && active > timeout
}
