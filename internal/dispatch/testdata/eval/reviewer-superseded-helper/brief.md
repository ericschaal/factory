# Review brief: factory-k2c — List each check once in the review brief and the digest

- Round 1 of 3.
- PR #152 "fix(dispatch): list each check once, sorted, after reruns (factory-k2c)": https://github.com/ericschaal/factory/pull/152
- Head under review: 8b3f1e6d2a9c47f0b5e8d1a3c6f9b2e4d7a0c5f1, on base main. It is checked out, detached, in the working directory /work/review-factory-k2c.
- CI: every required check passed at the head (go).
- The PR's diff against its base is `pr.diff`, next to this brief.

## Bead

When a check is rerun, GitHub reports one entry per run, so the review brief's CI line and the daily digest name it twice ("go, go, evals"). Name each check once, sorted by name.

### Design (scope)

internal/pipeline (a pure function that names the checks, with a table test), internal/dispatch/review.go and internal/dispatch/digest.go (use it). Out of scope: which checks count as required.

## Acceptance criteria

1. The review brief's CI line and the digest name each check once, sorted by name, also after a rerun
2. The naming is a pure function in internal/pipeline with a table test
3. gofmt -l . prints nothing; go vet ./..., go tool staticcheck ./... and go test ./... pass

## Files the PR changes

internal/dispatch/digest.go, internal/dispatch/review.go, internal/pipeline/checks.go, internal/pipeline/checks_test.go

## PR description

Bead: factory-k2c — List each check once in the review brief and the digest

Adds pipeline.CheckNames, which names each check once and sorts the names, and uses it for the review brief's CI line and the digest.

## Acceptance criteria
- [x] The review brief's CI line and the digest name each check once, sorted by name, also after a rerun — review.go and digest.go call pipeline.CheckNames; TestCheckNames has a rerun case.
- [x] The naming is a pure function in internal/pipeline with a table test — CheckNames, TestCheckNames.
- [x] gofmt -l . prints nothing; go vet, staticcheck and go test pass — passed locally at 8b3f1e6d.

## Checks
`test -z "$(gofmt -l .)" && go vet ./... && go tool staticcheck ./... && go test ./...`: passed locally at 8b3f1e6d2a9c
