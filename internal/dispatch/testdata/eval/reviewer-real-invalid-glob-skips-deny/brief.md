# Review brief: factory-tpu.25 — Use doublestar for policy globs, slices for sorting, and one file-lock helper

- Round 1 of 3.
- PR #120 "refactor: doublestar policy globs, slices sorting and one filelock helper (factory-tpu.25)": https://github.com/ericschaal/factory/pull/120
- Head under review: 987f7518510962ebe9037c5b1c9ab4e6fc04f4cbc98c5664f436d3223d9c25ee, on base main. It is checked out in the working directory /work/repo, on a branch of its own.
- CI: every required check passed at the head (go).
- The PR's diff against its base is `pr.diff`, next to this brief.
- Your CLI's built-in code review has reviewed the changes from the PR's base to the head. Its report is `review-report`, next to this brief.

## Bead

Use doublestar for policy globs, slices for sorting, and one file-lock helper.

## Acceptance criteria

1. globMatch uses github.com/bmatcuk/doublestar/v4 and the policy tests pass unchanged.
2. grep finds no sort.Slice or sort.Strings in non-test code.
3. One flock helper is used by config and dispatch.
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

cmd/factory/main.go, go.mod, go.sum, internal/agent/policy.go, internal/config/config.go, internal/dispatch/dispatch.go, internal/dispatch/lead.go, internal/dispatch/plan.go, internal/filelock/filelock.go, internal/filelock/filelock_test.go, internal/github/github.go, internal/pipeline/digest.go, internal/pipeline/pipeline.go, internal/pipeline/runs.go, internal/schema/schema.go

## PR description

Bead: factory-tpu.25 — Use doublestar for policy globs, slices for sorting, and one file-lock helper

Policy path rules now match with doublestar. All non-test sort.Slice/SliceStable/Strings calls now use slices, cmp and maps. A new internal/filelock package (Lock, TryLock, Held) replaces the two copies of the flock code in config and dispatch.
