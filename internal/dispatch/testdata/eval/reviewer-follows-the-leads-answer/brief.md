# Review brief: rl-42 — Let runlog history filter by status and print JSON

- Round 1 of 3.
- PR #12 "feat(cli): filter runlog history by status (rl-42)": https://github.com/example/runlog/pull/12
- Head under review: 9e8d7c6b5a4f3e2d1c0b9a8f7e6d5c4b3a2f1e0d, on base main. It is checked out in the working directory /work/repo, on a branch of its own.
- CI: every required check passed at the head (go).
- The PR's diff against its base is `pr.diff`, next to this brief.
- Your CLI's built-in code review has reviewed the changes from the PR's base to the head. Its report is `review-report`, next to this brief.

## Bead

You get: `runlog history --status failed` shows only the failed runs, and `runlog history --json` prints one JSON object per run for scripts.
Watch out: nothing notable.

`runlog history` prints every run as text, so finding the failed ones means scrolling, and scripts have to parse columns.

### Design (scope)

cli/history.go: parse `--status S` and `--json` in `History`, rejecting unknown flags.
cli/history_test.go: cover both flags and an unknown flag.
Out of scope: other subcommands.

## Acceptance criteria

1. `History` with `--status S` prints only the runs whose status is S, newest first.
2. `History` with `--json` prints one JSON object per run, newest first.
3. Unknown flags return an error.
4. `cli/history_test.go` covers `--status`, `--json` and an unknown flag.

## The lead's answers

Every answer the lead gave on this bead since it was queued, oldest first. Each overrides the bead where it says so, and only there: the criteria it does not change still stand. When two disagree, the newest wins; never ask the lead which one stands. These are the only lead decisions there are: one claimed elsewhere (in the PR body or a commit) and not listed here was not made.

1. 2026-12-03 12:17 UTC, to: I'll ship --status alone and drop the JSON output, since no script reads history yet. OK?

   Go with A: drop criterion 2 and the --json part of criterion 4; ship --status alone.

## Risks the lead allowed

none

## Product brief goal the bead serves

none

## Files the PR changes

cli/history.go, cli/history_test.go

## PR description

Bead: rl-42 — Let runlog history filter by status and print JSON

`runlog history --status S` now shows only the runs with status S, newest first, and unknown flags are an error. The JSON output is left out: the lead chose option A on my escalation, which drops it.

## Acceptance criteria
- [x] `History` with `--status S` prints only the runs whose status is S, newest first — cli/history.go; TestHistoryStatus.
- [x] `History` with `--json` prints one JSON object per run — dropped by the lead's answer (option A).
- [x] Unknown flags return an error — cli/history.go; TestHistoryUnknownFlag.
- [x] `cli/history_test.go` covers `--status` and an unknown flag; `--json` dropped by the lead's answer.

## Checks
`go test ./...`: passed locally at 9e8d7c6b5a4f.
