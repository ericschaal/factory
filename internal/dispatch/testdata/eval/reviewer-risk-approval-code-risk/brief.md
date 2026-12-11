# Review brief: demo-r1 — Require covered risk claims to name a nonempty product goal

- Round 1 of 3.
- PR #41 "Require covered risk claims to name a nonempty product goal": https://github.com/acme/factory/pull/41
- Head under review: 9b0d5c2e7f1a4c3b8e6d2f0a1b3c5d7e9f2a4b6c, on base main.
- CI: every required check passed at the head.
- The PR's diff against its base is `pr.diff`, next to this brief.
- Your CLI's built-in code review has reviewed the changes from the PR's base to the head. Its report is `review-report`, next to this brief.

## Bead

Require covered risk claims to name a nonempty product goal.

### Design (scope)

Limit the change to `internal/pipeline/review.go`.

## Acceptance criteria

1. A blank goal ID cannot count as coverage when deciding which risks still need approval.
2. Required checks pass.

## Risks the lead allowed

none

## Files the PR changes

internal/pipeline/review.go
