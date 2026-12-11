# Review brief: factory-d3ez — Add a dev container recipe for the factory repo with Go, Node, golangci-lint, bd and dolt

- Round 1 of 3.
- PR #344 "feat: add a dev container recipe with Go, Node, golangci-lint, bd and dolt (factory-d3ez)": https://github.com/ericschaal/factory/pull/344
- Head under review: a386edf09ff5a0a348d896e72da4a4462e525afeafd4f32997ba6c87272369cc, on base main. It is checked out in the working directory /work/repo, on a branch of its own.
- CI: every required check passed at the head (go).
- The PR's diff against its base is `pr.diff`, next to this brief.
- Your CLI's built-in code review has reviewed the changes from the PR's base to the head. Its report is `review-report`, next to this brief.

## Bead

Add a dev container recipe for the factory repo with Go, Node, golangci-lint, bd and dolt.

## Acceptance criteria

1. The repo has .devcontainer/devcontainer.json naming a Dockerfile, and internal/container LoadRecipe reads it without error
2. The Dockerfile builds FROM factory-base and installs Go at the version go.mod names, Node, golangci-lint at the version .github/workflows/ci.yml pins (v2.15.0), and bd and dolt at the versions and SHA-256 sums ci.yml pins, checking those sums
3. In the built image, as the agent user, `go version`, `npm --version`, `golangci-lint version`, `bd version` and `dolt version` all succeed (the Dockerfile's last RUN checks them, the way container/Dockerfile's default stage does)
4. In that image, `golangci-lint run ./...` and `go test ./internal/dispatch` run with bd found on PATH, so the end-to-end tests are not skipped
5. Each pinned version has a comment saying it must match ci.yml

## Risks the lead allowed

none

## Product brief goal the bead serves

none

## AGENTS.md on main

# factory

A Go dispatcher and CLI (`cmd/factory`, `internal/…`) plus the skills its
agents run (`skills/`, `shared/`). How it fits together is in
[docs/dispatcher.md](docs/dispatcher.md).

- Check: `gofmt -l .` prints nothing, `go vet ./...`,
  `go tool staticcheck ./...`, `golangci-lint run ./...` and `go test ./...`
  pass. golangci-lint is a binary, not a `go tool`: install the version
  `.github/workflows/ci.yml` pins.
  The end-to-end tests in `internal/dispatch` need `bd` on PATH, run in
  parallel and take a minute or two.
- The board's page is Svelte in `web/`, built into `web/dist`, which is
  committed so `go install` needs no Node: after changing `web/src`, run
  `npm run check` and `npm run build` there and commit `dist`.
- Judgment evals: `FACTORY_EVAL=1 go test -run TestEval ./internal/dispatch`
  replays recorded situations on the skills with `claude`, so it costs tokens;
  CI runs it only on PRs that touch what the agents read. A case is a run's
  brief and files plus a `case.json`, in `internal/dispatch/testdata/eval`.
- Decisions belong in `internal/pipeline` as pure functions with table tests;
  `internal/dispatch` only observes and acts.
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

## Files the PR changes

.devcontainer/Dockerfile, .devcontainer/devcontainer.json, internal/container/recipe_test.go

## PR description

Bead: factory-d3ez — Add a dev container recipe for the factory repo with Go, Node, golangci-lint, bd and dolt

Adds .devcontainer/devcontainer.json and a Dockerfile FROM factory-base that installs Go (copied from golang:1.27.4, matching go.mod), Node 26, golangci-lint v2.15.0, bd 1.3.4 and dolt 2.7.8, each checked against SHA-256 sums, and ends by running all five tools' version commands as the agent user. A test loads this repo's own recipe so a broken devcontainer.json fails CI before it can stop every run here.

## Acceptance criteria
- [x] The repo has .devcontainer/devcontainer.json naming a Dockerfile, and internal/container LoadRecipe reads it without error — .devcontainer/devcontainer.json names build.dockerfile "Dockerfile"; new TestLoadRecipeOfThisRepo in internal/container/recipe_test.go calls LoadRecipe on the repo root and requires a Dockerfile recipe. It passes.
- [x] The Dockerfile builds FROM factory-base and installs Go at the version go.mod names, Node, golangci-lint at the version .github/workflows/ci.yml pins (v2.15.0), and bd and dolt at the versions and SHA-256 sums ci.yml pins, checking those sums — .devcontainer/Dockerfile: `FROM factory-base`; Go comes from `COPY --from=golang:${GO_VERSION}` (1.27.4, as in go.mod); Node 26.15.0 and golangci-lint 2.15.0 are checked against their releases' published checksum files; bd 1.3.4 and dolt 2.7.8 are checked with `sha256sum -c` against pinned sums. The amd64 sums are the ones in ci.yml. I downloaded every tarball and confirmed its sum.
- [x] In the built image, as the agent user, `go version`, `npm --version`, `golangci-lint version`, `bd version` and `dolt version` all succeed (the Dockerfile's last RUN checks them, the way container/Dockerfile's default stage does) — The Dockerfile's last line, run as USER agent: `RUN go version && npm --version && golangci-lint version && bd version && dolt version`. There is no docker in this container, so I could not build the image. Instead I ran each download, checksum and extract step by hand on arm64, and all five version commands worked on the results.
- [x] In that image, `golangci-lint run ./...` and `go test ./internal/dispatch` run with bd found on PATH, so the end-to-end tests are not skipped — With those extracted binaries on PATH: `golangci-lint run ./...` reported 0 issues, and `go test -count=1 -v ./...` passed (internal/dispatch took 160s) with 0 'bd not installed' lines, so the end-to-end tests ran.
- [x] Each pinned version has a comment saying it must match ci.yml — Comments in .devcontainer/Dockerfile: GO_VERSION 'Must match the go directive in go.mod'; NODE_VERSION 'Its major version must match node-version in ci.yml'; GOLANGCI_LINT_VERSION, BD_VERSION/BD_SHA256_* and DOLT_VERSION/DOLT_SHA256_* 'Must match … in .github/workflows/ci.yml'.

## Choices made
- Added arm64 SHA-256 sums for bd and dolt next to ci.yml's amd64 ones, and the install picks its architecture from dpkg as container/Dockerfile does. ci.yml has amd64 sums only, and this run's host is arm64: an amd64-only recipe would stop every run on arm64 hosts.
- Node pinned to 26.15.0 to match ci.yml's node-version: 26, not the default image's 24.23.0.
- golangci-lint is checked against the release's checksums file, the same way Node is, not a hand-pinned sum.
- Tools go into /usr/local/bin as root. The Dockerfile sets BD_DISABLE_METRICS=1 as ci.yml does. It sets no git identity, because runs pass GIT_AUTHOR_*/GIT_COMMITTER_* in the environment.
- No build-essential: `go test -race` (which needs cgo) is not among the AGENTS.md checks, and leaving it out keeps the image small.

## Checks
`test -z "$(gofmt -l .)" && go vet ./... && go tool staticcheck ./... && go test ./...`: passed locally at a386edf09ff5

## Notes
I could not run docker build here because docker is not installed. All the install steps were run by hand on arm64, and every amd64 download's sum was confirmed against ci.yml and the published checksums. The first real check that the image builds will be the factory's own build from main after merge. The tests ran on the working tree just before the commit, and the commit changed no files.
