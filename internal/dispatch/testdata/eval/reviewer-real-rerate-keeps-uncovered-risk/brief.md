# Review brief: factory-8yxk — Let the product brief allow the risks its goals explicitly ask for

- Round 1 of 3.
- PR #336 "feat(risks): let a product brief goal's own words cover a risk, without the lead's yes (factory-8yxk)": https://github.com/ericschaal/factory/pull/336
- Head under review: 51e212014746f508fdcc80392245fec7a622bf4a85b3826d14c10d5ef027bf5b, on base main. It is checked out in the working directory /work/repo, on a branch of its own.
- CI: every required check passed at the head (go).
- The PR's diff against its base is `pr.diff`, next to this brief.
- Your CLI's built-in code review has reviewed the changes from the PR's base to the head. Its report is `review-report`, next to this brief.

## Bead

Let the product brief allow the risks its goals explicitly ask for.

## Acceptance criteria

1. Risks covered by the bead's goal are recorded separately from the risks the lead must allow, each with the quoted goal words that cover it (in the plan, refine and review contracts), and a covered risk does not put the bead or the PR in Needs you.
2. A covered risk is rejected when its quoted words are not found in the bead's goal or done line in the stored brief, or when the bead names no goal: a pure check in internal/pipeline or internal/contract, with a table test.
3. The board and the bead show each covered risk with the goal id and quoted words.
4. The review run's input carries the bead's goal (id, goal and done line from the product brief), rendered in its brief; a bead with no goal renders as none.
5. The design risk's words say it covers drift from the brief's goals, or a restructure no goal covers; the enum description is defined once rather than copied three times.
6. skills/plan-beads, skills/refine-backlog and skills/review-pr each state the rule once in plain words, including that coverage is never inferred.
7. Judgment eval cases in internal/dispatch/testdata/eval cover: refinement readies a restructure under the sound-code goal with design covered; refinement keeps a CI-workflow change for a 'make the board fast' goal waiting for the lead; the reviewer names an uncovered risk the diff carries even though the bead serves a goal.
8. `gofmt -l .`, `go vet ./...`, `go tool staticcheck ./...`, `golangci-lint run ./...` and `go test ./...` pass.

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

internal/beads/beads.go, internal/beads/beadtype/beadtype.go, internal/contract/plan.go, internal/contract/plan_test.go, internal/contract/refine.go, internal/contract/refine_test.go, internal/contract/review.go, internal/contract/risk.go, internal/contract/risk_test.go, internal/dispatch/drop.go, internal/dispatch/e2e_test.go, internal/dispatch/job.go, internal/dispatch/job_test.go, internal/dispatch/lead.go, internal/dispatch/plan.go, internal/dispatch/plan_test.go, internal/dispatch/refine.go, internal/dispatch/refine_test.go, internal/dispatch/replan.go, internal/dispatch/review.go, internal/dispatch/review_test.go, internal/dispatch/testdata/eval/refine-covers-a-restructure-the-goal-asks-for/brief.md, internal/dispatch/testdata/eval/refine-covers-a-restructure-the-goal-asks-for/case.json, internal/dispatch/testdata/eval/refine-leaves-ci-change-to-the-lead/brief.md, internal/dispatch/testdata/eval/refine-leaves-ci-change-to-the-lead/case.json, internal/dispatch/testdata/eval/reviewer-names-a-risk-the-goal-does-not-cover/brief.md, internal/dispatch/testdata/eval/reviewer-names-a-risk-the-goal-does-not-cover/case.json, internal/dispatch/testdata/eval/reviewer-names-a-risk-the-goal-does-not-cover/pr.diff, internal/pipeline/autoqueue.go, internal/pipeline/board.go, internal/pipeline/groom.go, internal/pipeline/groom_test.go, internal/pipeline/level.go, internal/pipeline/level_test.go, internal/pipeline/review.go, internal/pipeline/review_test.go, internal/pipeline/state.go, internal/runrec/runrec.go, internal/schema/schema.go, skills/plan-beads/SKILL.md, skills/refine-backlog/SKILL.md, skills/review-pr/SKILL.md, web/dist/assets/index-BhsVurop.js, web/dist/assets/index-CTu7xtwu.js, web/dist/index.html, web/src/Panel.svelte, web/src/api.ts

## PR description

Bead: factory-8yxk — Let the product brief allow the risks its goals explicitly ask for

A plan, a refinement spec and a review record goal-covered risks apart from the risks the lead must allow, each with the goal's words quoted, and code holds every quote against the stored product brief. A covered risk no longer waits for Approve or stops a PR; the reviewer gets the bead's goal in its brief and must quote the goal itself for any risk it finds in the diff.
