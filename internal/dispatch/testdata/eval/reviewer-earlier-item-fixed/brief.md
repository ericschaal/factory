# Review brief: factory-t61.10 — Move factory log's follow loop out of main.go into a tested events helper

- Round 2 of 3.
- PR #60 "refactor(log): move the follow loop's offset reading into events.ReadFrom (factory-t61.10)": https://github.com/ericschaal/factory/pull/60
- Head under review: ecb57b8743a52f30dc34ad25e8f1829f79e1239197837747180166f6289051ee, on base main. It is checked out in the working directory /work/repo, on a branch of its own.
- CI: every required check passed at the head (go).
- The PR's diff against its base is `pr.diff`, next to this brief.
- Your CLI's built-in code review has reviewed the changes from the last reviewed head to the head. Its report is `review-report`, next to this brief.
- Last reviewed head: 11a3636807b3d19d2a6d412f830fe8eabac85581179ba402a731e03b29edeafd. The PR's own changes since then are `since.diff` (a merge of main is left out). Files: internal/events/tail_test.go.

## Bead

logCmd.Run in cmd/factory/main.go is 70 lines that mix reading, sorting, filtering and a polling loop that tracks file offsets and only consumes whole lines. That offset logic is untested and hard to follow inline.

### Design (scope)

internal/events/events.go (or a new internal/events/tail.go) plus its test; cmd/factory/main.go logCmd. Out of scope: the -f poll interval, log format, other commands, skills/ and shared/.

## Acceptance criteria

1. internal/events has a function or type that, given a file path and an offset, returns the complete new events and the new offset, leaving a trailing partial line for the next call
2. A unit test covers: no new data; one whole line; a whole line followed by a partial line (offset stops after the whole line); the partial line completed on the next call
3. logCmd.Run uses it and is visibly shorter; `factory log` and `factory log -f` output is unchanged
4. gofmt -l . prints nothing; go vet ./... and go test ./... pass

## Earlier items (still open after the last review)

1. [rules] internal/events/tail_test.go:42 — In TestReadFromFollowsAppends, each t.Run subtest depends on the shared file and the `off` value left by the cases before it. CLAUDE.md says case tables use t.Run so that `go test -run 'TestX/case'` runs just that one case. Here, `go test -run 'TestReadFromFollowsAppends/partial_line_completed'` appends only `"bead":"demo-2"}\n` and reads from offset 0. That line does not decode, so the case fails when run on its own. → Make each case self-contained: give it its own temp file, the file content before the read, the starting offset, and the expected beads and offset. For example, 'partial line completed' uses content one+twoHead+twoTail with off=len(one) and expects [demo-2] at len(one+twoHead+twoTail). The append-then-reread sequence that the criterion asks for can then be one plain sequential test without t.Run, which names each step in its failure messages.

## Files the PR changes

cmd/factory/main.go, internal/events/tail.go, internal/events/tail_test.go

## PR description

Bead: factory-t61.10 — Move factory log's follow loop out of main.go into a tested events helper

New events.ReadFrom(path, off) in internal/events/tail.go returns the events in the whole lines after an offset plus the new offset, and leaves a trailing partial line for the next call. factory log uses it for both the history and the -f poll, so it no longer tracks offsets inline. The tests are a self-contained case table plus one sequential append-and-reread test.

## Acceptance criteria
- [x] internal/events has a function or type that, given a file path and an offset, returns the complete new events and the new offset, leaving a trailing partial line for the next call — internal/events/tail.go: ReadFrom(path string, off int64) ([]Event, int64, error) decodes only up to the last '\n' and returns off plus the bytes consumed. A missing file returns no events and keeps off.
- [x] A unit test covers: no new data; one whole line; a whole line followed by a partial line (offset stops after the whole line); the partial line completed on the next call — internal/events/tail_test.go: the TestReadFrom table has the cases 'no new data', 'one whole line', 'whole line then partial' (offset stops after the whole line) and 'partial line completed', each with its own temp file. TestReadFromFollowsAppends walks the same sequence by appending to one file. TestReadFromMissingFile covers a missing file.
- [x] logCmd.Run uses it and is visibly shorter; `factory log` and `factory log -f` output is unchanged — cmd/factory/main.go logCmd.Run calls events.ReadFrom for the history (offset 0) and for each poll. The src struct and the inline Open/Seek/ReadAll/LastIndexByte block are gone (12 lines added, 30 removed). Filtering, sorting, -n, the 500ms ticker and events.Format output are unchanged.
- [x] gofmt -l . prints nothing; go vet ./... and go test ./... pass — The full test command (gofmt, go vet, staticcheck, go test ./...) passed at ecb57b8743a52f30dc34ad25e8f1829f79e1239197837747180166f6289051ee.

## Choices made
- Put ReadFrom in a new internal/events/tail.go, to keep the follower separate from the writer.
- The history load also uses ReadFrom(path, 0) instead of Read plus os.Stat size. If the file ends in a partial line at startup, -f now prints that event once it is complete. Before, the offset skipped past it and the rest of the line was dropped. Complete logs print exactly as before.
- The old TestReadFromWholeLineThenPartial is now the 'whole line then partial' case of the TestReadFrom table.

## Checks
`test -z "$(gofmt -l .)" && go vet ./... && go tool staticcheck ./... && go test ./...`: passed locally at ecb57b8743a5
