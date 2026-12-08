package pipeline

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ericschaal/factory/internal/contract"
)

// InfraExit reports whether an agent run that ended with code and no result
// never ran: docker run exits 125 when docker itself fails (no daemon, a
// missing image, network or volume), before the agent starts.
func InfraExit(code int, hasResult bool) bool { return code == 125 && !hasResult }

// infraSigns are what the docker CLI says when the runtime failed.
var infraSigns = []string{
	"failed to connect to the docker api",
	"cannot connect to the docker daemon",
	"is the docker daemon running",
	"no such image",
	"pull access denied",
	"manifest unknown",
	"no such volume",
	"network factory-runs not found",
	"error response from daemon",
}

// InfraFailure reports whether a docker command that runs nothing of a
// run's or a repo's (volume, network and container housekeeping), and that
// exited with code and printed stderr, failed for the runtime's sake: exit
// 125 is docker's, and the daemon's own errors are named in stderr.
func InfraFailure(code int, stderr string) bool {
	if code == 125 {
		return true
	}
	s := strings.ToLower(stderr)
	for _, sign := range infraSigns {
		if strings.Contains(s, sign) {
			return true
		}
	}
	return false
}

// StepInfraFailure reports whether a docker command that runs a step or a
// build, and exited with code, failed for the runtime's sake. Its stderr is
// the step's or the build's too, and they may print anything, so only
// docker's own exit code tells, or the daemon not answering when asked.
func StepInfraFailure(code int, daemonAnswers bool) bool { return code == 125 || !daemonAnswers }

// MaxInfra is how many runs of a bead in a row the container runtime may
// fail before the lead is asked: an interruption is retried on the next
// tick, and a runtime that stays broken would retry it on every tick.
const MaxInfra = 5

// InfraQuestion is what to ask the lead when the runtime has failed a
// bead's runs n times in a row, the latest as why says; nil while it may
// try again.
func InfraQuestion(n int, why string) *contract.Question {
	if n < MaxInfra {
		return nil
	}
	return &contract.Question{
		Proposal: "Docker could not run this bead's runs. Once `factory doctor` passes, I'll try again.",
		Ask:      fmt.Sprintf("The container runtime failed this bead's last %d runs, the latest with: %s", n, why),
		Options: []contract.Option{
			{Choice: "Try again", Consequence: "the next run starts; run `factory doctor` first to see that docker works."},
			{Choice: "Fix docker, then answer", Consequence: "the bead waits until you answer.", Lead: contract.LeadActs},
		},
		Pick: "B", Why: "the runs fail before the agent starts, so a retry fails the same way until docker is fixed.",
	}
}

// RetryHarvest reports whether err, a failure to read a run's work from its
// workspace, is no fault of the run's (the container runtime failed, or the
// dispatcher's context ended), so reading it again later may succeed. Any
// other failure (the branch gone, a step that failed or ran out its time in
// the run's clone, a bundle that fails its checks or is too big) is the
// run's to fix.
func RetryHarvest(err error) bool {
	return errors.Is(err, ErrInfra) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}
