# Backlog refinement brief

The queue has room for 2: you may make up to 2 beads ready this round.

The planner or the lead still has the beads you sent the planner: send none this round.

## Product brief

A small command-line tool that runs jobs and reports on them.

- Focus goal `sound-code`: Keep the code sound: restructure code that fights its model instead of working around it. Done when: no package holds a special case added to route around its own types.
- Goal `clear-errors`: Keep the CLI's error messages clear and consistent. Done when: every command's error names the flag or file at fault.

## Backlog (1 beads you may touch)

### app-r7 — Give the report its own Row type instead of patching rows after the fact

task, P3, open, the factory's, closable

Description:
Follow-up from the review of PR #71: `internal/report/report.go` builds each row as a `[]string` in `rows()`, and `fixRows()` then walks the result to correct the duration column for cancelled jobs, a special case added to route around `rows()`. Restructure the package: a `Row` struct with a `Duration()` method that knows about cancelled jobs, `rows()` returning `[]Row`, and `fixRows()` deleted. `internal/report/report_test.go` covers the output and must keep passing unchanged. No other package imports `report`'s unexported functions.
