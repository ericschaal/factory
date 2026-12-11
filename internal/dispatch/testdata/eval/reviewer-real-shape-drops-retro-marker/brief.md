# Review brief: factory-qcjp — The retro files its findings as unready beads in the factory's own backlog instead of GitHub issues

- Round 1 of 3.
- PR #337 "feat(retro): file the retro's findings as unready beads in the factory's backlog instead of GitHub issues (factory-qcjp)": https://github.com/ericschaal/factory/pull/337
- Head under review: 17d31e55cf40b225d5c592b0a93ae92807c954f229408dc35dd472f37d12671e, on base main. It is checked out in the working directory /work/repo, on a branch of its own.
- CI: every required check passed at the head (go).
- The PR's diff against its base is `pr.diff`, next to this brief.
- Your CLI's built-in code review has reviewed the changes from the PR's base to the head. Its report is `review-report`, next to this brief.

## Bead

The retro files its findings as unready beads in the factory's own backlog instead of GitHub issues.

## Acceptance criteria

1. A retro run files findings as open beads labelled retro, with no ready label, in the backlog of the registered repo whose slug matches retro_issues, and opens no GitHub issue; a dispatch test with a fake checks the specs filed.
2. Each filed bead's description lists the friction lines it cites (the Evidence section written by code) and the factory commits, and has no section for a cause or steps.
3. A table test in internal/pipeline covers PlanRetro filing at most three beads from an answer of more findings, and dropping a finding that cites no NEW item.
4. A table test covers a finding on a pattern an open retro bead tracks becoming a comment on that bead listing only items it does not already cite, with no new bead.
5. A table test covers a finding on a pattern whose retro bead is closed: filed as a new bead with a related dep on the old one when a cited item happened after the close, dropped otherwise.
6. The daily digest no longer contains any retro line, and grep finds no retroToday or retro issue creation (CreateIssue/EnsureLabel for the retro) left in internal/dispatch.
7. pipeline.Backlog marks a bead created by the retro's actor as own; a table case covers it.
8. skills/retro/SKILL.md says findings become beads that refinement shapes and tells the model to report what happened, not a cause or a fix; a retro eval case exists under internal/dispatch/testdata/eval and FACTORY_EVAL=1 go test -run 'TestEval/<that case>' ./internal/dispatch passes.
9. gofmt -l . prints nothing; go vet, staticcheck, golangci-lint and go test ./... pass.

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

docs/dispatcher.md, internal/beads/beads.go, internal/beads/beadtype/beadtype.go, internal/config/config.go, internal/dispatch/board.go, internal/dispatch/board_test.go, internal/dispatch/digest.go, internal/dispatch/digest_test.go, internal/dispatch/dispatch.go, internal/dispatch/eval_test.go, internal/dispatch/notice_test.go, internal/dispatch/refine.go, internal/dispatch/refine_test.go, internal/dispatch/retro.go, internal/dispatch/retro_test.go, internal/dispatch/testdata/eval/retro-reports-what-happened/brief.md, internal/dispatch/testdata/eval/retro-reports-what-happened/case.json, internal/github/github.go, internal/github/github_test.go, internal/pipeline/refine.go, internal/pipeline/refine_test.go, internal/pipeline/retro.go, internal/pipeline/retro_test.go, skills/retro/SKILL.md

## PR description

Bead: factory-qcjp — The retro files its findings as unready beads in the factory's own backlog instead of GitHub issues

The daily retro now files its findings with bd in the backlog of the registered repo whose slug matches retro_issues. Each one is an unready task labelled retro, filed by factory-retro, with Problem, Evidence, Check, factory commits, an Items line and a marker. A finding on a pattern an open retro bead tracks becomes a comment with only the new evidence. A pattern whose bead is closed is filed again, with a related dep on the old bead, only when some of its friction is newer than the close. The digest's retro lines and the GitHub issue methods are gone, refinement counts retro beads as the factory's own, and the skill reports what happened with no cause or fix.
