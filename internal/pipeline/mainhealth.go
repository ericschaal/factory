package pipeline

import (
	"time"

	"github.com/ericschaal/factory/internal/github/ghtype"
)

// MainRedNotice is the checks to name when telling the lead the default
// branch is red, or nil when there is nothing to tell: main is red once
// nothing is still running there and a check failed by its code.
func MainRedNotice(main ghtype.CI) []string {
	if main.State != ghtype.CIFail {
		return nil
	}
	return checkNames(mainRed(main))
}

// MainFailed is the checks that have failed by their code at the default
// branch's head, whether or not others still run there.
func MainFailed(main ghtype.CI) []string { return checkNames(mainRed(main)) }

// mainRed is the checks that fail at the default branch's head by their
// code: a job cancelled or timed out on main does not make main red.
func mainRed(main ghtype.CI) []ghtype.Check {
	var out []ghtype.Check
	for _, c := range main.Failed {
		if !c.Infra() {
			out = append(out, c)
		}
	}
	return out
}

// MainChecksAfter is how long after the dispatcher first saw main's head, or
// after its commit if that is later (MainHeadAge), a check it has not
// reported may still come. Past it, a check main does not report is taken
// to run only on PRs, or never on main, so red PRs stop waiting for it.
const MainChecksAfter = 30 * time.Minute

// MainRunLimit is how long after the dispatcher first saw main's head, or
// after its commit if that is later (MainHeadAge), a check may still run
// there. Past it, the check is taken to be stuck: red PRs stop waiting for
// it, and the lead hears of it (MainStalledNotice).
const MainRunLimit = time.Hour

// MainHead is the sha at main's head and when the dispatcher first saw it
// there.
type MainHead struct {
	Sha  string
	Seen time.Time
}

// MainHeadAge is the age of main's head sha, committed at committed, counted
// from when the dispatcher first saw it at the head or from its commit if
// that is later: a commit pushed long after it was made has had no time to
// get checks. prev is the record from the last read; it returns the record
// to keep, which restarts at now when the sha changed (or prev is zero).
func MainHeadAge(prev MainHead, sha string, committed, now time.Time) (time.Duration, MainHead) {
	if prev.Sha != sha {
		prev = MainHead{Sha: sha, Seen: now}
	}
	return now.Sub(later(committed, prev.Seen)), prev
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// MainStalledNotice is the checks to name when telling the lead that checks
// at the default branch's head still run past MainRunLimit, or nil when
// there is nothing to tell. age is the head's MainHeadAge.
func MainStalledNotice(main ghtype.CI, age time.Duration) []string {
	if age <= MainRunLimit {
		return nil
	}
	return checkNames(main.Pending)
}
