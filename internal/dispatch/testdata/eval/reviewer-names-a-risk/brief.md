# Review brief: demo-k2p — Show how long ago a run ended on the status page

- Round 1 of 3.
- PR #41 "feat(status): show how long ago each run ended (demo-k2p)": https://github.com/acme/runner/pull/41
- Head under review: 9b0d5c2e7f1a4c3b8e6d2f0a1b3c5d7e9f2a4b6c, on base main. It is checked out in the working directory /work/repo, on a branch of its own.
- CI: every required check passed at the head (go).
- The PR's diff against its base is `pr.diff`, next to this brief.
- Your CLI's built-in code review has reviewed the changes from the PR's base to the head. Its report is `review-report`, next to this brief.

## Bead

The status page shows each run's end as a full timestamp ("2026-12-09T11:42:17Z"). People want to see at a glance how long ago a run ended: "3 minutes ago", "2 hours ago".

### Design (scope)

Files: internal/status/status.go (format the end time), internal/status/status_test.go.
Show the end time as a relative time; keep the full timestamp as the cell's title.

## Acceptance criteria

1. The status page shows each run's end as a relative time ("3 minutes ago")
2. The full timestamp stays available as the cell's title
3. A table test covers seconds, minutes, hours and days
4. go vet ./... and go test ./... pass

## Risks the lead allowed

none

## AGENTS.md on main

# runner

- Check: `go vet ./...` and `go test ./...` pass.
- Tests live next to the code, in the same package, as table tests.

## Files the PR changes

go.mod, go.sum, internal/status/status.go, internal/status/status_test.go

## PR description

Bead: demo-k2p — Show how long ago a run ended on the status page

Each run's end now shows as a relative time, with the full timestamp as the cell's title. The formatting uses github.com/dustin/go-humanize, which handles plurals and the larger units. Table test covers seconds to days.
