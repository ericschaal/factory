# Review brief: factory-7k0.2 — Spread runs across a stage's model list, skip limited providers, and prefer a non-author reviewer

- Round 1 of 3.
- PR #87 "feat: spread runs over a stage's models, skip limited providers and prefer a non-author reviewer (factory-7k0.2)": https://github.com/ericschaal/factory/pull/87
- Head under review: d55443863440c97a859035a4fcd1e57f32bbb370befdcec49eb136078f22ca09, on base main. It is checked out in the working directory /work/repo, on a branch of its own.
- CI: every required check passed at the head (go).
- The PR's diff against its base is `pr.diff`, next to this brief.
- Your CLI's built-in code review has reviewed the changes from the PR's base to the head. Its report is `review-report`, next to this brief.

## Bead

Spread runs across a stage's model list, skip limited providers, and prefer a non-author reviewer.

## Acceptance criteria

1. pipeline.PickModel(list, paused, lastStart, avoid) drops models whose provider is paused, prefers models not in avoid when any remain, then picks the least recently started (ties in list order), and reports false when every model is paused; table tests cover each rule and the all-paused case.
2. Implement, implement_retry and review picks go through PickModel; review passes the models that authored runs on the bead as avoid; a bead's model: label still overrides the list.
3. Last start per model comes from the event log, so rotation spreads runs even with a cap of 1; a dispatch test shows two consecutive implement starts on a two-model list use different models.
4. A stage whose models are all paused waits, and starts again on the tick after the earliest reset.
5. A changes run whose author's provider is paused starts a new session on PickModel's choice instead of waiting.
6. gofmt -l . prints nothing; go vet ./..., go tool staticcheck ./... and go test ./... pass.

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

config.example.toml, docs/dispatcher.md, internal/config/config.go, internal/dispatch/e2e_test.go, internal/dispatch/tick.go, internal/events/events.go, internal/events/events_test.go, internal/pipeline/implement.go, internal/pipeline/models.go, internal/pipeline/pipeline.go, internal/pipeline/pipeline_test.go, internal/pipeline/state.go, internal/pipeline/state_test.go

## PR description

Bead: factory-7k0.2 — Spread runs across a stage's model list, skip limited providers, and prefer a non-author reviewer

Implement, implement_retry and review runs pick from their whole model list with pipeline.PickModel. It drops models whose provider is at its usage limit, avoids the bead's authors for review when another model is left, and takes the least recently started model, using last starts indexed from every repo's event log. A run whose models are all paused waits, and a changes run whose author's provider is paused starts fresh on another model.
