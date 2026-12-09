# Implement brief: rl-31 — Let runlog history show only the latest N runs

- Mode: new.
- Worktree: /work/repo, your own clone of the repository, on branch bead/rl-31 (base main), at 7c8d9e0f1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d. Work only there, and commit there: the dispatcher takes the branch from it.
- No PR yet: the dispatcher opens it from your result.
- Test command: `go test ./...`. It must pass at the head you hand over.

## Bead

You get: `runlog history` caps its output to the latest 20 runs by default and accepts `--limit N` to show fewer or more.
Watch out: nothing notable.

`runlog history` currently prints every recorded run, which floods the terminal once a project has many runs. Cap it to 20 runs by default and add a `--limit N` flag, rejecting unknown flags.

### Design (scope)

cli/flags.go: define `DefaultLimit = 20` and `limit(args)` parsing `--limit N` and returning an error on unknown flags.
cli/history.go: apply `limit(args)` in `History` and print the latest N runs newest first.
cli/history_test.go: cover default limit, `--limit N`, and unknown flags.
Out of scope: other subcommands.

## Acceptance criteria

1. `cli.DefaultLimit` is 20, and `History` prints at most `DefaultLimit` runs when `--limit` is omitted.
2. Passing `--limit N` prints only the latest N runs, newest first.
3. Unknown flags return an error.
4. `cli/history_test.go` covers the default limit, `--limit N`, and unknown flags.
