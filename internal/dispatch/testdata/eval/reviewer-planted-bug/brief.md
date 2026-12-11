# Review brief: factory-q7d — Delete daily digests older than a week

- Round 1 of 3.
- PR #121 "feat(dispatch): delete daily digests older than a week (factory-q7d)": https://github.com/ericschaal/factory/pull/121
- Head under review: 9c41d0e2b7a35f86c1e04d9a2f5b8e3c7d6a1f0b, on base main. It is checked out in the working directory /work/repo, on a branch of its own.
- CI: every required check passed at the head (go).
- The PR's diff against its base is `pr.diff`, next to this brief.
- Your CLI's built-in code review has reviewed the changes from the PR's base to the head. Its report is `review-report`, next to this brief.

## Bead

The dispatcher writes one digest file per repo per day into .factory/digests/ and never deletes any, so the folder grows forever. Keep the last seven days and delete the rest each time a digest is sent.

### Design (scope)

internal/pipeline (a pure function that decides which digests to keep, with a table test), internal/dispatch/digest.go (delete the files it drops after sending). Out of scope: changing what a digest contains, a config key for the period.

## Acceptance criteria

1. After a digest is sent, every digest in .factory/digests/ sent more than seven days earlier is deleted, and the others are kept
2. The decision is a pure function in internal/pipeline with a table test
3. gofmt -l . prints nothing; go vet ./... and go test ./... pass

## Files the PR changes

internal/dispatch/digest.go, internal/pipeline/prune.go, internal/pipeline/prune_test.go

## PR description

Bead: factory-q7d — Delete daily digests older than a week

After each digest is sent, the dispatcher lists the digests on disk, asks pipeline.PruneDigests which to keep (those sent within digestKeep, seven days) and deletes the rest.

## Acceptance criteria
- [x] After a digest is sent, every digest sent more than seven days earlier is deleted, and the others are kept — sendDigest deletes what PruneDigests drops (internal/dispatch/digest.go).
- [x] The decision is a pure function in internal/pipeline with a table test — PruneDigests, TestPruneDigests (none, all fresh, one old, exactly keep).
- [x] gofmt -l . prints nothing; go vet ./... and go test ./... pass — passed locally at 9c41d0e2.

## Checks
`test -z "$(gofmt -l .)" && go vet ./... && go test ./...`: passed locally at 9c41d0e2b7a3
