# Backlog refinement brief

The queue has room for 2: you may make up to 2 beads ready this round.

The planner or the lead still has the beads you sent the planner: send none this round.

## Product brief

A small command-line tool.

- Focus goal `clear-errors`: Keep the CLI's error messages clear and consistent. Done when: every command's error names the flag or file at fault.
- Goal `fast-ci`: Keep CI fast and easy to read on failure. Done when: a failing CI run names the failing test in its log.

## Backlog (1 beads you may touch)

### app-f5 — Print failing test output in the CI test step

task, P3, open, the factory's, closable

Description:
Follow-up from the review of PR #64: `.github/workflows/ci.yml` runs `go test ./...` quietly, so when a subtest hangs or fails in CI the log hides which test was running. Update the `Test` step in `.github/workflows/ci.yml` to run `go test -v ./...` so CI logs show the failing test.
