# Review brief: factory-t61.4 — Mark every dispatch test helper that can fail the test with t.Helper

- Round 1 of 3.
- PR #48 "test(dispatch): mark every dispatch test helper that can fail the test with t.Helper (factory-t61.4)": https://github.com/ericschaal/factory/pull/48
- Head under review: 6f95a7148b92ce7bbf8eb0d18e2b6decdcb1be7fcaf6a22324d805107530f6f5, on base main. It is checked out in the working directory /work/repo, on a branch of its own.
- CI: every required check passed at the head (go).
- The PR's diff against its base is `pr.diff`, next to this brief.
- Your CLI's built-in code review has reviewed the changes from the PR's base to the head. Its report is `review-report`, next to this brief.

## Bead

Some helpers in the dispatch end-to-end harness call h.t.Fatal without h.t.Helper() (for example harness.bead and harness.show in e2e_test.go), so a failure points at the helper's line instead of the test that called it.

### Design (scope)

internal/dispatch/e2e_test.go, fake_test.go, drop_test.go, refine_test.go, lead_test.go, notice_test.go. Out of scope: restructuring the harness, production code, skills/ and shared/.

## Acceptance criteria

1. The diff touches only internal/dispatch/*_test.go
2. Every function or method in internal/dispatch tests that calls t.Fatal/Fatalf/Error/Errorf on a *testing.T it did not create calls t.Helper() (or h.t.Helper()) first
3. `go test ./internal/dispatch -count=1 -v` with bd installed runs the end-to-end tests, none skipped, and passes

## Files the PR changes

internal/dispatch/e2e_test.go, internal/dispatch/fake_test.go, internal/dispatch/refine_test.go

## PR description

Bead: factory-t61.4 — Mark every dispatch test helper that can fail the test with t.Helper

Harness helpers, table closures and backend stand-in callbacks in internal/dispatch tests that call Fatal/Error on a *testing.T they did not create now call t.Helper()/h.t.Helper() first, so failures point at the caller. The CI-triage check closures now report on h.t (the subtest's T) instead of the captured parent t.

## Acceptance criteria
- [x] The diff touches only internal/dispatch/*_test.go — git diff main --stat: only internal/dispatch/e2e_test.go, fake_test.go, refine_test.go
- [x] Every function or method in internal/dispatch tests that calls t.Fatal/Fatalf/Error/Errorf on a *testing.T it did not create calls t.Helper() (or h.t.Helper()) first — awk scan of every top-level func in internal/dispatch/*_test.go (excluding Test* and fmt.Errorf) finds none that fails without Helper; grep of func literals: park/check table closures, refine mk, the review/plan/refine backend callbacks and the TypedReviewRoundTrip verdict all call Helper first. drop/lead/notice tests had only Test* functions or already-marked helpers
- [x] `go test ./internal/dispatch -count=1 -v` with bd installed runs the end-to-end tests, none skipped, and passes — go test ./internal/dispatch -count=1 -v with bd at ~/.local/bin/bd: exit 0, 39 --- PASS, no --- SKIP or --- FAIL lines

## Choices made
- Read criterion 2 literally, so it covers callback closures the fake backend invokes (verdict, plan and refine scripts), the same way the earlier commit treated h.review. The cost: a failure in one of those callbacks is now reported at the backend's call site, not the closure's own line.
- In the TestE2ECITriage check closures, changed captured t.Errorf to h.t.Errorf so they fail the subtest's T, matching the Helper call on h.t

## Checks
`test -z "$(gofmt -l .)" && go vet ./... && go test ./...`: passed locally at 6f95a7148b92

## Notes
Two earlier commits on the branch already covered most helpers. This run added t.Helper to the three remaining backend callbacks.
