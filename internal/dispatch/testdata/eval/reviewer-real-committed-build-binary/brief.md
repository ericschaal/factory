# Review brief: factory-e24 — Make factory answer report a bd failure instead of saying no registered repo has the bead

- Round 1 of 3.
- PR #93 "fix(cli): make factory answer report a bd failure instead of saying no registered repo has the bead (factory-e24)": https://github.com/ericschaal/factory/pull/93
- Head under review: cf80749c8c8b98b642382ed02cde543b25ada123859f6c0c66ac1e072e7317fa, on base main. It is checked out in the working directory /work/repo, on a branch of its own.
- CI: every required check passed at the head (go).
- The PR's diff against its base is `pr.diff`, next to this brief.
- Your CLI's built-in code review has reviewed the changes from the PR's base to the head. Its report is `review-report`, next to this brief.

## Bead

Make factory answer report a bd failure instead of saying no registered repo has the bead.

## Acceptance criteria

1. beads.Client.Show returns an error that callers can tell apart as not-found (a sentinel such as beads.ErrNotFound checked with errors.Is) when bd reports the id does not exist, and for the existing empty-result case
2. findRepo's lookup reports not-found separately from other errors; when no repo has the bead and some lookup failed with a non-not-found error, findRepo returns that error (the first one, naming its repo) instead of "no registered repo has bead X"
3. When every lookup is a plain not-found, the message stays "no registered repo has bead X"; a match in one repo still wins even if another repo's lookup errored
4. Table tests in cmd/factory/main_test.go (t.Run per case) cover: found here, found elsewhere, all not-found, cwd repo's bd failing with no match elsewhere, and one repo erroring while another has the bead
5. A test in internal/beads pins how bd's not-found output maps to the sentinel (skips via exec.LookPath when bd is missing, or uses a recorded output in testdata/)
6. gofmt -l . prints nothing; go vet ./..., go tool staticcheck ./... and go test ./... pass

## Risks the lead allowed

none

## Product brief goal the bead serves

none

## AGENTS.md on main

# factory

A Go dispatcher and CLI (`cmd/factory`, `internal/…`) plus the Claude Code
skills it runs (`skills/`, `shared/`). How it fits together is in
[docs/dispatcher.md](docs/dispatcher.md).

- Check: `gofmt -l .` prints nothing, `go vet ./...`,
  `go tool staticcheck ./...` and `go test ./...` pass.
  The end-to-end tests in `internal/dispatch` need `bd` on PATH and take a few
  minutes.
- Judgment evals: `FACTORY_EVAL=1 go test -run TestEval ./internal/dispatch`
  replays recorded situations on the skills with `claude`, so it costs tokens;
  CI runs it only on PRs that touch what the agents read. A case is a run's
  brief and files plus a `case.json`, in `internal/dispatch/testdata/eval`.
- Decisions belong in `internal/pipeline` as pure functions with table tests;
  `internal/dispatch` only observes and acts.
- Commits: Conventional Commits (`feat:`, `fix:`, `docs:`, `refactor:`), one
  logical change each.
- Don't change `skills/` or `shared/` unless the bead is about them: they are
  the contract the running factory uses.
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

cmd/factory/main.go, cmd/factory/main_test.go, factory, internal/beads/beads.go, internal/beads/beads_test.go, internal/beads/testdata/show-not-found.json

## PR description

Bead: factory-e24 — Make factory answer report a bd failure instead of saying no registered repo has the bead

beads.Client.Show now returns a wrapped beads.ErrNotFound in two cases: when bd answers an unknown id (exit 1 with stdout JSON {"error": "no issues found matching the provided IDs"}, recorded from bd v1.3.4), and for an empty result. findRepo's lookup now returns (bool, error). When no repo matches, findRepo returns the first real lookup error, naming its repo, instead of "no registered repo has bead X". A later commit drops a build binary that was committed by accident and ignores /factory.

## Acceptance criteria
- [x] beads.Client.Show returns an error that callers can tell apart as not-found (a sentinel such as beads.ErrNotFound checked with errors.Is) when bd reports the id does not exist, and for the existing empty-result case — internal/beads/beads.go Show + showNotFound; TestShowNotFound cases 'bd reports an unknown id' and 'empty result' assert errors.Is(err, ErrNotFound); 'bd fails otherwise' and 'bd fails with other json' assert it is not
- [x] findRepo's lookup reports not-found separately from other errors; when no repo has the bead and some lookup failed with a non-not-found error, findRepo returns that error (the first one, naming its repo) instead of "no registered repo has bead X" — cmd/factory/main.go findRepo keeps the first non-nil lookup error as "looking for bead X in repo R: …" and returns it when nothing matched. repoFor maps beads.ErrNotFound to (false, nil). TestFindRepo cases 'cwd repo's bd fails, no other has it' and 'first failure wins'
- [x] When every lookup is a plain not-found, the message stays "no registered repo has bead X"; a match in one repo still wins even if another repo's lookup errored — TestFindRepo 'no repo has it' expects "no registered repo has bead B-123"; 'cwd repo's bd fails, another has it' and 'another repo's bd fails, cwd repo has it' return the matching repo with no error
- [x] Table tests in cmd/factory/main_test.go (t.Run per case) cover: found here, found elsewhere, all not-found, cwd repo's bd failing with no match elsewhere, and one repo erroring while another has the bead — cmd/factory/main_test.go TestFindRepo, t.Run per case, covers all the listed scenarios
- [x] A test in internal/beads pins how bd's not-found output maps to the sentinel (skips via exec.LookPath when bd is missing, or uses a recorded output in testdata/) — TestShowNotFound replays internal/beads/testdata/show-not-found.json (recorded bd output) through a stand-in bd script. TestShowNotFoundRealBD checks the installed bd and skips through exec.LookPath when git or bd is missing
- [x] gofmt -l . prints nothing; go vet ./..., go tool staticcheck ./... and go test ./... pass — Full test command passed at c6aeac14e1928e0392487ec3aab5d734c182b2f1bfb73e7797cb16f5f607d2a2

## Choices made
- Removed the binary in a new commit instead of rewriting cf80749: the dispatcher's push is never forced (internal/gitx/gitx.go Push), so an amended branch would be rejected. The factory prefers squash merges, so the binary never reaches main
- Not-found is detected from bd's --json stdout error field rather than its stderr text, because bd also exits 1 for other failures
- findRepo's has returns (bool, error) and repoFor maps ErrNotFound to (false, nil), so findRepo doesn't depend on the beads package; the cwd repo is checked first, so its error is the one reported

## Checks
`test -z "$(gofmt -l .)" && go vet ./... && go tool staticcheck ./... && go test ./...`: passed locally at c6aeac14e192

## Notes
The binary got in when I ran `go build ./cmd/factory` in the worktree root and then committed with `git add -A`; the .gitignore entry stops that happening again. This worktree's local `main` ref is stale (b7149c6), so compare the branch against origin/main (1bf5896).
