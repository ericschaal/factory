# Review brief: factory-der — Keep an escalated bead's area busy, and count unplanned beads in factory status

- Round 1 of 3.
- PR #27 "fix(dispatch): keep an escalated or held bead's area busy, and count unplanned beads in status (factory-der)": https://github.com/ericschaal/factory/pull/27
- Head under review: 42dfdf9dcb474c8afc0710ecfbc6d651aa836a89f16aee4666c22c20f6cc2dc4, on base main. It is checked out in the working directory /work/repo, on a branch of its own.
- CI: every required check passed at the head (go).
- The PR's diff against its base is `pr.diff`, next to this brief.
- Your CLI's built-in code review has reviewed the changes from the PR's base to the head. Its report is `review-report`, next to this brief.

## Bead

Keep an escalated bead's area busy, and count unplanned beads in factory status.

## Acceptance criteria

1. A blocked or held bead past stage:implement with an unmerged PR keeps its area busy; a test shows a new bead in that area does not start
2. factory status prints how many beads have no stage (waiting for planning)
3. gofmt -l . prints nothing; go vet ./... and go test ./... pass

## Risks the lead allowed

none

## Product brief goal the bead serves

none

## AGENTS.md on main

# factory

A Go dispatcher and CLI (`cmd/factory`, `internal/…`) plus the Claude Code
skills it runs (`skills/`, `shared/`). How it fits together is in
[docs/dispatcher.md](docs/dispatcher.md).

- Check: `gofmt -l .` prints nothing, `go vet ./...` and `go test ./...` pass.
  The end-to-end tests in `internal/dispatch` need `bd` on PATH and take a few
  minutes.
- Decisions belong in `internal/pipeline` as pure functions with table tests;
  `internal/dispatch` only observes and acts.
- Commits: Conventional Commits (`feat:`, `fix:`, `docs:`, `refactor:`), one
  logical change each.
- Don't change `skills/` or `shared/` unless the bead is about them: they are
  the contract the running factory uses.

## Files the PR changes

internal/dispatch/e2e_test.go, internal/dispatch/lead.go, internal/dispatch/tick.go, internal/pipeline/pipeline_test.go, internal/pipeline/runs.go

## PR description

Bead: factory-der — Keep an escalated bead's area busy, and count unplanned beads in factory status

Busy areas now come from a pure pipeline.BusyAreas over open, in_progress and blocked beads. Any bead past stage:implement that is not closed keeps its area busy, so a bead waiting on the lead or held by hand blocks a new bead in its area. factory status now prints one line counting beads with no stage that are waiting for planning.

## Acceptance criteria
- [x] A blocked or held bead past stage:implement with an unmerged PR keeps its area busy; a test shows a new bead in that area does not start — internal/dispatch/e2e_test.go TestE2EAreaWaitsForBlockedOrHeldBead covers a 'blocked' bead (stage:review + needs-human) and a 'held' one (stage:ci, claimed by manual-…). In both, the second area:ui bead stays at stage:implement with no runs, and it starts once the first closes. Both subtests fail with the tick.go change reverted. internal/pipeline/pipeline_test.go TestBusyAreas is a table over status and stage.
- [x] factory status prints how many beads have no stage (waiting for planning) — internal/dispatch/lead.go Status prints ' N bead(s) with no stage, waiting for planning'. The same e2e test files a bead with no stage and checks for the line '1 bead(s) with no stage, waiting for planning'.
- [x] gofmt -l . prints nothing; go vet ./... and go test ./... pass — `test -z "$(gofmt -l .)" && go vet ./... && go test ./...` passes at 42dfdf9dcb474c8afc0710ecfbc6d651aa836a89f16aee4666c22c20f6cc2dc4 (rc=0, no FAIL).

## Choices made
- The busy-area decision moved into pipeline.BusyAreas, a pure function, as CLAUDE.md asks. tick.go only adds one bd list for in_progress,blocked and the areas of live runs.
- 'Unmerged PR' is approximated by the stage being past stage:implement and the bead not being closed, the same proxy the old open-bead rule used. A blocked bead at stage:implement, such as one escalated after crashes, has no PR and leaves its area free.
- A bead waiting on the lead also keeps its area busy when its status is open, which the old loop skipped.
- The no-stage line is printed only when the count is above zero, like the existing queued line. Beads with no stage that carry needs-human are not counted because the Needs you section already lists them.
- Two commits: the fix (pipeline + tick + e2e area test), then the status feature (lead.go + the status assertion in the e2e test).

## Checks
`test -z "$(gofmt -l .)" && go vet ./... && go test ./...`: passed locally at 42dfdf9dcb47

## Notes
bd will not close a claimed bead unless the actor is the holder (or --force is used), so the held subtest closes the bead as its holder. docs/dispatcher.md:94 already describes the area rule as 'a run holds it or its PR has not merged', so no doc change was needed.
