# Review brief: factory-p8i.3 — Add factory drop <bead> to drop a bead from the terminal

- Round 1 of 3.
- PR #91 "feat(cli): add factory drop to drop a bead from the terminal (factory-p8i.3)": https://github.com/ericschaal/factory/pull/91
- Head under review: 653543866c970a64b205c1d1ae48d7afdf88503812780de5e12a6a614dd0c1dc, on base main. It is checked out in the working directory /work/repo, on a branch of its own.
- CI: every required check passed at the head (go).
- The PR's diff against its base is `pr.diff`, next to this brief.
- Your CLI's built-in code review has reviewed the changes from the PR's base to the head. Its report is `review-report`, next to this brief.

## Bead

Add factory drop <bead> to drop a bead from the terminal.

## Acceptance criteria

1. factory drop <bead> writes the drop request and prints that the dispatcher drops it on its next tick, or when factory run starts if the dispatcher is not running
2. On a closed bead it writes nothing and prints already dropped, or merged, too late; it exits non-zero only when the bead cannot be read
3. factory status shows a drop-requested bead as dropping until it closes
4. A test in cmd/factory parses factory drop <bead>, and a test covers the closed-bead message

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
  The end-to-end tests in `internal/dispatch` need `bd` on PATH and take a few
  minutes.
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

README.md, cmd/factory/main.go, cmd/factory/main_test.go, docs/dispatcher.md, internal/dispatch/drop_test.go, internal/dispatch/lead.go, internal/dispatch/lead_test.go

## PR description

Bead: factory-p8i.3 — Add factory drop <bead> to drop a bead from the terminal

Adds `factory drop <bead>`. It writes the same drop request as /drop through the shared requestDrop and tooLateToDrop, and says whether the dispatcher acts on its next tick or when factory run starts. factory status lists drop-requested beads, deferred ones included, as "dropping" until they close.
