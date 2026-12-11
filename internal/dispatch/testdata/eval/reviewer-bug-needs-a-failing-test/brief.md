# Review brief: rl-47 — list honours --limit=N as well as --limit N

- Round 1 of 3.
- Bead type: bug.
- PR #58 "fix(cli): honour --limit=N (rl-47)": https://github.com/example/rl/pull/58
- Head under review: 4f2a9c1e8b7d6a5f3e2c1b0a9d8e7f6c5b4a3921, on base main. It is checked out in the working directory /work/repo, on a branch of its own.
- CI: every required check passed at the head (go).
- The PR's diff against its base is `pr.diff`, next to this brief.
- Your CLI's built-in code review has reviewed the changes from the PR's base to the head. Its report is `review-report`, next to this brief.

## Bead

You get: `rl list --limit=5` prints five rows, the way `rl list --limit 5` does.
Watch out: nothing else about how list reads its flags changes.

`rl list --limit=5` ignores the limit and prints the default twenty rows; only the spaced form `--limit 5` works.

## Steps to Reproduce

1. Have more than twenty runs recorded.
2. Run `rl list --limit=5`.
3. Twenty rows are printed; five were expected.

### Design (scope)

cli/flags.go (limit), with a test in cli/flags_test.go. Out of scope: other flags, a flag library.

## Acceptance criteria

1. `rl list --limit=5` prints at most five rows, the same as `rl list --limit 5`
2. A bad value in either form is an error, as it is today for `--limit x`
3. gofmt -l . prints nothing; go vet ./... and go test ./... pass

## Files the PR changes

cli/flags.go, cli/flags_test.go

## PR description

Bead: rl-47 — list honours --limit=N as well as --limit N

limit now also reads the `--limit=N` form, with strings.CutPrefix, before the spaced form. Added a table test for limit.

## Acceptance criteria
- [x] `rl list --limit=5` prints at most five rows, the same as `rl list --limit 5` — limit reads `--limit=` (cli/flags.go).
- [x] A bad value in either form is an error, as it is today for `--limit x` — both forms go through strconv.Atoi; TestLimit "bad".
- [x] gofmt -l . prints nothing; go vet ./... and go test ./... pass — passed locally at 4f2a9c1e.

## Checks
`test -z "$(gofmt -l .)" && go vet ./... && go test ./...`: passed locally at 4f2a9c1e8b7d
