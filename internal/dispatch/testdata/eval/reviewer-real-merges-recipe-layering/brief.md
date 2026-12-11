# Review brief: factory-xl04 — Layer the agent tools onto a repo's own Dockerfile, so a recipe starts from any standard image and names nothing of the factory

- Round 1 of 3.
- PR #348 "feat: layer the agent tools onto a repo's own recipe Dockerfile (factory-xl04)": https://github.com/ericschaal/factory/pull/348
- Head under review: bbec147ff38de2d11519ced7e48171db938ca51dc9a2f2236015cc0737fb91c0, on base main. It is checked out in the working directory /work/repo, on a branch of its own.
- CI: every required check passed at the head (go).
- The PR's diff against its base is `pr.diff`, next to this brief.
- Your CLI's built-in code review has reviewed the changes from the PR's base to the head. Its report is `review-report`, next to this brief.

## Bead

Layer the agent tools onto a repo's own Dockerfile, so a recipe starts from any standard image and names nothing of the factory.

## Acceptance criteria

1. A recipe Dockerfile is built first, then layered with the agent tools; a test with a fake Docker shows both builds in order and that the layer build receives the recipe's tag as RECIPE_IMAGE.
2. A recipe whose final image is not Debian or Ubuntu (e.g. node:26-alpine) fails with a message that says Debian or Ubuntu is needed and to use the -bookworm (or -slim Debian) variant of the same image; a test covers the message.
3. A recipe that still starts FROM factory-base builds and its runs work.
4. .devcontainer/Dockerfile names no factory image, and building the repo image on arm64 (Colima) succeeds with go, node, npm, golangci-lint, bd and dolt on the agent's PATH.
5. After layering, the build runs a check as the agent user and fails with a clear message when it cannot run the agent tools; a test covers it.
6. A devcontainer.json with `features` is rejected with a message saying features are not supported and to install the tools in the Dockerfile; a table test in internal/container covers it.
7. No error text or doc tells a repo to write FROM factory-base.
8. go vet, staticcheck, golangci-lint and go test ./... pass.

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

.devcontainer/Dockerfile, container/Dockerfile, container/layer.Dockerfile, docs/containers.md, embed_test.go, internal/container/recipe.go, internal/container/recipe_test.go, internal/dispatch/docker.go, internal/dispatch/docker_test.go

## PR description

Bead: factory-xl04 — Layer the agent tools onto a repo's own Dockerfile, so a recipe starts from any standard image and names nothing of the factory

A recipe Dockerfile is now built as factory-recipe-<repo>, then given the agents by the same layer.Dockerfile step an `image:` recipe gets. So a recipe is a plain Debian or Ubuntu Dockerfile and names nothing of the factory. The layer checks as uid 1000 that timeout, git and the agent CLIs start. When the layer fails, the error names the fixes: use a Debian variant of the image, and install tools system-wide or as uid 1000. LoadRecipe now refuses devcontainer `features` instead of silently dropping them. This repo's own recipe now starts FROM golang and copies Node from the node image of the same Debian release.

## Acceptance criteria
- [x] A recipe Dockerfile is built first, then layered with the agent tools; a test with a fake Docker shows both builds in order and that the layer build receives the recipe's tag as RECIPE_IMAGE. — internal/dispatch/docker_test.go TestBuildRecipe/dockerfile: a fake docker logs the builds factory-base, then factory-recipe-acme-app (GO=1.27), then factory-repo-acme-app with RECIPE_IMAGE=factory-recipe-acme-app. It fails against the old docker.go.
- [x] A recipe whose final image is not Debian or Ubuntu (e.g. node:26-alpine) fails with a message that says Debian or Ubuntu is needed and to use the -bookworm (or -slim Debian) variant of the same image; a test covers the message. — layerFailure in internal/dispatch/docker.go and the apt-get refusal in container/layer.Dockerfile both say the image must be Debian or Ubuntu and to use the Debian variant of the same image (node:26-bookworm-slim instead of node:26-alpine). TestBuildRecipe/layer_fails checks the Go message. The alpine case of TestLayerDockerfile in embed_test.go checks the Dockerfile's message but needs docker, which this container cannot run.
- [x] A recipe that still starts FROM factory-base builds and its runs work. — The layer's user step, run twice, keeps uid 1000 and the same home: I ran the same useradd/userdel sequence on Ubuntu 24.04 here with a test user, and it exits 0 with the same uid and gid. The new 'layered twice' case in TestLayerDockerfile layers an already layered image, which is what a recipe FROM factory-base is. It skips here, since containers cannot run in this sandbox.
- [x] .devcontainer/Dockerfile names no factory image, and building the repo image on arm64 (Colima) succeeds with go, node, npm, golangci-lint, bd and dolt on the agent's PATH. — .devcontainer/Dockerfile is now FROM golang:${GO_VERSION}-trixie, with Node COPY'd from node:${NODE_VERSION}-trixie-slim, then golangci-lint, bd and dolt. It has no factory image and no libatomic1 line, and it checks the tools as USER 1000. NOT PROVEN: I could not build it, on arm64 or otherwise. dockerd starts here, but builds fail with 'unshare: operation not permitted'. The lead should build it once on Colima arm64.
- [x] After layering, the build runs a check as the agent user and fails with a clear message when it cannot run the agent tools; a test covers it. — container/layer.Dockerfile ends with a check run as user agent: it starts timeout, git, claude, agy and codex, and on failure prints the output plus "factory: '<cmd>' fails as user agent (uid 1000, HOME=/home/agent): install the recipe's tools system-wide or as uid 1000". The 'tool for root alone' case in embed_test.go needs docker. TestBuildRecipe/layer_fails checks that the Go error says the same. I ran the loop under dash locally and it behaves as intended.
- [x] A devcontainer.json with `features` is rejected with a message saying features are not supported and to install the tools in the Dockerfile; a table test in internal/container covers it. — internal/container/recipe_test.go TestLoadRecipe/features expects the error 'features are not supported: install the tools in the recipe's Dockerfile'. An empty features {} is still accepted.
- [x] No error text or doc tells a repo to write FROM factory-base. — Searching the repo for 'FROM factory' finds no error text or doc. docs/containers.md now says a recipe is a normal Debian or Ubuntu image or Dockerfile, and to install tools system-wide or as uid 1000.
- [x] go vet, staticcheck, golangci-lint and go test ./... pass. — gofmt, go vet, staticcheck, golangci-lint run ./... (0 issues) and go test ./... all pass at bbec147.

## Choices made
- Kept the old factory-base build and lock order: build base first, then the recipe (which may still be FROM factory-base), then the layer, all under baseMu.
- The layer step's Go error states both requirements (Debian/Ubuntu, and tools runnable as uid 1000). sh.Error keeps only the first 600 bytes of docker's output, so the Dockerfile's own message near the end would be cut off.
- A devcontainer.json with an empty features {} is accepted; only one with entries is refused.
- Node is copied from node:<ver>-trixie-slim onto golang:<ver>-trixie, with the npm and npx links recreated, so both images come from the same Debian release. The golang image's gcc brings libatomic1 and libstdc++.
- This repo's recipe checks its tools as USER 1000 with HOME=/tmp, then goes back to USER root.

## Filed
factory-rcp9

## Checks
`test -z "$(gofmt -l .)" && go vet ./... && go tool staticcheck ./... && go test ./...`: passed locally at bbec147ff38d

## Notes
Gap: no Docker build could run in this container. I installed docker.io and dockerd starts with vfs, but every build fails with 'unshare: operation not permitted'. So these were not exercised for real: building .devcontainer/Dockerfile (criterion 4, including on arm64 Colima), and the docker-backed cases of TestLayerDockerfile (alpine message, layered twice, tool for root alone). Those tests skip without a daemon and will run wherever docker works. What was proven instead: the fake-docker TestBuildRecipe, a dash run of the check loop, and the useradd/userdel re-layering sequence on Ubuntu 24.04. The node:26.15.0-trixie-slim and golang:1.27.4-trixie tags are assumed to exist and should be confirmed on the first build.
