# factory

A Go dispatcher and CLI (`cmd/factory`, `internal/…`) plus the skills its
agents run (`skills/`, `shared/`). How it fits together is in
[docs/dispatcher.md](docs/dispatcher.md).

- Check: `gofmt -l .` prints nothing, `go vet ./...`,
  `go tool staticcheck ./...`, `golangci-lint run ./...` and `go test ./...`
  pass. golangci-lint is a binary, not a `go tool`: install the version
  `.github/workflows/ci.yml` pins.
  The end-to-end tests in `internal/dispatch` need `bd` on PATH, run in
  parallel and take several minutes with the race detector in CI.
- The board's page is Svelte in `web/`, built into `web/dist`, which is
  committed so `go install` needs no Node: after changing `web/src`, run
  `npm run check` and `npm run build` there and commit `dist`.
- Judgment evals: `FACTORY_EVAL=1 go test -run TestEval ./internal/dispatch`
  replays recorded situations on the skills with `claude`, so it costs tokens;
  CI runs it only on PRs that touch what the agents read. A case is a run's
  brief and files plus a `case.json`, in `internal/dispatch/testdata/eval`.
- Use each agent CLI's built-ins (Claude Code, Codex, agy) before writing a
  skill of our own: where they differ from the factory and agree with each
  other, change the factory.
- Decisions belong in `internal/pipeline` as pure functions with table tests;
  `internal/dispatch` only observes and acts.
- Standard library first: wire dependencies by hand through constructors and
  use the standard `errors` package; no DI container (Wire, fx, dig,
  samber/do) or error library (samber/oops). The Go skills in
  `.agents/skills` defer to this.
- Commits: Conventional Commits (`feat:`, `fix:`, `docs:`, `refactor:`), one
  logical change each.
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
