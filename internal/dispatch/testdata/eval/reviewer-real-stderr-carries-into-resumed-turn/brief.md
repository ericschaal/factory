# Review brief: factory-tpu.5 — Treat a run as limited only when it ended without a result, not when a stderr line mentions a rate limit

- Round 1 of 3.
- PR #116 "fix(agent): judge a run's limit on its last turn, not on any stderr line (factory-tpu.5)": https://github.com/ericschaal/factory/pull/116
- Head under review: 94baf1b9fcb692e82ff5fd5004a3dd63ce08187153f7112a449cc99525109541, on base main. It is checked out in the working directory /work/repo, on a branch of its own.
- CI: every required check passed at the head (go).
- The PR's diff against its base is `pr.diff`, next to this brief.
- Your CLI's built-in code review has reviewed the changes from the PR's base to the head. Its report is `review-report`, next to this brief.

## Bead

A run is treated as limited when any stderr line mentions a rate limit, even when it ended in a successful result. The bead notes that the stderr buffer is not reset when a resumed run starts a new segment.

## Acceptance criteria

1. A log that ends in a successful result is never Limit, whatever stderr says (table test with a fixture in testdata).
2. A failed result with a limit message is still Limit (existing tests pass).
3. A resumed log whose earlier segment hit a limit and whose last segment succeeded is not Limit (test).
4. gofmt -l . prints nothing; go vet ./..., go tool staticcheck ./... and go test ./... pass.

## Risks the lead allowed

none

## Product brief goal the bead serves

none

## AGENTS.md on main

# factory

A Go dispatcher and CLI (`cmd/factory`, `internal/…`) plus the Claude Code
skills it runs (`skills/`, `shared/`). How it fits together is in
[docs/dispatcher.md](docs/dispatcher.md).

- Check: `gofmt -l .` prints nothing, `go vet ./...`,
  `go tool staticcheck ./...` and `go test ./...` pass.
  The end-to-end tests in `internal/dispatch` need `bd` on PATH, run in
  parallel and take a minute or two.
- Judgment evals: `FACTORY_EVAL=1 go test -run TestEval ./internal/dispatch`
  replays recorded situations on the skills with `claude`, so it costs tokens;
  CI runs it only on PRs that touch what the agents read. A case is a run's
  brief and files plus a `case.json`, in `internal/dispatch/testdata/eval`.
- Decisions belong in `internal/pipeline` as pure functions with table tests;
  `internal/dispatch` only observes and acts.
- Commits: Conventional Commits (`feat:`, `fix:`, `docs:`, `refactor:`), one
  logical change each.
- Don't change `skills/` or `shared/` unless the bead is about them: they are
  the contract the running factory uses.
- Docs and comments follow
  [shared/source-of-truth.md](shared/source-of-truth.md): code is the source
  of truth; never restate it in docs or assume in a comment what it could
  check.

## Tests

- Tests live next to the code as `<file>_test.go`, in the same package.
- Case tables run each case with `t.Run(name, …)`, so a failure names its
  case and `go test -run 'TestX/case'` runs just that one.
- Helpers call `t.Helper()`; use `t.TempDir()` and `t.Setenv()` rather than
  creating and cleaning up by hand.
- Fixtures go in a `testdata/` directory.
- Compare with the standard library; no third-party assertion packages.
- A test that needs an external tool (`bd`, `git`) checks for it with
  `exec.LookPath` and calls `t.Skip` when it is missing.

## Files the PR changes

internal/agent/agent.go, internal/agent/agent_test.go, internal/agent/testdata/claude/failed-stderr-limit.jsonl, internal/agent/testdata/claude/resumed-open-limit.jsonl, internal/agent/testdata/claude/resumed-success.jsonl, internal/agent/testdata/claude/success-stderr-limit.jsonl, internal/agent/testdata/claude/success-trailing-stderr.jsonl

## PR description

Bead: factory-tpu.5 — Treat a run as limited only when it ended without a result, not when a stderr line mentions a rate limit

ParseLog now decides whether a run hit a limit by looking only at its last turn: the turn still open after the last result, or the turn that ended in it. A successful last result is never a limit, whatever stderr says.
