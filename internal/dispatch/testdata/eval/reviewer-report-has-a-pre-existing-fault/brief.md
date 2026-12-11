# Review brief: factory-1guh — Record which factory PR a bug came from, and show the escapes in the digest

- Round 1 of 3.
- PR #341 "feat(digest): record which factory PR a bug came from, and list the escapes in the digest (factory-1guh)": https://github.com/ericschaal/factory/pull/341
- Head under review: 3d4307e7d12c8d988e46bc2283abbf4f00f6a924d97e8c573900ddbd25ac3bb9, on base main. It is checked out in the working directory /work/repo, on a branch of its own.
- CI: every required check passed at the head (go).
- The PR's diff against its base is `pr.diff`, next to this brief.
- Your CLI's built-in code review has reviewed the changes from the PR's base to the head. Its report is `review-report`, next to this brief.

## Bead

Record which factory PR a bug came from, and show the escapes in the digest.

## Acceptance criteria

1. A bug follow-up from review and a discovered bug bead from an implement run may name the commit sha that introduced the bug; the contract describes it as optional and filled only when the agent traced it.
2. Code keeps the sha only if it maps, through the factory's own merge records, to a PR the factory merged in this repo, and stores that PR on the new bead; anything else is dropped. A table test covers a factory-merged commit, a hand-made commit, an unknown sha and none.
3. The digest shows the escapes found since the last digest, each as the bug bead and the PR it came from, and their count; a test covers it.
4. docs/dispatcher.md says what an escape is in a sentence that links the code.
5. gofmt -l . prints nothing, and go vet ./..., go tool staticcheck ./..., golangci-lint run ./... and go test ./... pass.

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

docs/dispatcher.md, internal/contract/contract.go, internal/contract/implement.go, internal/contract/implement_test.go, internal/dispatch/e2e_test.go, internal/dispatch/implement.go, internal/dispatch/merge.go, internal/events/events.go, internal/pipeline/board.go, internal/pipeline/digest.go, internal/pipeline/digest_test.go, internal/pipeline/escape.go, internal/pipeline/escape_test.go, internal/pipeline/review.go, internal/pipeline/review_test.go, internal/pipeline/state_test.go, skills/implement-bead/SKILL.md, skills/review-pr/SKILL.md

## PR description

Bead: factory-1guh — Record which factory PR a bug came from, and show the escapes in the digest

Review follow-ups and discovered beads can now name the commit that introduced a bug. pipeline.Trace keeps that commit only if the factory's own pr.merged events map it to exactly one PR the factory merged. In that case it adds the PR to the new bug's description, and the dispatcher logs a bug.escaped event. The digest's Numbers section now lists each of the day's escapes with its PR, plus a count. The review-pr and implement-bead skills each gained one line, and docs/dispatcher.md says what an escape is.

## Acceptance criteria
- [x] A bug follow-up from review and a discovered bug bead from an implement run may name the commit sha that introduced the bug; the contract describes it as optional and filled only when the agent traced it. — internal/contract/contract.go Followup.Commit and internal/contract/implement.go BeadSpec.Commit are both `omitempty`, with a sha pattern and a desc that says the field is optional, for bugs only, and only when traced. TestCommitOptional in internal/contract/implement_test.go covers left out, empty, short sha, full sha and not-a-sha. Skill lines: skills/review-pr/SKILL.md (Follow-ups, bug) and skills/implement-bead/SKILL.md (discovered).
- [x] Code keeps the sha only if it maps, through the factory's own merge records, to a PR the factory merged in this repo, and stores that PR on the new bead; anything else is dropped. A table test covers a factory-merged commit, a hand-made commit, an unknown sha and none. — pipeline.Trace and MergedPRs in internal/pipeline/escape.go. TestTrace in escape_test.go covers a factory-merged commit (full, and short in upper case), a hand-made commit, an unknown sha, none, a too-short prefix, an ambiguous prefix and a non-bug. Wiring is in MergeFollowups (internal/pipeline/review.go, tested in TestMergeFollowups), postMerge (internal/dispatch/merge.go) and fileDiscovered (internal/dispatch/implement.go). The end-to-end test TestE2ETypedReviewRoundTrip checks the bug.escaped event and the PR in the filed bead's description.
- [x] The digest shows the escapes found since the last digest, each as the bug bead and the PR it came from, and their count; a test covers it. — BuildDigest collects bug.escaped events into Digest.Escapes, and NumbersMarkdown prints '- Bugs traced to merged PRs: N' followed by one ' - id "title", from PR' line per escape (internal/pipeline/digest.go). Covered by TestDigestEscapes, and TestDigestBeadsError was updated for the new line.
- [x] docs/dispatcher.md says what an escape is in a sentence that links the code. — docs/dispatcher.md Decisions: the 'Judge the factory by its escapes' bullet defines an escape and links pipeline.Trace in internal/pipeline/escape.go.
- [x] gofmt -l . prints nothing, and go vet ./..., go tool staticcheck ./..., golangci-lint run ./... and go test ./... pass. — At 3c685cf: gofmt -l . printed nothing, and go vet, go tool staticcheck, golangci-lint v2.15.0 (0 issues) and go test ./... all passed. The go test run included the internal/dispatch end-to-end tests with bd 1.3.4 and dolt 2.7.8 on PATH.

## Choices made
- The factory's merge records are its pr.merged events: Detail holds the merge commit and Link the PR. A commit matches only on the full sha or a unique prefix of at least 7 characters, and only for type bug.
- The skills ask for the base-branch commit as `git blame --first-parent` shows it, so that it is the merge or squash commit the factory recorded, not a commit on the PR branch.
- A new bug.escaped event (Link is the PR, Detail is the commit) carries the escape to the digest. The bead gets an 'Escaped from <PR>, merged as <sha>.' line in its description rather than new metadata.
- 'Since the last digest' means the digest's day, as the other digest counts do, because digests are daily. The escapes line is shown even when the count is 0, so the trend is visible.
- MergeFollowups now returns []ToFile (the spec plus its escape) so that postMerge can log the escape event. The type names Merged and MergedPRs avoid clashing with the existing pipeline.Merge and Merges.

## Checks
`test -z "$(gofmt -l .)" && go vet ./... && go tool staticcheck ./... && go test ./...`: passed locally at 3c685cf100a9

## Notes
PRs merged before this change have pr.merged events, so they can be traced. A PR the factory merged where GitHub returned no merge commit has no sha in its event, so it cannot be traced. When the event log cannot be read, the dispatcher logs that and files the bug without an escape.
