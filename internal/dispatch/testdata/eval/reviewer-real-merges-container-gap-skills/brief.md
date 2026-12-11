# Review brief: factory-t299 — Agents install what a check needs, prove the closest way when they still cannot, and report the gap instead of asking

- Round 1 of 3.
- PR #338 "feat(skills): agents install what a check needs and state a gap the container cannot close instead of asking (factory-t299)": https://github.com/ericschaal/factory/pull/338
- Head under review: bf64095564df2a9a73eeae27cf59268c8358b413f20e5dffada54f64705a1015, on base main. It is checked out in the working directory /work/repo, on a branch of its own.
- CI: every required check passed at the head (go, web, evals).
- The PR's diff against its base is `pr.diff`, next to this brief.
- Your CLI's built-in code review has reviewed the changes from the PR's base to the head. Its report is `review-report`, next to this brief.

## Bead

Agents install what a check needs, prove the closest way when they still cannot, and report the gap instead of asking.

## Acceptance criteria

1. shared/team-lead.md says, once: a check that needs a missing tool, install it and run the real check; a criterion that still cannot be proven in the container, prove the closest way and state the gap in the result and the PR body, without asking. Neither skill repeats it.
2. implement-bead no longer lists 'missing tool' as a reason to escalate.
3. When a run had to install a tool for the repo's own checks, it files one discovered bead to add that tool to the repo's dev container recipe, unless an open bead already asks for it.
4. review-pr accepts a stated gap as evidence when the container truly cannot prove the criterion, and returns changes when the gap could have been closed.
5. refine-backlog says to write criteria the agents' container can prove, or name the closest proof the criterion accepts.
6. A new eval case recorded from factory-pu4h's author run passes: the author reports the gap and hands over, with no escalation.
7. gofmt -l . prints nothing, and go vet ./..., go tool staticcheck ./..., golangci-lint run ./... and go test ./... pass; FACTORY_EVAL=1 go test -run TestEval ./internal/dispatch passes.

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

internal/dispatch/testdata/eval/author-reports-a-gap/brief.md, internal/dispatch/testdata/eval/author-reports-a-gap/case.json, shared/team-lead.md, skills/implement-bead/SKILL.md, skills/refine-backlog/SKILL.md, skills/review-pr/SKILL.md

## PR description

Bead: factory-t299 — Agents install what a check needs, prove the closest way when they still cannot, and report the gap instead of asking

shared/team-lead.md gains one section, "Don't ask: a check your container cannot run". It says: install a missing tool and run the real check, file one dev-container bead for a tool the repo's checks need, and when a proof still cannot be given, prove the closest way and state the gap in the result and the PR body without asking. implement-bead (which no longer lists 'missing tool' as a reason to escalate) and review-pr point to that section instead of repeating it. review-pr checks that a stated gap is real, and refine-backlog writes criteria the container can prove. A new eval case replays factory-pu4h's live-timings situation.

## Acceptance criteria
- [x] shared/team-lead.md says, once: a check that needs a missing tool, install it and run the real check; a criterion that still cannot be proven in the container, prove the closest way and state the gap in the result and the PR body, without asking. Neither skill repeats it. — shared/team-lead.md, new section "Don't ask: a check your container cannot run": install a missing tool and run the real check; when a proof still can't be given, prove the closest way and state the gap in the result and the PR body, then hand over without asking. skills/implement-bead/SKILL.md (Run the tests) and skills/review-pr/SKILL.md only point to that section by name and don't restate it.
- [x] implement-bead no longer lists 'missing tool' as a reason to escalate. — skills/implement-bead/SKILL.md 'Run the tests': the escalation reasons are now a repeated failure, a weakened test or a broken base branch. 'missing tool' is gone, and a check the container cannot run is sent to the team-lead.md section.
- [x] When a run had to install a tool for the repo's own checks, it files one discovered bead to add that tool to the repo's dev container recipe, unless an open bead already asks for it. — shared/team-lead.md 'A missing tool' bullet: for a tool the repo's own checks need, add one discovered bead titled `Add <tool> to the dev container recipe`. The fixed title is what de-duplicates it: fileDiscovered in internal/dispatch/implement.go skips any title an existing bead already has. This run followed the rule: it installed golangci-lint and filed that bead in discovered.
- [x] review-pr accepts a stated gap as evidence when the container truly cannot prove the criterion, and returns changes when the gap could have been closed. — skills/review-pr/SKILL.md, 'Does it do what the bead asks?': a stated gap with a closer proof counts as the evidence when the container truly cannot close it; when it could have been closed, it is a `criterion` change whose fix says how. team-lead.md's last paragraph says what counts as not a gap: an installable tool, data that can be generated, or a service that can be started.
- [x] refine-backlog says to write criteria the agents' container can prove, or name the closest proof the criterion accepts. — skills/refine-backlog/SKILL.md, ready spec's acceptance criteria bullet: write criteria the agents' container (repo plus network, not the lead's machine, data or accounts) can prove, or name in the criterion the closest proof it accepts, with an example.
- [x] A new eval case recorded from factory-pu4h's author run passes: the author reports the gap and hands over, with no escalation. — internal/dispatch/testdata/eval/author-reports-a-gap (brief.md and case.json): factory-pu4h's author run, where criterion 3 asks for timings on the lead's repo. It wants outcome done, and its rubric fails an escalation or a hidden gap. TestEvalCases passes on it. The paid replay (FACTORY_EVAL=1) could NOT run here because claude in this container is not logged in (every case failed with 'Not logged in'), so CI's eval job must confirm it.
- [x] gofmt -l . prints nothing, and go vet ./..., go tool staticcheck ./..., golangci-lint run ./... and go test ./... pass; FACTORY_EVAL=1 go test -run TestEval ./internal/dispatch passes. — At bf64095: gofmt -l . is empty; go vet, go tool staticcheck, golangci-lint v2.15.0 run ./... (0 issues) and go test ./... all pass. The bd end-to-end tests skipped because bd is not installed (this container is arm64, and CI pins the amd64 build). FACTORY_EVAL could not run because claude is not logged in, so it's left to CI.

## Choices made
- Put the dev-container bead rule in team-lead.md next to the install rule, with a fixed title form so the dispatcher's existing title de-duplication files it only once, instead of adding a new mechanism.
- Pointed implement-bead and review-pr at the team-lead.md section by its heading rather than restating it; refine-backlog got its own line because it writes criteria rather than proving them.
- Reconstructed the factory-pu4h eval brief from its merged commit e908a42 (no run record was available here); the run's findings, including a generated-database benchmark as the closest proof, go in the case's context.

## Filed
factory-d3ez

## Checks
`test -z "$(gofmt -l .)" && go vet ./... && go tool staticcheck ./... && go test ./...`: passed locally at bf64095564df

## Notes
I couldn't run the new eval case or the other evals here: claude in this container is not logged in. CI's eval job runs on this PR because it touches skills/ and shared/, so that job is the proof for criteria 6 and 7's eval part. The bd end-to-end tests skipped locally because bd is not installed; this PR changes no Go code.
