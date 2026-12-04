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
[internal/pipeline](../internal/pipeline) what to do, and acts. Agents decide how to
build things themselves; only goal, scope or risk decisions escalate to the
lead ([shared/team-lead.md](../shared/team-lead.md)). An escalation leads
with the recommended path, and the bead (`needs-human`) waits until the lead
answers, on Telegram or with `factory answer`: nothing proceeds on silence.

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
- **A drop is a request on the bead.** `/drop`, Stop and `factory drop` only
  label it; the tick carries the drop out before it decides anything
  ([`dropRequested`](../internal/dispatch/tick.go),
  [`pipeline.DropRequest`](../internal/pipeline/drop.go)), in the goroutine
  that claims and merges, so a drop never races either. `factory drop`
  writes from another process, mid-tick too, so a merge or a merge-queue
  entry reads the bead again before it asks GitHub
  ([`dropRequestedNow`](../internal/dispatch/merge.go)).
  Closing a bead satisfies its blocking deps in bd, so before it closes the
  drop takes the queued beads it blocks out of the pipeline and names them to
  the lead to re-plan
  ([`pipeline.DropDependent`](../internal/pipeline/drop.go)).
- **Agents judge and write code; the dispatcher does the rest.** A run gets a
  brief and returns a result typed by [internal/contract](../internal/contract),
  checked before it is applied. Agents may not push, write to PRs or run bd,
  so nothing bypasses that check.
- **A run does not change CI unless its bead is about CI.** GitHub runs
  what a pushed branch has under `.github/` with the repository's secrets,
  outside any sandbox, so such a branch is pushed only for a bead labelled
  `area:ci`; for any other the lead is asked first
  ([`pipeline.PushHold`](../internal/pipeline/implement.go)). A workflow that
  runs the PR's own code with secrets is still open to that code.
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
- **A check red on main is main's, not the author's.** A PR whose failed
  checks fail on the default branch's head too waits, outside the merge line
  so a fix for main can still merge, and the lead hears once per red main
  head ([`waitForMain`](../internal/pipeline/ci.go),
  [`observeMain`](../internal/dispatch/tick.go)). Reverting main is left to
  people.
- **The merge line does not wait on CI forever.** When no check runs at its
  head past a deadline, CI is restarted once, then the lead is asked; a check
  stuck on main stops holding PRs, and the lead hears of it
  ([`waitChecks`](../internal/pipeline/nochecks.go),
  [`waitForMain`](../internal/pipeline/ci.go)).
- **Runs spread over a stage's models, across providers.** So one
  provider's usage limit slows the factory instead of stopping it, and a
  review by another model than the author's is a second opinion. That is a
  preference, not a rule: with no other model up, the author's reviews in a
  fresh session ([`pipeline.PickModel`](../internal/pipeline/models.go)).
- **A usage limit holds only on its quota.** A limit on one of a
  provider's quotas, as agy has one per model group, pauses only the models
  that quota covers ([`pipeline.ScopeLimits`](../internal/pipeline/runs.go)).
- **A usage limit can end early.** While a quota is at its limit, the
  dispatcher probes it every few minutes with the model that hit it and
  lifts the limit as soon as the probe gets through, so a limit reset by
  hand needs no wait ([`probeLimits`](../internal/dispatch/dispatch.go));
  `factory resume` lifts every limit at once.
- **A stopped implement run is resumed, not redone.** When a restart or a
  usage limit stops one, the next run picks up its session on its model, in
  the worktree it left, instead of the model pick; a crash, a timeout or a
  missing worktree starts fresh, and reviews always do
  ([`pipeline.Step`](../internal/pipeline/state.go)).
- **A run is judged by the bead's state, never by its exit code**
  ([`pipeline.Classify`](../internal/pipeline/runs.go)).
- **The product owner plans and refines.** It turns requests into specs
  (plan-beads); in `factory plan` and in a plan asked for on Telegram, what
  it files ready is a draft, out of the pipeline until the lead says go (when
  the conversation ends, or on the reply's Go button), outside the planner's
  reach ([`pipeline.SettleDraft`](../internal/pipeline/draft.go)).
  It keeps the backlog in shape
  ([refine-backlog](../skills/refine-backlog/SKILL.md)): a round triages,
  closes stale review follow-ups, makes the next item ready and adds ideas
  within the repo's `.factory/charter.md`. It only sees beads nobody has
  queued and closes only follow-ups and its own ideas. When nothing else is
  going, its beads may fill every run slot; while your work is queued or in
  flight, it keeps one going and starts no more
  ([`pipeline.ReadySlots`](../internal/pipeline/refine.go),
  [`pipeline.Schedule`](../internal/pipeline/runs.go)). A round runs in a free
  run slot when the backlog changed: right away when it may make work ready,
  else at most hourly. `factory refine` starts one now. Without a charter, no
  round runs ([`pipeline.RefineDue`](../internal/pipeline/refine.go)). Each move is one guarded write,
  skipped if the bead changed since the brief
  ([`applyRefine`](../internal/dispatch/refine.go)); its record keeps the
  bead as it was.
