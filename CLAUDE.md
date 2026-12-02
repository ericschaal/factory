# factory

A Go dispatcher and CLI (`cmd/factory`, `internal/…`) plus the Claude Code
skills it runs (`skills/`, `shared/`). How it fits together is in
[docs/dispatcher.md](docs/dispatcher.md).

- Check: `gofmt -l .` prints nothing, `go vet ./...` and `go test ./...` pass.
  The end-to-end tests in `internal/dispatch` need `bd` on PATH and take a few
  minutes.
- Decisions belong in `internal/pipeline` as pure functions with table tests;
  `internal/dispatch` only observes and acts.
- Commits: Conventional Commits (`feat:`, `fix:`, `docs:`, `refactor:`), one
  logical change each.
- Don't change `skills/` or `shared/` unless the bead is about them: they are
  the contract the running factory uses.
- Docs (`README.md`, `docs/`) hold only intent, architecture and decisions
  with their reason, linking to the code, which is the source of truth for
  behaviour. Never restate what code does (steps, fields, tables, flags,
  failure cases), and never ask for docs to be synced with behaviour, in a
  bead's criteria or a review. If a change makes a doc line false, correct or
  delete that line; add to a doc only when intent or architecture changes.
  Text that restates code is always a `rules` review item: remove it.
