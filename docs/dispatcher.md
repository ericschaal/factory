# The dispatcher

`factory run` moves beads through implement, CI, review and merge. This page
gives the shape and the decisions behind it; the code is the source of truth
for behaviour, so follow the links.

## Shape

```
plan-beads ─▶ Backlog ─queue──▶ stage:implement ─implement-bead─▶ stage:ci ─green─▶ stage:review ─review-pr─▶ stage:merge ─▶ merged
                                                                    ▲   │ red, conflict          │ changes
                                                                    │   ▼                        │
                                                                    └── stage:changes ◀──────────┘
                                                                        implement-bead
```

Each tick ([internal/dispatch/tick.go](../internal/dispatch/tick.go))
observes every pipeline bead, asks pure functions in
[internal/pipeline](../internal/pipeline) what to do, and acts. Agents decide how to
build things themselves; only goal, scope or risk decisions escalate to the
lead ([shared/team-lead.md](../plugin/shared/team-lead.md)). An escalation leads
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
- **A drop is a request on the bead.** The tick carries out drop requests
  before making its pipeline decisions. In the same checkout, `tryMergeDrop`
  serializes drop requests with automatic merges and merge-queue entries.
  If a merge is in flight, Drop asks the lead to retry. When it processes the
  request, the tick checks GitHub for a merge that already landed
  ([`requestDrop` and `dropBead`](../internal/dispatch/drop.go),
  [`tryMergeDrop`](../internal/dispatch/merge.go)).
  Closing a bead satisfies its blocking deps in bd, so before it closes the
  drop takes the queued beads it blocks out of the pipeline and names them to
  the lead to re-plan
  ([`pipeline.DropDependent`](../internal/pipeline/drop.go)).
- **Agents judge and write code; the dispatcher does the rest.** A run gets a
  brief and returns a result typed by [internal/contract](../internal/contract),
  checked before it is applied. Implement, review and refinement runs work in
  containers with no credentials ([containers.md](containers.md)), so they
  cannot push, write to PRs or run bd, and nothing bypasses that check. The
  product owner's confined runs stay on the host, on an allow list.
- **Approval is derived, not stored**
  ([`gitx.CleanUpdate`](../internal/gitx/gitx.go)): the last review said
  `merge` and the head is the reviewed head or exactly it merged with the
  default branch. So GitHub's "Update branch" keeps the review, and any other
  push is reviewed again.
- **Avoid conflicts instead of rebasing in cascades.** Small beads, one bead
  per `area:` in flight ([`pipeline.Schedule`](../internal/pipeline/schedule.go)),
  no stacked PRs, and only the head of the merge line is brought up to date,
  right before it merges
  ([`pipeline.MergeLine`](../internal/pipeline/mergeline.go)). The GitHub
  merge queue path is not yet tested against a real queue.
- **A failed check goes to the author first; a runner that did not come is
  rerun before anyone is asked**
  ([`pipeline.TriageCI`](../internal/pipeline/ci.go)).
- **A check red on main is main's, not the author's.** A PR whose failed
  checks fail on the default branch's head too waits, outside the merge line
  so a fix for main can still merge, and the lead hears once per red main
  head ([`waitForMain`](../internal/pipeline/ci.go),
  [`observeMain`](../internal/dispatch/observe.go)). Reverting main is left to
  people.
- **The merge line does not wait on CI forever.** When no check runs at its
  head past a deadline, CI is restarted once, then the lead is asked; a check
  stuck on main stops holding PRs, and the lead hears of it
  ([`waitChecks`](../internal/pipeline/nochecks.go),
  [`waitForMain`](../internal/pipeline/ci.go)).
- **The review is the provider's own.** A review run first runs its CLI's
  built-in code review on the PR's changes (Claude Code's `/code-review`,
  `codex exec review` or agy's `/review-agent`), and
  [review-pr](../plugin/skills/review-pr/SKILL.md) turns its report into the
  factory's verdict, adding what only the factory knows: the criteria, the
  lead's answers, the scope and the risks
  ([`container.AfterReview`](../internal/container/review.go)).
- **The reviewer checks the risks on the real change.** It names every
  risk the change at the PR's head carries, from the [same definitions](../internal/beads/beadtype/beadtype.go) the
  planner uses; one the bead was not allowed stops the merge and asks the lead,
  whose Approve sends the reviewed head to the merge line and whose Deny
  drops the bead ([`pipeline.RiskQuestion`](../internal/pipeline/review.go)).
  The review reads its rules from the base branch, so a PR cannot rewrite
  its own review's: the brief quotes `AGENTS.md` from there, and every
  rule file the agents read by themselves in its clone (`CLAUDE.md`,
  `AGENTS.md`, `REVIEW.md`, `.claude/` and the like) is put back as the
  base has it ([`container.PinRulesScript`](../internal/container/workspace.go)).
- **Runs spread over a stage's models, across providers.** So one
  provider's usage limit slows the factory instead of stopping it, and a
  review by another model than the author's is a second opinion. On retry
  we prefer to change the model that failed, even if that means the author's
  model reviews in a fresh session
  ([`pipeline.PickModel`](../internal/pipeline/models.go)).
- **A usage limit holds only on its quota.** A limit on one of a
  provider's quotas, as agy has one per model group, pauses only the models
  that quota covers ([`pipeline.ScopeLimits`](../internal/pipeline/limits.go)).
- **A usage limit can end early.** While a quota is at its limit, the
  dispatcher probes it every few minutes with the model that hit it and
  lifts the limit as soon as the probe gets through, so a limit reset by
  hand needs no wait ([`probeLimits`](../internal/dispatch/limits.go));
  `factory resume` lifts every limit at once.
- **A stopped implement run is resumed, not redone.** When a restart or a
  usage limit stops one, the next run picks up its session on its model, in
  the workspace it left, instead of the model pick; a crash, a timeout or a
  missing workspace starts fresh, and reviews always do
  ([`pipeline.Step`](../internal/pipeline/state.go)).
- **A run is judged by the bead's state, never by its exit code**, save
  docker's own failure to run it, which is an interruption
  ([`pipeline.Classify`](../internal/pipeline/outcome.go)).
- **The product owner plans and refines.** It turns requests into beads
  (plan-beads, in `factory plan`) and files them into the Backlog, where
  they wait with no stage. Every bead joins the queue through refinement:
  once refinement has made it ready (shaped), a bead that names no risk
  joins the queue by itself while the queue holds fewer beads that could
  start than the repo has run slots. Each priority level gets a fair share
  of the turns to join, twice the level below's, and within a level the
  bead filed first goes first; a P4 is passed by at most 30 beads
  ([`pipeline.AutoQueue`](../internal/pipeline/queue.go)). One that names
  a risk waits for the lead to approve it (`factory approve`, or Approve on
  the board `factory board` serves on this machine), and then joins on its
  turn like the rest, allowed those risks; the planner cannot approve
  ([`pipeline.Queueable`](../internal/pipeline/autoqueue.go)). The lead's
  Queue it (`factory queue`, or on the board) puts a bead in the queue past
  its turn, and Not now (`factory later`) sets one aside in Later until they
  queue it. Queued work still passes through refinement: a bead it has not
  checked waits for it first
  ([`pipeline.DecideQueue`](../internal/pipeline/queuestage.go)). The board shows
  each bead in one of six states: Needs you, Shaping, Later, Queued,
  Building, Done; anything else is a detail on its card
  ([`pipeline.Column`](../internal/pipeline/board.go)).
  Every bead with no stage is one owner's turn: set aside (nothing works
  on it), the lead's (the planner's questions, a failed replan, or not
  planned yet), the planner's, or ready
  ([`pipeline.Owner`](../internal/pipeline/owner.go)). A bead filed not
  ready carries the planner's questions; the lead answers them on the
  board, and the dispatcher's planner replans that bead alone, with nobody
  to talk to; Send to planner sends a bead with nothing to answer
  ([`dispatch.RequestReplan`](../internal/dispatch/replan.go),
  [`contract.Plan.ReplanScope`](../internal/contract/plan_check.go)). An answer
  that sets the bead for later or closes it does so on the board, and the rounds of
  questions are capped ([`pipeline.PlanSend`](../internal/pipeline/replan.go)).
  It keeps the backlog in shape
  ([refine-backlog](../plugin/skills/refine-backlog/SKILL.md)): a round triages,
  closes stale review follow-ups, shapes what should come next, whoever
  filed it (the planner's ready beads too), sends what only the lead can
  settle to the planner, and adds ideas within the repo's product brief.
  The brief says what the repo is for and its goals, the focus first; it is
  kept in the repo's beads (`bd kv`), not its tree, so no PR can change it,
  and the lead changes it by telling the product owner, through the door
  ([`contract.Brief`](../internal/contract/brief.go),
  [`LoadBrief`](../internal/dispatch/brief.go)). With none, refinement still
  runs and files no ideas; a repo's old `.factory/charter.md` becomes the
  brief's purpose once. Refinement rates each bead it shapes with
  whether it is urgent (`urgent:yes` or `urgent:no`) and the goal it serves,
  and code computes its priority from them and whether it is a bug each
  tick: urgent while main is red P0, urgent P1, the focus goal P2, another
  goal or a bug P3, the rest P4; a
  bead takes the best level of what it blocks, and a `priority:pinned` bead
  or one nobody rated keeps its own ([`pipeline.Levels`](../internal/pipeline/level.go)).
  Reordering the goals relevels every bead at once. A goal whose beads have
  all closed, the last a week ago, is asked about in Needs you and in
  `factory status`: Done removes it from the brief, Not yet asks again a
  week later ([`pipeline.IdleGoals`](../internal/pipeline/level.go),
  [`GoalDone`](../internal/dispatch/brief.go)). It never touches a bead the lead
  set for later or must answer, and its sends to the planner count against a
  limit like its ready beads, until the lead queues, sets aside or drops them
  ([`pipeline.Sendable`](../internal/pipeline/owner.go),
  [`pipeline.PlanSlots`](../internal/pipeline/refine.go)). It touches only beads nobody has
  queued but to rate it; queued and in-flight ones it sees by title and
  rating, so it can close a follow-up that repeats one
  ([`pipeline.InFlight`](../internal/pipeline/refine.go)). It closes only
  beads the factory filed itself (follow-ups and its own ideas), and makes
  beads ready within separate limits for queue room and for beads awaiting
  the lead's Approve, whose limit is the repo's run-slot count
  ([`pipeline.QueueRoom`](../internal/pipeline/autoqueue.go),
  [`pipeline.ApprovalRoom`](../internal/pipeline/autoqueue.go),
  [`contract.Refine.Check`](../internal/contract/refine.go)). A round runs,
  with a free run slot, full queue or not, whenever the backlog or the brief
  differs from what the last round read plus its own writes, and rounds that
  applied nothing back off ([`pipeline.RefineDue`](../internal/pipeline/refine.go),
  [`pipeline.RoundFingerprint`](../internal/pipeline/refine.go)). Changes
  close together share a round: every change made before a round reads the
  backlog goes into it, and every change made while it runs, which is not
  among its own writes, into the next, as one runs at a time. When a due round
  that may make beads ready and a new build both want the last free slot
  they take turns, so at a low cap neither starves the other; a round with
  a full queue takes only a slot no build wants, and reviews and changes go
  before both ([`pipeline.TakeTurns`](../internal/pipeline/turn.go)). Each move is one guarded write,
  skipped if the bead changed since the brief
  ([`applyRefine`](../internal/dispatch/refine_apply.go)); its record keeps the
  bead as it was.
- **Judge the factory by its escapes.** An escape is a bug an agent filed
  and traced to a commit the factory itself merged; an agent's guess counts
  only when the factory's own merge records confirm it
  ([`pipeline.Trace`](../internal/pipeline/escape.go)), and the digest lists
  each with the PR it came from, so the lead can see whether the factory can
  be trusted with more and pick the escapes worth an eval case.
- **Compare work across subscriptions.** [API-equivalent cost](../internal/agentrun/usage.go)
  gives different providers a common unit. Keeping estimates separate from
  reported costs and [shared work](../internal/pipeline/usage.go) separate
  from individual beads makes a change in review effort easier to spot.
- **The factory looks back at itself, if asked.** With `retro = true` in
  the config and the factory's own checkout registered, a daily retro
  reads every repo's event log for friction that recurs and files it as
  beads with the retro as their source in the factory's backlog, where
  refinement shapes, rates and queues them like any other bead
  ([internal/dispatch/retro.go](../internal/dispatch/retro.go)). The
  [retro skill](../plugin/skills/retro/SKILL.md) is a process engineer's kaizen: it
  ranks the friction, keeps what recurs and says how to check it is gone.
  It sees the logs, not the source, so it reports what happened and names
  no cause or fix; each event carries the factory commit that wrote it, and
  each bead lists the commits its friction happened on, for refinement to
  read the code at. A merge can precede deployment by days, so the
  [follow-up comparison](../internal/pipeline/improvement.go) needs evidence
  that the running factory contains the fix. The comparison can show a
  change in friction without establishing what caused it. Code
  turns the log into a short summary, skips the model when nothing went
  wrong since the last retro, drops any finding that cites nothing new or
  names a bead it was not given, adds to the open bead that tracks a
  pattern, files a pattern whose bead was closed again only on friction
  newer than the close (related to the old bead), and writes the evidence
  and every comment itself
  ([`pipeline.PlanRetro`](../internal/pipeline/retro.go)). Refinement may
  close a retro bead as the factory's own. Only the factory repo's own
  beads are named; other repos show as counts.
- **It audits its own code as it grows.** After enough merges on a repo's
  default branch, an audit run reads what merged since the last commit it
  audited and files at most three proposals as unready beads labelled
  `audit`, which refinement shapes and rates like any found work
  ([internal/dispatch/audit.go](../internal/dispatch/audit.go),
  [audit skill](../plugin/skills/audit/SKILL.md)). It must not chase its own tail:
  merges of its own beads do not count, and it waits while one of them is
  open, unless the lead set it aside
  ([`pipeline.AuditDue`](../internal/pipeline/audit.go)). It is a planning
  round, so it takes a free run slot only after refinement, and never beside
  one. The event log is its only state: `audit.started`, and `audit.ended`
  with the commit it read or why it failed; the merges it counts are the
  `pr.merged` since the last run that read one started, and a failed run waits an hour.
