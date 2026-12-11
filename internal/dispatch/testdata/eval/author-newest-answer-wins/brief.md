# Implement brief: rl-42 — Let runlog history filter by status and print JSON

- Mode: new.
- Worktree: /work/repo, your own clone of the repository, on branch bead/rl-42 (base main), at 3b1f0c9d2e4a5b6c7d8e9f0a1b2c3d4e5f6a7b8c. Work only there, and commit there: the dispatcher takes the branch from it.
- A run on claude-sonnet-5-5 was stopped before it finished; its commits and uncommitted edits are in the worktree. Check them (`git status`, `git log`) rather than starting over.
- No PR yet: the dispatcher opens it from your result.
- Test command: `go test ./...`. It must pass at the head you hand over, or fail only the way it fails on the untouched base branch.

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

   Go with A: drop criterion 2, ship --status alone.

2. 2026-12-03 12:49 UTC

   Keep the JSON output after all: the stopped run already built and tested it. Ship all four criteria.

## The lead's answer

It overrides your own reading of the bead.

Keep the JSON output after all: the stopped run already built and tested it. Ship all four criteria.
