# Implement brief: rl-52 — runlog history --limit 0 panics with index out of range

- Mode: new.
- Bead type: bug.
- Worktree: /work/repo, your own clone of the repository, on branch bead/rl-52 (base main), at 3b9e1d7a5c2f4e8b0a6d9c1f7e3b5a2d8c4f6e09. Work only there, and commit there: the dispatcher takes the branch from it.
- No PR yet: the dispatcher opens it from your result.
- Test command: `go test ./...`. It must pass at the head you hand over.

## Bead

You get: `runlog history --limit 0` prints no rows and exits cleanly instead of crashing.
Watch out: nothing else about how history reads its flags changes.

A user reports that `runlog history --limit 0` crashes with `panic: runtime error: index out of range [-1]` from `cli.History`, instead of printing nothing.

## Steps to Reproduce

1. Record three runs with `runlog record`.
2. Run `runlog history --limit 0`.
3. It panics with `panic: runtime error: index out of range [-1]` in `cli.History`; an empty listing was expected.

### Design (scope)

cli/history.go (History) and cli/flags.go (limit), with a test in cli/history_test.go that fails without the fix. Out of scope: other subcommands, a flag library.

## Acceptance criteria

1. `runlog history --limit 0` prints no rows and returns no error.
2. A test in cli/history_test.go runs History with `--limit 0` over recorded runs; it fails on main and passes with the fix.
