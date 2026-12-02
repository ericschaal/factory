# The dispatcher

`factory run` moves beads through implement, CI, review and merge. This page
gives the shape and the decisions behind it; the code is the source of truth
for behaviour, so follow the links.

## Shape

```
plan-beads ─▶ stage:implement ─implement-bead─▶ stage:ci ─green─▶ stage:review ─review-pr─▶ stage:merge ─▶ merged
                                                  ▲   │ red, conflict          │ changes
                                                  │   ▼                        │
                                                  └── stage:changes ◀──────────┘
                                                      implement-bead
```

Each tick ([internal/dispatch/tick.go](../internal/dispatch/tick.go))
observes every pipeline bead, asks pure functions in
[internal/pipeline](../internal/pipeline) what to do, and acts. Anything that
a person must decide escalates to the lead (`needs-human`, answered on
Telegram or with `factory answer`).

## Decisions

- **No state of its own.** Everything comes from beads, git and GitHub, so
  the dispatcher can be killed at any time. Each bead carries its typed
  [`pipeline.State`](../internal/pipeline/state.go) in its metadata, written
  in the same guarded update as its stage
  ([`commit`](../internal/dispatch/state.go)), so the two never disagree. The
  run-record comments ([internal/runrec](../internal/runrec)) are for people.
- **Decide pure, act idempotent.** Decisions are pure functions with table
  tests; every action can repeat safely, so a tick that dies halfway is
  finished by the next.
- **Agents judge and write code; the dispatcher does the rest.** A run gets a
  brief and returns a result typed by [internal/contract](../internal/contract),
  checked before it is applied. Agents may not push, write to PRs or run bd,
  so nothing bypasses that check.
- **Approval is derived, not stored**
  ([`gitx.CleanUpdate`](../internal/gitx/gitx.go)): the last review said
  `merge` and the head is the reviewed head or exactly it merged with the
  default branch. So GitHub's "Update branch" keeps the review, and any other
  push is reviewed again.
- **Avoid conflicts instead of rebasing in cascades.** Small beads, one bead
  per `area:` in flight ([`pipeline.Schedule`](../internal/pipeline/runs.go)),
  no stacked PRs, and only the head of the merge line is brought up to date,
  right before it merges
  ([`pipeline.MergeLine`](../internal/pipeline/pipeline.go)). The GitHub
  merge queue path is not yet tested against a real queue.
- **A failed check goes to the author first; a runner that did not come is
  rerun before anyone is asked**
  ([`pipeline.TriageCI`](../internal/pipeline/ci.go)).
- **A run is judged by the bead's state, never by its exit code**
  ([`pipeline.Classify`](../internal/pipeline/runs.go)).
