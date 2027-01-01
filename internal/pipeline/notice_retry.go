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
// for, up to NoticeRetryMaxAge. A longer wait would outlast every waiting
// notice and, on a wild value, keep fresh ones from the lead for good. It is
// a wall-clock time, for the reason NoticeAge gives.
func NoticeRetryAt(now time.Time, asked time.Duration) time.Time {
	return now.Round(0).Add(min(max(asked, NoticeRetrySpacing), NoticeRetryMaxAge))
}

// NoticeHeldOff reports whether sending is held off at now by a retry time
// NoticeRetryAt gave. That time is never more than NoticeRetryMaxAge ahead
// of the clock it was read from, so one further ahead means the clock was
// set back since: it counts as passed, or nothing would go out until the
// clock caught up.
func NoticeHeldOff(retryAt, now time.Time) bool {
	wait := retryAt.Round(0).Sub(now.Round(0))
	return wait > 0 && wait <= NoticeRetryMaxAge
}

// NoticeAge is how long a notice queued at queued has waited at now, by the
// wall clock: the monotonic clock stops while the host sleeps on some
// systems, and a notice must not outlive a night's sleep.
func NoticeAge(queued, now time.Time) time.Duration {
	return now.Round(0).Sub(queued.Round(0))
}

// NoticeExpired reports whether a notice waiting since queued is given up
// at now.
func NoticeExpired(queued, now time.Time) bool {
	return NoticeAge(queued, now) >= NoticeRetryMaxAge
}

// NoticesExpired is which of the waiting notices, queued at those times,
// are given up at now, as their indexes in ascending order. It looks at
// every one: after the clock was set back, a notice behind a younger one can
// be the expired one.
func NoticesExpired(queued []time.Time, now time.Time) []int {
	var expired []int
	for i, at := range queued {
		if NoticeExpired(at, now) {
			expired = append(expired, i)
		}
	}
	return expired
}

// NoticeAdmit is what happens to a new notice.
type NoticeAdmit int

const (
	// NoticeSend sends it at once.
	NoticeSend NoticeAdmit = iota + 1
	// NoticeHold makes it wait behind the others for a tick to send.
	NoticeHold
	// NoticeDrop gives it up: no room is left.
	NoticeDrop
)

// NoticeAdmission decides what happens to a new notice at now, given the
// times the waiting ones were queued, whether one more is being sent, and
// the retry time that may hold sending off (NoticeHeldOff). The expired
// ones among the waiting (NoticesExpired) are given up first, so they never
// cost a fresh notice its place. The new notice waits while any other waits
// or is being sent, so the lead reads them in order and one refusal holds
// off them all, and while sending is held off, so it does not meet the same
// refusal.
func NoticeAdmission(queued []time.Time, inFlight bool, retryAt, now time.Time) (expired []int, admit NoticeAdmit) {
	expired = NoticesExpired(queued, now)
	waiting := len(queued) - len(expired)
	if inFlight {
		waiting++
	}
	switch {
	case waiting == 0 && !NoticeHeldOff(retryAt, now):
		return expired, NoticeSend
	case waiting >= NoticeRetryCapacity:
		return expired, NoticeDrop
	}
	return expired, NoticeHold
}
