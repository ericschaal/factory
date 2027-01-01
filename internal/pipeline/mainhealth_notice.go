package pipeline

import (
	"fmt"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/github/ghtype"
)

const (
	mainSHADisplayLen   = 12
	mainUnreadableLimit = 160
)

// MainNotice is a default-branch check notice to record once and send to the
// lead.
type MainNotice struct {
	Event  string
	Detail string
	Title  string
	Line   string
	Body   []string
}

// MainObservation is one reading of the default branch's checks and the time
// at which any notice is built.
type MainObservation struct {
	Repo   string
	Branch string
	Head   string
	CI     ghtype.CI
	Age    time.Duration
	Err    error
	Now    time.Time
}

// MainNotices returns the notices for one observation of the default branch's
// checks: unreadable when Err is non-nil, otherwise red and stalled notices
// when MainRedNotice or MainStalledNotice select checks.
func MainNotices(obs MainObservation) []MainNotice {
	if obs.Err != nil {
		return []MainNotice{mainUnreadableNotice(obs.Repo, obs.Branch, obs.Err, obs.Now)}
	}
	var out []MainNotice
	if names := MainRedNotice(obs.CI); len(names) > 0 {
		out = append(out, mainRedNotice(obs.Repo, obs.Branch, obs.Head, names))
	}
	if names := MainStalledNotice(obs.CI, obs.Age); len(names) > 0 {
		out = append(out, mainStalledNotice(obs.Repo, obs.Branch, obs.Head, obs.Age, names))
	}
	return out
}

func mainUnreadableNotice(repo, branch string, err error, now time.Time) MainNotice {
	day := now.Format("2006-01-02")
	detail := OneLine(err.Error(), mainUnreadableLimit)
	return MainNotice{
		Event:  events.MainUnreadable,
		Detail: detail + " (" + day + ")",
		Title:  fmt.Sprintf("[%s] the checks on %s cannot be read", repo, branch),
		Line:   detail,
		Body:   []string{"Red PRs wait at ci, review and merge until they can be read."},
	}
}

func mainRedNotice(repo, branch, sha string, names []string) MainNotice {
	return MainNotice{
		Event:  events.MainRed,
		Detail: sha,
		Title:  fmt.Sprintf("[%s] %s is red at %s", repo, branch, shortMainSHA(sha)),
		Line:   "Failing: " + strings.Join(names, ", ") + ".",
		Body:   []string{"PRs failing the same checks wait instead of going to their authors. The merge line keeps running, so a fix can merge."},
	}
}

func mainStalledNotice(repo, branch, sha string, age time.Duration, names []string) MainNotice {
	return MainNotice{
		Event:  events.MainStalled,
		Detail: sha,
		Title:  fmt.Sprintf("[%s] checks still run on %s at %s", repo, branch, shortMainSHA(sha)),
		Line:   fmt.Sprintf("Still running %s after the commit: %s.", age.Round(time.Minute), strings.Join(names, ", ")),
		Body:   []string{"PRs failing the same checks no longer wait for them and go to their authors. Look at why the runs hang, or cancel them."},
	}
}

func shortMainSHA(sha string) string {
	return sha[:min(mainSHADisplayLen, len(sha))]
}
