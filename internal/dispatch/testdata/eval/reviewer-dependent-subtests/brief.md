# Review brief: factory-t61.10 — Move factory log's follow loop out of main.go into a tested events helper

- Round 1 of 3.
- PR #60 "refactor(log): move the follow loop's offset reading into events.ReadFrom (factory-t61.10)": https://github.com/ericschaal/factory/pull/60
- Head under review: 11a3636807b3d19d2a6d412f830fe8eabac85581179ba402a731e03b29edeafd, on base main. It is checked out, detached, in the working directory /Users/eschaal/src/factory.worktrees/review-factory-t61.10.
- CI: every required check passed at the head (go).
- The PR's diff against its base is `pr.diff`, next to this brief.

## Bead

logCmd.Run in cmd/factory/main.go is 70 lines that mix reading, sorting, filtering and a polling loop that tracks file offsets and only consumes whole lines. That offset logic is untested and hard to follow inline.

### Design (scope)

internal/events/events.go (or a new internal/events/tail.go) plus its test; cmd/factory/main.go logCmd. Out of scope: the -f poll interval, log format, other commands, skills/ and shared/.

## Acceptance criteria

1. internal/events has a function or type that, given a file path and an offset, returns the complete new events and the new offset, leaving a trailing partial line for the next call
2. A unit test covers: no new data; one whole line; a whole line followed by a partial line (offset stops after the whole line); the partial line completed on the next call
3. logCmd.Run uses it and is visibly shorter; `factory log` and `factory log -f` output is unchanged
4. gofmt -l . prints nothing; go vet ./... and go test ./... pass

## Files the PR changes

cmd/factory/main.go, internal/events/tail.go, internal/events/tail_test.go

## PR description

Bead: factory-t61.10 — Move factory log's follow loop out of main.go into a tested events helper

New events.ReadFrom(path, off) in internal/events/tail.go returns the events in the whole lines after an offset plus the new offset, and leaves a trailing partial line for the next call. factory log now uses it for both the history and the -f poll, so it no longer tracks offsets, seeks and splits lines inline.

## Acceptance criteria
- [x] internal/events has a function or type that, given a file path and an offset, returns the complete new events and the new offset, leaving a trailing partial line for the next call — internal/events/tail.go: ReadFrom(path string, off int64) ([]Event, int64, error) decodes only up to the last '\n' and returns off+bytes consumed. A missing file returns no events and keeps off.
- [x] A unit test covers: no new data; one whole line; a whole line followed by a partial line (offset stops after the whole line); the partial line completed on the next call — internal/events/tail_test.go: TestReadFromFollowsAppends has subtests 'no new data', 'one whole line', 'partial line waits' (offset stays after the whole line), 'partial line completed' and 'nothing after the completed line'. TestReadFromWholeLineThenPartial reads a whole line and a partial line in one call and checks the offset stops after the whole line. TestReadFromMissingFile covers a missing file.
- [x] logCmd.Run uses it and is visibly shorter; `factory log` and `factory log -f` output is unchanged — cmd/factory/main.go logCmd.Run calls events.ReadFrom for the history (offset 0) and for each poll. The src struct and the inline Open/Seek/ReadAll/LastIndexByte block are gone (diff: 12 lines added, 30 removed in main.go). Filtering, sorting, -n, the 500ms ticker and events.Format output are unchanged.
- [x] gofmt -l . prints nothing; go vet ./... and go test ./... pass — `test -z "$(gofmt -l .)" && go vet ./... && go tool staticcheck ./... && go test ./...` passed at 11a3636807b3d19d2a6d412f830fe8eabac85581179ba402a731e03b29edeafd, including the internal/dispatch end-to-end tests (171s).

## Choices made
- Put ReadFrom in a new internal/events/tail.go instead of events.go, to keep the follower separate from the writer.
- The history load also uses ReadFrom(path, 0) instead of Read plus os.Stat size. If the file ends in a partial line at startup, -f now prints that event once it is complete. Before, the offset skipped past it and the rest of the line was dropped. Complete logs print exactly as before.
- Read errors are still ignored in logCmd, as before: one unreadable repo log must not stop `factory log`.

## Checks
`test -z "$(gofmt -l .)" && go vet ./... && go tool staticcheck ./... && go test ./...`: passed locally at 11a3636807b3

## Notes
The commit was already on the branch at the start of this run, from an earlier attempt. I checked it against the criteria, found nothing to change, and ran the full test command on that head with a clean worktree.
