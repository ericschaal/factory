# Backlog refinement brief

Nothing else is going: you may make up to 2 beads ready this round, to keep every run slot busy.

The planner or the lead still has the beads you sent the planner: send none this round.

## Charter

1. Keep the CLI's error messages clear and consistent.
2. Keep CI fast and easy to read on failure.

## Backlog (1 beads you may touch)

### app-f5 — Print failing test output in the CI test step

task, P3, open, the factory's, closable

Description:
Follow-up from the review of PR #64: `.github/workflows/ci.yml` runs `go test ./...` quietly, so when a subtest hangs or fails in CI the log hides which test was running. Update the `Test` step in `.github/workflows/ci.yml` to run `go test -v ./...` so CI logs show the failing test.
