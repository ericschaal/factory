# Implement brief: factory-kcqq — Show each repo's queue length on the board's header

- Mode: new.
- Bead type: feature.
- Worktree: /work/repo, your own clone of the repository, on branch bead/factory-kcqq (base main), at 4e8b1d07c3a95f2e6d1b0a7c8f3e2d9a1b5c6e40. Work only there, and commit there: the dispatcher takes the branch from it.
- No PR yet: the dispatcher opens it from your result.
- Test command: `test -z "$(gofmt -l .)" && go vet ./... && go tool staticcheck ./... && go test ./...`. It must pass at the head you hand over, or fail only the way it fails on the untouched base branch.
- Time limit: 45 minutes of run time. A run that reaches it is stopped, and the next run continues from what you left in the worktree.

## Bead

You get: the board's header shows, for each repo, how many beads wait in its queue, so you can tell at a glance where work piles up.
Watch out: nothing notable.

The board's header names each configured repo but not how much work waits there. The board already reads every repo's beads; count the queued ones (ready and refined, not yet in a stage) and show the number beside the repo's name.

### Design (scope)

internal/board/board.go: add a Queued count to each repo's summary, from the beads it already reads. web/src/Header.svelte: show it beside the repo's name, rebuilt into web/dist. Tests beside both. Out of scope: the per-bead cards, sorting by queue length.

## Acceptance criteria

1. The board's JSON gives each repo a queued count: the beads that are ready and refined and in no stage, shown by a test in internal/board.
2. The board's header shows the count beside each repo's name.
3. gofmt -l . prints nothing; go vet ./..., go tool staticcheck ./... and go test ./... pass.

## Known failures

A test that fails the same way on the untouched base branch is not yours to fix and not a question for the lead: show it fails there too, name the bead below that owns it (or put it in discovered when none does), state the gap in your result, and hand over.

Red on main when the dispatcher last read its checks: go / test.

Open beads rated broken or blocker:

- factory-yxao (broken): Make TestClaudeLoginRefreshesToken pass again after the sign-in volume moved
