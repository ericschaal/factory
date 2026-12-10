# Implement brief: factory-pu4h — Read open beads in one full list and read repos concurrently, so the board opens fast

- Mode: new.
- Bead type: feature.
- Worktree: /work/repo, your own clone of the repository, on branch bead/factory-pu4h (base main), at 7f3c1a9e52d04b6a8e1f0c27d9b3a4e6f5c8d012. Work only there, and commit there: the dispatcher takes the branch from it.
- No PR yet: the dispatcher opens it from your result.
- Test command: `test -z "$(gofmt -l .)" && go vet ./... && go tool staticcheck ./... && go test ./...`. It must pass at the head you hand over.

## Bead

You get: the board opens in well under a second on a repo with hundreds of beads, instead of several seconds.
Watch out: nothing notable.

The board's read of a repo runs one `bd list` and then one `bd show` for every ready or parked bead, and reads the configured repos one after another. On the lead's factory repo, with about 400 open beads, opening the board takes about 4 seconds, almost all of it in `bd show`.

### Design (scope)

internal/dispatch/board.go: read the open beads with one full `bd list` (no `--brief`) and the closed ones with a brief list, and drop the per-bead `bd show`. internal/board/board.go: read the configured repos concurrently, keeping their order. Tests beside both. Out of scope: the board page, caching beyond the existing one-second cache.

## Acceptance criteria

1. Reading a repo for the board runs a fixed number of bd calls, whatever the number of beads, shown by a test with a fake bd that counts its calls.
2. The board reads its configured repos concurrently and returns them in configured order, shown by a test.
3. On the lead's factory repo, the board answers in under 500 ms; paste the timings before and after the change into the PR.
4. gofmt -l . prints nothing; go vet ./..., go tool staticcheck ./... and go test ./... pass.
