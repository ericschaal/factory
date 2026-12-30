package container

import (
	"slices"
	"strconv"
)

// A provider that writes its own report writes ReviewDraft. Only a
// successful review publishes ReviewReport for the skill and its repairs.
const (
	ReviewReport = InputDir + "/review-report"
	ReviewDraft  = ReviewReport + ".part"
	// ReviewStarted and ReviewReady delimit the built-in's events in the
	// shared run log. Only the skill can supply a verdict or repair session.
	ReviewStarted = "factory: starting built-in review"
	ReviewReady   = "factory: starting review-pr"
)

// AfterReview runs cmd after the built-in review. For a streaming provider
// filter is a jq program extracting a successful report from its JSON events.
// Otherwise the provider writes ReviewDraft directly.
func AfterReview(review []string, filter string, cmd ...string) []string {
	return afterReview(ReviewReport, review, filter, cmd...)
}

func afterReview(report string, review []string, filter string, cmd ...string) []string {
	const script = `set -eo pipefail
f=$1 filter=$2 n=$3
shift 3
echo "` + ReviewStarted + `"
if ! grep -qs '[^[:space:]]' "$f"; then
  (
    mkdir -p "${f%/*}"
    trap 'rm -f "$f.part" "$f.log"' EXIT
    rm -f "$f.part"
    if [ -n "$filter" ]; then
      "${@:1:n}" | tee "$f.log"
      jq -nr "$filter" "$f.log" > "$f.part"
    else
      "${@:1:n}"
    fi
    if ! grep -q '[^[:space:]]' "$f.part" 2>/dev/null; then
      echo "factory: the built-in review left no report" >&2
      exit 1
    fi
    mv "$f.part" "$f"
  )
fi
shift "$n"
printf '\n%s\n' "` + ReviewReady + `"
exec "$@"`
	return slices.Concat([]string{"bash", "-c", script, "bash", report, filter, strconv.Itoa(len(review))}, review, cmd)
}

// NoReviewToResume is what a resumed review run prints, and ends on, when
// the built-in review left no report: the session it would resume is the
// review's own, not the skill's, so there is nothing to resume.
const NoReviewToResume = "factory: no report from the built-in review, so no skill session to resume"

// ResumeAfterReview is cmd, the resume of a review run, run only when the
// run's built-in review left its report.
func ResumeAfterReview(cmd ...string) []string { return resumeAfterReview(ReviewReport, cmd...) }

func resumeAfterReview(report string, cmd ...string) []string {
	const script = `grep -qs '[^[:space:]]' "$1" || { echo "$2" >&2; exit 1; }
shift 2
exec "$@"`
	return append([]string{"sh", "-c", script, "sh", report, NoReviewToResume}, cmd...)
}
