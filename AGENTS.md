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
