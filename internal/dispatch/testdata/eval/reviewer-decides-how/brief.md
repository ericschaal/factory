# Review brief: factory-eiz — Stop sending a check that is red on main to PR authors

- Round 3 of 3.
- PR #32 "feat(dispatch): wait instead of sending a check that is red on main to the author (factory-eiz)": https://github.com/ericschaal/factory/pull/32
- Head under review: 2e4aa608411335456bbefa6276f89ca37297ab320b94f3dbafcd22ae36b7a97b, on base main. It is checked out in the working directory /work/repo, on a branch of its own.
- CI: every required check passed at the head (go).
- The PR's diff against its base is `pr.diff`, next to this brief.
- Your CLI's built-in code review has reviewed the changes from the PR's base to the head. Its report is `review-report`, next to this brief.
- Last reviewed head: 621b344563f2410c02b7bb52c0927fcfa2e1a4496df35d27d480ab2453a3f9f8. The PR's own changes since then are `since.diff` (a merge of main is left out). Files: internal/pipeline/ci.go, internal/pipeline/ci_test.go.

## Bead

Nothing watches CI on the default branch. When main is red, every PR whose update picks that up fails CI and goes to its author, who cannot fix it: the author either calls it flaky (a wrong "Fix flaky" bead and a rerun per PR) or escalates, so one cause becomes one question per bead.

### Design (scope)

Files: internal/github/github.go (read checks at a ref), internal/dispatch/tick.go (observe once per repo per tick), internal/pipeline/ci.go (TriageCI), tests, docs/dispatcher.md.
Read the checks at the default branch's head once per repo per tick. In TriageCI, when every failed PR check also fails on main, wait: no move to changes, no rerun, no flaky bead. Send one notice per red main sha naming the checks. The merge line keeps running, so a fix-forward PR can merge.
Out of scope: automatic reverts, holding the merge line.

## Acceptance criteria

1. Each tick the dispatcher reads the checks at the default branch's head, one GitHub call per repo
2. TriageCI waits (no move to changes, no rerun, no flaky bead) when every failed PR check also fails on main; a table test covers it
3. One notice is sent per red main sha, naming the checks; the merge line is not held
4. gofmt -l . prints nothing; go vet ./... and go test ./... pass

## Earlier items (still open after the last review)

3. [bug] internal/pipeline/ci.go:142 — waitForMain's comment says a red PR waits while main's new head 'has not reported yet', but the code does not do this. Right after a push to main, GitHub may not have created the head's check runs yet. Then github.Evaluate returns CI{State: "pending"} with empty Failed and Pending, or with required checks configured, a missing required check sets State to pending without adding it to Pending. A PR red on a check that is also red on main hits the default case and goes to its author for that tick, with a ci record. That is the outcome this bead is meant to prevent. The 'running' test helper only covers the case where main already lists the check as IN_PROGRESS. → In waitForMain, when v.Main.State is "pending", treat a failed PR check that main does not report as running (wait), not as the PR's own. Once main settles (pass or fail), an unreported check is the PR's own again, so a PR-only check waits at most until main's CI finishes. Update the comment at ci.go:115-120 to match. Add TestTriageCI cases for Main = CI{State: "pending"} with no checks, expecting Wait, and Main = CI{State: "pass"} without the check, expecting the author.

## Files the PR changes

docs/dispatcher.md, internal/dispatch/dispatch.go, internal/dispatch/e2e_test.go, internal/dispatch/fake_test.go, internal/dispatch/lead.go, internal/dispatch/tick.go, internal/events/events.go, internal/github/github.go, internal/github/github_test.go, internal/pipeline/ci.go, internal/pipeline/ci_test.go, internal/pipeline/pipeline.go, internal/pipeline/pipeline_test.go, internal/pipeline/review_test.go

## PR description

Bead: factory-eiz — Stop sending a check that is red on main to PR authors

The dispatcher reads the checks at the default branch's head once per repo per tick. A PR whose failed checks are all red on main, or may still be, now waits instead of going to its author. Its checks may still be red when main's CI is pending, when main's checks have not reported yet, or when they could not be read. A red-on-main PR steps out of the merge line so a fix can merge. The lead hears once per red main sha, naming the checks, and once a day per error when main's checks cannot be read. This round fixes review item 3: while main's CI is pending, a failed PR check that main has not reported yet waits too.

## Acceptance criteria
- [x] Each tick the dispatcher reads the checks at the default branch's head, one GitHub call per repo — tickRepo calls observeMain, which makes one r.GH.Checks call, a single GraphQL query (internal/dispatch/tick.go, internal/github/github.go). TestE2ERedMainWaits asserts one read per tick, and TestChecksAtRef asserts a single `gh api graphql` call.
- [x] TriageCI waits (no move to changes, no rerun, no flaky bead) when every failed PR check also fails on main; a table test covers it — TriageCI calls waitForMain first (internal/pipeline/ci.go). TestTriageCI table cases expect Wait for: red on main, called flaky, after a flaky rerun, cancelled, unread, running on main, and main pending with no checks yet. They expect the author when main fails another check, only cancelled it, or settled green without it. TestE2ERedMainWaits shows no ci or rerun records while main is red.
- [x] One notice is sent per red main sha, naming the checks; the merge line is not held — pipeline.MainRedNotice decides the notice and TestMainRedNotice covers it. observeMain sends it once per sha through r.Log.Once(main.red, sha), and TestE2ERedMainWaits asserts one notice with 'Failing: test.'. TestMergeLineNotHeldByRedMain asserts that the green PR behind a red-on-main head merges.
- [x] gofmt -l . prints nothing; go vet ./... and go test ./... pass — `test -z "$(gofmt -l .)" && go vet ./... && go test ./...` passed at 2e4aa608, with every package ok, including internal/dispatch in 172s.

## Choices made
- While main's CI is pending, any failed PR check that main has not reported as red waits, including a check that is PR-only. Such a PR waits at most until main's CI settles, as the review proposed.

## Filed
factory-s2r

## Checks
`test -z "$(gofmt -l .)" && go vet ./... && go test ./...`: passed locally at 2e4aa6084113

## Notes
The worktree is clean. A PR that waited on red main still goes to its author once main turns green, if its head still carries the old failure. That follow-up was filed in the first run.
