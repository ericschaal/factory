package pipeline

import "time"

// Limits on the notices the dispatcher holds for another try after a
// temporary send failure. They bound what an outage can pile up in memory
// and how long one tick spends sending.
const (
	// NoticeRetryCapacity is how many notices wait at most.
	NoticeRetryCapacity = 50
	// NoticeRetryMaxAge is how long a notice waits before it is given up:
	// what it said has likely changed by then.
	NoticeRetryMaxAge = time.Hour
	// NoticeRetryPerTick is how many waiting notices one tick sends at most.
	NoticeRetryPerTick = 10
	// NoticeRetrySpacing is the wait after a failed send before the next try.
	NoticeRetrySpacing = time.Minute
)

// NoticeRetryAt is when sending may be tried again after a send failed at
// now: after NoticeRetrySpacing, or after the longer delay the channel asked
// for.
func NoticeRetryAt(now time.Time, asked time.Duration) time.Time {
	return now.Add(max(asked, NoticeRetrySpacing))
}

// NoticeExpired reports whether a notice waiting since queued is given up
// at now.
func NoticeExpired(queued, now time.Time) bool {
	return now.Sub(queued) >= NoticeRetryMaxAge
}
