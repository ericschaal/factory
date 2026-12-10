# Retro: 2026-12-10

The day's data for the factory's daily retro, as the dispatcher renders it.

## Friction

- factory-a7 [factory] "Board: show the blocker on a Shaping card" changes-rounds×3 $6.20 last 2026-12-10 on 4c1d9e2 NEW
- factory-a9 [factory] "Digest: count hand-ups per model" changes-rounds×2 $3.10 last 2026-12-09 on 4c1d9e2 NEW
- factory-b2 [factory] "Refine: rate a bead by its goal" escalated×1 reshaped×1 $2.40 last 2026-12-10 on 4c1d9e2 NEW
    escalated: The spec names internal/dispatch/tick.go:observe, which no longer exists; the observation functions moved.
    bead-reshaped: The spec's files were moved to internal/dispatch/observe.go since it was shaped.
- factory-b5 [factory] "Merge: hold a PR whose checks are pending" reshaped×1 $1.80 last 2026-12-09 on 4c1d9e2 NEW
    bead-reshaped: The spec names pipeline.MergeHold, which was renamed to pipeline.Held.
- private-3fa2c1/9b0e7d [private-3fa2c1] escalated×1 reshaped×1 $2.90 last 2026-12-10 on 4c1d9e2 NEW
- private-3fa2c1/77d1aa [private-3fa2c1] changes-rounds×2 $2.20 last 2026-12-09 on 4c1d9e2 NEW
- factory-c1 [factory] "Board: link the PR from the card" run-crashed×1 $0.40 last 2026-12-10 on 4c1d9e2 NEW
    run-crashed: signal: killed
- factory-a2 [factory] "Notify: quiet hours" changes-rounds×3 $5.00 last 2026-12-05 on 0be71f3
- factory-a3 [factory] "Board: drag to reorder" changes-rounds×2 $3.30 last 2026-12-06 on 0be71f3
- private-3fa2c1:main-red [private-3fa2c1] main-red×2 last 2026-12-04 on 0be71f3

## Retro beads

- factory-r1 open key=review-rounds-on-most-beads "Reviewers ask for changes two rounds or more on most beads"
    ## Problem
Reviewers asked for changes two or three rounds on four of the six beads that reached review last week, $14 in runs between them.

## Evidence
- factory-a2 [factory] "Notify: quiet hours" changes-rounds×3 $5.00 last 2026-12-05 on 0be71f3
- factory-a3 [factory] "Board: drag to reorder" changes-rounds×2 $3.30 last 2026-12-06 on 0be71f3

## Check
Next week, at most one bead in four that reaches review takes two rounds of changes.

Factory commits: [0be71f3](https://github.com/o/factory/tree/0be71f3)
Items: factory-a2, factory-a3
- factory-r2 closed 2026-12-07 key=main-red-in-private-repos "A private repo's main goes red twice a week"
