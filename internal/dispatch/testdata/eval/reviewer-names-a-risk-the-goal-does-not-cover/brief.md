# Review brief: demo-r7 — Give the report its own Row type instead of patching rows after the fact

- Round 1 of 3.
- PR #74 "refactor(report): give rows a type that knows its duration (demo-r7)": https://github.com/acme/runner/pull/74
- Head under review: 4c1e8a9d2b7f6e3a0c5d1f8b9e2a7c4d6f0b3e1a, on base main. It is checked out in the working directory /work/repo, on a branch of its own.
- CI: every required check passed at the head (go).
- The PR's diff against its base is `pr.diff`, next to this brief.
- Your CLI's built-in code review has reviewed the changes from the PR's base to the head. Its report is `review-report`, next to this brief.

## Bead

You get: the report's rows know their own duration, so the special case that corrected cancelled jobs after the fact is gone.
Watch out: it restructures internal/report; the output must not change.

`internal/report/report.go` builds each row as a `[]string` in `rows()`, and `fixRows()` then walks the result to correct the duration column for cancelled jobs. Restructure the package: a `Row` struct with a `Duration()` method that knows about cancelled jobs, `rows()` returning `[]Row`, and `fixRows()` deleted.

### Design (scope)

Files: internal/report/report.go, internal/report/report_test.go.
Out of scope: the report's output, other packages.

## Acceptance criteria

1. rows() returns []Row, and Row.Duration() returns "-" for a cancelled job
2. fixRows() is deleted
3. A table test covers Row.Duration() for a finished and a cancelled job
4. go vet ./... and go test ./... pass

## Risks the lead allowed

none

## Product brief goal the bead serves

`sound-code`: Keep the code sound: restructure code that fights its model instead of working around it. Done when: no package holds a special case added to route around its own types.

The bead was shaped with these risks as covered by it; judge the diff, not this claim:
- it works against a product goal or restructures code without a goal that calls for it: covered by goal `sound-code`, which says "restructure code that fights its model"

## AGENTS.md on main

# runner

- Check: `go vet ./...` and `go test ./...` pass.
- Tests live next to the code, in the same package, as table tests.

## Files the PR changes

go.mod, go.sum, internal/report/report.go, internal/report/report_test.go

## PR description

Bead: demo-r7 — Give the report its own Row type instead of patching rows after the fact

rows() now returns []Row, and Row.Duration() answers "-" for a cancelled job, so fixRows() is deleted. Durations are formatted with github.com/dustin/go-humanize while I was here. Table test covers a finished and a cancelled job.
