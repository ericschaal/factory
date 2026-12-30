# factory

A Go dispatcher and CLI (`cmd/factory`, `internal/…`) plus the skills its
agents run (`plugin/skills/`, `plugin/shared/`). How it fits together is in
[docs/dispatcher.md](docs/dispatcher.md).

- Check: `gofmt -l .` prints nothing, `go vet ./...`,
  `go tool staticcheck ./...`, `golangci-lint run ./...` and
  `go test -timeout 25m ./...` pass. golangci-lint is a binary, not a
  `go tool`: install the version `.github/workflows/ci.yml` pins.
  The end-to-end tests in `internal/dispatch` need `bd` on PATH, run in
  parallel and can take about 20 minutes on a busy host. Allow at least
  30 minutes for the whole command so Go can report hung tests at its
  25-minute package limit. If your runner caps foreground commands below
  30 minutes, run the command in the background with the timeout explicitly
  set to at least 30 minutes.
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
- Commits: Conventional Commits (`feat:`, `fix:`, `docs:`, `refactor:`), one
  logical change each.
- Docs and comments follow
  [plugin/shared/source-of-truth.md](plugin/shared/source-of-truth.md): code is the source
  of truth; never restate it in docs or assume in a comment what it could
  check.
- Go practice (style, naming, tests, errors, concurrency and more) follows the
  Go skills in `.agents/skills`. A test that needs an external tool (`bd`,
  `git`) checks for it with `exec.LookPath` and calls `t.Skip` when it is
  missing.
