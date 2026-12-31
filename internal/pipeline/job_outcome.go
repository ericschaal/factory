package pipeline

// JobOutcome is what follows checking a build or review result.
type JobOutcome string

const (
	JobRetry  JobOutcome = "retry"  // unreadable review tree or retryable harvest: retry next tick
	JobApply  JobOutcome = "apply"  // valid result: apply it
	JobLost   JobOutcome = "lost"   // rejected during shutdown: treat as lost
	JobRepair JobOutcome = "repair" // rejected: resume the session with a repair prompt
	JobFail   JobOutcome = "fail"   // rejected and not repairable: record the failure
)

// CheckedJob is what the dispatcher observed after checking a build or review
// result.
type CheckedJob struct {
	Err        error
	ReviewTree bool // Err is a review-tree read failure
	Harvest    bool // Err is a workspace harvest failure
	Stopping   bool // the dispatcher is shutting down
	Session    string
	Repairs    int
}

// AfterJobCheck decides what follows checking a build or review result. A
// valid result stays eligible to apply during shutdown, and a temporary read
// failure retries on the next tick instead of counting against the run. When
// the outcome is JobRepair, prompt is the repair message for the session.
func AfterJobCheck(in CheckedJob) (outcome JobOutcome, prompt string) {
	if in.Err == nil {
		return JobApply, ""
	}
	if in.ReviewTree || (in.Harvest && RetryHarvest(in.Err)) {
		return JobRetry, ""
	}
	if in.Stopping {
		return JobLost, ""
	}
	if repair := NextRepair(in.Session, in.Repairs, in.Err); repair.Prompt != "" {
		return JobRepair, repair.Prompt
	}
	return JobFail, ""
}
