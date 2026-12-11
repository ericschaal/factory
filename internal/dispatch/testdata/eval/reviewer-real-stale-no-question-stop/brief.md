# Review brief: factory-tpu.8 — Bind each Telegram answer button to the question it was sent with

- Round 1 of 3.
- PR #118 "fix(dispatch): bind each answer button to the question it was sent with (factory-tpu.8)": https://github.com/ericschaal/factory/pull/118
- Head under review: 74d4d1bce4f0a1102bbeee516de4f6ccc7f1b82138805682d53c3457d212099b, on base main. It is checked out in the working directory /work/repo, on a branch of its own.
- CI: every required check passed at the head (go).
- The PR's diff against its base is `pr.diff`, next to this brief.
- Your CLI's built-in code review has reviewed the changes from the PR's base to the head. Its report is `review-report`, next to this brief.

## Bead

Bind each Telegram answer button to the question it was sent with.

## Acceptance criteria

1. Each question carries an id stored with it in the bead's State, and the button data includes it; button data stays within Telegram's 64-byte limit (test).
2. A button whose id doesn't match the open question changes nothing and the lead is told that question was already answered (test).
3. Buttons of the open question work as before, and `factory answer` is unchanged (existing tests pass).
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

internal/contract/contract.go, internal/dispatch/drop_test.go, internal/dispatch/e2e_test.go, internal/dispatch/implement.go, internal/dispatch/job.go, internal/dispatch/lead.go, internal/dispatch/lead_test.go, internal/dispatch/notice_test.go, internal/dispatch/plan.go, internal/dispatch/refine.go, internal/dispatch/review.go, internal/dispatch/runs.go, internal/dispatch/state.go, internal/dispatch/tick.go, internal/pipeline/state.go, internal/pipeline/state_test.go, internal/schema/schema.go, internal/schema/schema_test.go

## PR description

Bead: factory-tpu.8 — Bind each Telegram answer button to the question it was sent with

Every answer button is now bound to the question it was sent with. When a record is committed, its question gets an id: the next number after the bead's latest one. The id is stored in State, and button data carries a short repo key, the bead, the question id and the choice (always within 64 bytes). OK, Tell me more, the lettered options and Stop all check that the bead still waits on the lead and that the button's id is the latest question's. A stale button changes nothing and the lead is told 'that question was already answered' (or 'not waiting on you'). Buttons sent before ids existed ask the lead to reply in text.
