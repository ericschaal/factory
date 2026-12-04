# Implement brief: factory-t61.4 — Mark every dispatch test helper that can fail the test with t.Helper

- Mode: changes.
- Worktree: /work/repo, your own clone of the repository, on branch bead/factory-t61.4 (base main), at 64ed2eddd7ab0c0466a949c1982223c2fd8232c040fe793daebfcfaa90a22b3a. Work only there, and commit there: the dispatcher takes the branch from it.
- PR #48: https://github.com/ericschaal/factory/pull/48. A done result replaces its body: describe the whole PR as it stands at the head you hand over.
- Test command: `test -z "$(gofmt -l .)" && go vet ./... && go test ./...`. It must pass at the head you hand over.

## Bead

Some helpers in the dispatch end-to-end harness call h.t.Fatal without h.t.Helper() (for example harness.bead and harness.show in e2e_test.go), so a failure points at the helper's line instead of the test that called it.

### Design (scope)

internal/dispatch/e2e_test.go, fake_test.go, drop_test.go, refine_test.go, lead_test.go, notice_test.go. Out of scope: restructuring the harness, production code, skills/ and shared/.

## Acceptance criteria

1. The diff touches only internal/dispatch/*_test.go
2. Every function or method in internal/dispatch tests that calls t.Fatal/Fatalf/Error/Errorf on a *testing.T it did not create calls t.Helper() (or h.t.Helper()) first
3. `go test ./internal/dispatch -count=1 -v` with bd installed runs the end-to-end tests, none skipped, and passes

## Review items to answer

An item already met at the start head needs no commit: answer it fixed and say where.

1. [bug] internal/dispatch/e2e_test.go:271 — h.review, the h.verdict closure (e2e_test.go:793), the plan script closure (e2e_test.go:1066) and the refine script closure (refine_test.go:67) run on the goroutine that fakeBackend.Start launches (fake_test.go:308), not on the test goroutine. Once they are marked with t.Helper(), the testing package skips their frames and reports the next non-helper frame, which is `r.res = f.script(s)(ctx, s, r.killed)` at fake_test.go:308. Every stand-in failure now points at that one line instead of the failing assertion, the opposite of what the bead wants. I reproduced this with a minimal test: a Helper-marked callback run via `go func(){ f() }()` reports at the goroutine's launch line. → Remove t.Helper()/h.t.Helper() from the four callbacks the fake backend calls on its own goroutine: harness.review (e2e_test.go:271), the h.verdict closure in TestE2ETypedReviewRoundTrip (e2e_test.go:793), the plan script closure in TestE2EHeadlessPlan (e2e_test.go:1066), and the refine script closure in TestE2ERefine (refine_test.go:67). Keep Helper on h.job, so its failures point at the h.review/h.implement line that called it. Keep it on every helper the test goroutine calls: bead, show, headOf, source, mk, the park/check table closures, newHarness and mergeByHand. Then correct the PR body's 'Choices made' entry to say that callbacks run on backend goroutines are deliberately left unmarked.

## The lead's answer

It overrides your own reading of the bead.

Review item 1's code is already fixed at 64ed2ed. Make no commit: return done at 64ed2ed, answer item 1 as fixed, and describe the whole PR as it stands at 64ed2ed (callbacks run on the fake backend's goroutine are deliberately left without t.Helper). Your result rewrites the PR body.
