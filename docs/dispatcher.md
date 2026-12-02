# The dispatcher

`factory run` keeps beads moving through implement, CI, review and merge.
It holds no state of its own: everything it knows comes from beads (stage
labels, claims, run records), git and GitHub. Kill it at any time, and the
next start picks up where it left off.

## Beads, stages and records

A work bead carries a title and description (what and why), acceptance
criteria (a `- [ ]` checklist, each item checkable), a design (likely files,
the approach, what is out of scope), a `size:s` or `size:m` label, a priority
(0 urgent to 4 someday), deps and a parent epic, and an optional `area:<x>`
label. The planner files beads through `factory beads apply` (or a headless
planning run's typed plan), which checks that bar before anything is written.

A bead in the pipeline has exactly one stage label:

| Label | Who acts | Next |
| --- | --- | --- |
| `stage:implement` | implement-bead, new mode | `stage:ci` |
| `stage:ci` | dispatcher waits for the required checks, then triages a red result | `stage:review`; a failed check goes to `stage:changes` (see CI triage); a conflict with the default branch goes to `stage:changes` as an update |
| `stage:review` | review-pr, once CI is green at the head | `stage:merge` or `stage:changes` |
| `stage:changes` | implement-bead, changes mode (the author's session when the dispatcher briefed it) | `stage:ci` |
| `stage:merge` | dispatcher: the merge line | closed after the merge |

A bead with no stage label is waiting for planning; discovered beads and
follow-ups are filed that way. Status is bd's own: `open` waits for its
stage's actor, `in_progress` is held by a run (the assignee is the run id),
`blocked` with `needs-human` waits for you (the stage label stays, so the bead
resumes where it was), `closed` is merged or dropped.

**Run records.** Every run leaves one comment on its bead, written by the
dispatcher as `factory-run v2`: the header line, then one JSON document with
the run, skill, mode, model, session, times, outcome, PR and head, a short
handoff, and the typed parts (the question, the review, the implement result,
the rerun). Records from before typed results (`factory-run v1`, key: value
text) are no longer read. The dispatcher's own records say why it
moved a bead (`mode`): `crash`, `timeout` and `interrupted` for runs that
stopped, `ci` for failed checks, `update` for a conflict, `rerun` for CI jobs
it reran, `merge` for a re-review or a merge it could not make, `no-pr` for a
bead past implement that had no PR.

**State.** What the dispatcher decides by is one typed value per bead,
`pipeline.State`, kept in the bead's metadata under `factory`: the PR,
failures in a row, why it is at changes, the review of its PR (rounds, open
items, approved head, place in the merge line), reruns at the head, the
author's model and session, your latest answer and the latest question.
`pipeline.Step` computes the next state from each record, and every move
writes it in the same guarded `bd update` as the stage, status and claim, so
the stage and the state never disagree. The record comment is written after
that update, for people; no code reads it. A bead with no state has the
empty one. Beads from before the state was stored got theirs once from
`factory migrate-state`, which replays their records (`pipeline.Fold`);
run it with the dispatcher stopped, after installing this version.

The pipeline's writers each have their own guard, so two never overwrite each other: a run's
release holds on its run id, the tick on an unassigned open bead, your
answer on a blocked one. A state this dispatcher cannot read (garbled, or a
newer version) is an error for that bead, never a guess: the dispatcher
leaves it alone and tells you once, with how to rebuild it.

**Your answer.** You answer an escalation with `factory answer` or on
Telegram. It goes into the state in one write guarded on the bead still
being blocked, `needs-human` comes off, and the next run's brief carries
everything you wrote since the last run. A second press finds the bead open
and changes nothing. The answer is also left as a comment. A plain
`bd comment` is a note: the dispatcher does not read it.

## How a tick works

Every 45 seconds, and once for each repo, the dispatcher runs these steps:

1. **Recover.** Finds claims held by factory runs that are no longer running
   (left over from a restart or a crash), stops any leftover process, and
   releases the bead. An interrupted run is not counted as a failure.
2. **Observe.** Builds one view per pipeline bead: the bead, its run records,
   its PR, CI on the PR's current head, whether it is behind the default
   branch, and whether its approval still holds. The state comes with the
   bead list, so observing reads no comments.
3. **Decide.** Calls pure functions in `internal/pipeline`:
   - `Decide` gives the next step for a bead at implement, changes, review or
     ci.
   - `MergeLine` decides every `stage:merge` bead at once.
   - `Schedule` picks which runs start, under the caps and the area rule.
   - `Classify` judges a finished run by the bead's state, never by its exit
     code.
4. **Act.** Moves stages, escalates, updates branches, merges and closes out
   merged beads. Every action can be repeated safely, so a tick that dies
   halfway is finished by the next one.

Runs are headless `claude -p` processes in their own process group. The
dispatcher heartbeats their bd claims and counts only awake time toward the
45-minute timeout, so a laptop that sleeps does not kill its runs.

## Approval is derived, not stored

A PR is approved when both of these hold:

- The latest review of that PR said `merge`.
- The PR head is the reviewed head, or a **clean update** of it.

A clean update means the head's tree is exactly the reviewed head merged with
the default branch (`git merge-tree`), with no conflict. This test is exact:
`git patch-id` would let a whitespace-only push through, and it would flag an
update whenever main changed lines near the PR's own. Because approval is
derived, a manual "Update branch" click on GitHub also keeps the review, and
any other push sends the bead back through CI and review.

## Keeping branches fresh

**Avoid conflicts before they happen.**

- Beads are small (S/M).
- **Area rule.** A new bead does not start while another bead with the same
  `area:` label is in flight, meaning a run holds it or its PR has not merged.
  With auto-merge off, that includes waiting for your merge click.
- Dependent beads wait for their blocker to merge, so there are no stacked
  PRs to rebase in cascades.

**Conflicts found early.** A PR at `stage:ci` or `stage:review` that GitHub
reports as conflicting goes straight back to its author with "update from
<default branch>". It does not spend a review first.

**Update just in time.** Branches are not updated every time main moves.
Only the head of the merge line is updated, right before it merges.

**The merge line.**

1. Beads at `stage:merge` line up by the time of their PR's first merge
   verdict, which comes from the run records.
2. Only the head of the line is updated and merged. While its CI reruns, the
   other merges wait.
3. **A clean update in flight holds the head.** Even a PR with an earlier place
   cannot overtake it mid-update.
4. A PR that goes back for changes and is approved again keeps its original
   place, so a PR that conflicts often is not starved.
5. After 24 hours in the line, a PR goes to you on Telegram as stuck.

**How a behind PR is updated.** In a repo that requires up-to-date branches,
the dispatcher runs GitHub's update-branch, which merges main into the PR
branch with no force push. What happens next depends on the result:

| Result | What follows |
| --- | --- |
| Clean update | The review holds. Only CI reruns, then the PR merges. This is the normal case and costs no agent time. |
| New head that is not a clean update | Back to `stage:ci`, then review. |
| Conflict | `stage:changes` with "update from main". The original author (same model, resumed session) merges main in and resolves the conflict, then CI runs and the reviewer re-reviews. That re-review is not a new round: only `changes` verdicts count toward `review.max_rounds`. |
| Red CI after the update | `stage:changes` with the failing checks. |

**GitHub's merge queue.** If a repo's branch rules have a merge queue, every
approved, green PR is handed to it instead. This path has not been tested
against a real merge queue.

**Review rounds.** The dispatcher counts rounds: the number of earlier
`changes` verdicts on the PR, plus one (re-reviews that ended in `merge` or
`escalate` do not count). From round 2 the reviewer first answers each
earlier numbered item, and raises new items only for code changed since the
last reviewed head or for bugs that break behaviour. A `changes` verdict in
round `review.max_rounds` goes to you instead; after your answer, the next
`changes` verdict goes to the author.

## Merging

- **Auto-merge off** (the default): the head of the line is kept up to date
  and green, then reported as "ready to merge" in `factory status` and on
  Telegram. When you merge it on GitHub, the dispatcher closes the bead.
- **Auto-merge on:** the dispatcher merges with `--match-head-commit`, using
  the first method the branch rules accept. If GitHub refuses the method, it
  reads the rules again and retries once, then asks you.

After a merge, the dispatcher closes the bead out in this order:

1. Files the merge review's follow-ups (skipping any that already exist) and
   lists them in the merge notice: a bug open, an improvement (at most two
   per review) deferred until you or a planning pass promote it. Only a
   merge verdict names follow-ups, so they are judged once, at the final
   head.
2. Removes the worktree and branch.
3. Closes the bead.
4. Closes the epic, if this was its last open child.

## CI triage

Infrastructure failures never reach a person; a failed check always reaches
the author first. When CI at the PR head has failed and nothing is still
running:

| What failed | What the dispatcher does |
| --- | --- |
| Only cancelled, timed-out or never-started jobs (a runner that did not come) | Reruns the failed jobs, up to 2 times at the same head, then asks you. Only reruns since your latest answer count, so your answer reruns them again. |
| A check failed (`FAILURE`) | Goes straight to the author (`stage:changes`), with the end of each failed job's log in the brief. The author fixes it, or judges it flaky and unrelated to the change and returns `flaky` with the checks and the evidence, changing nothing. |
| The author called it flaky at this head | Reruns the failed jobs once. If they fail again, back to the author, with no bead filed. If CI then passes at that head, the flake is confirmed: files a bead "Fix flaky CI check: NAME" with the author's evidence (once; an open bead with the same title is not filed again). |
| A check from outside GitHub Actions | Cannot be rerun from here: goes back to the author. |

Each rerun is a dispatcher record (`mode: rerun`) with the head, so the
count survives restarts and a new push starts fresh. In the merge line only
the head is triaged.

## Runs: a brief in, a typed result out

Agents only judge and write code. Everything mechanical is the
dispatcher's, the same way for every run:

1. **Before.** The dispatcher prepares the working directory and writes the
   run's folder next to its log (`.factory/runs/<run>/`): `brief.md`, any
   diffs, and `job.json`, the same facts typed.
2. **The run.** `claude -p --json-schema` with the schema generated from the
   result's Go type (`internal/contract`). Agents may not push, write to PRs
   or run bd (`--disallowedTools`).
3. **Check.** The result is decoded against the same schema, then held
   against the input and the state the run left. A rejected result goes back
   to the same session (`--resume`) with the exact errors, up to 3 repair
   turns. After that the run counts as failed: retried once in a fresh run,
   then you.
4. **Apply.** Every step can run twice: what goes to GitHub carries the run
   id, the record (`factory-run v2`, typed) is written once per run, and the
   claim is released last. A step that fails is retried on the next tick; a
   dispatcher restart applies a finished run's result from its log.

**Implement and rework.** The worktree is ready on the bead's branch (setup
run once when it is new). The brief holds the bead with its criteria
numbered and, in changes mode, why it is back: the review's open items by
number, the failed checks with the end of their logs, or an update from the
base branch, which the dispatcher has started merging (conflicts left for the
author). The result is `done`, `flaky` or `escalate`, with evidence per
criterion, answers per review item, the sha the tests passed at, choices and
discovered beads. The check holds it against the worktree: clean, ahead of
the base, new commits in changes mode, the tested sha is the head; a flaky
claim only names checks that failed and changes nothing. Applying `done`
pushes (never forced), opens the PR with a body built from the result or
answers the review on it, files the discovered beads, and moves the bead to
CI. A changes run resumes the author's session only when the dispatcher
briefed it.

**Review.** A review starts only on green CI at the PR head (red goes to CI
triage, running goes back to `stage:ci`), in a fresh session, in a detached
checkout of the head. The brief holds the bead, the numbered criteria, the
round, the earlier open items by number, the lead's answer and the changed
files, with `pr.diff` and, after an earlier review, `since.diff`. The result
holds the verdict, an answer per criterion and per earlier item, new changes
(kind, file, line, problem, fix), follow-ups (merge only: bugs, and at most
two improvements), a question when it escalates, and notes. The check: every
criterion and earlier item answered exactly once, the verdict consistent with
the answers, files that exist at the head, and from round 2 no new scope,
structure, test or rule item on a file unchanged since the last review.
Applying it numbers the items (open ones keep their number, new ones take the
next), posts the GitHub review, records it and moves the bead.

## Failures

| Failure | Response |
| --- | --- |
| Run ends without the outcome contract | Crash record, retry once. At implement the retry runs on the retry model; in changes mode it reuses the author's model and session (the session when the dispatcher briefed it), not the retry model. The second failure in a row escalates. |
| Timeout (45 min awake) | Run killed, branch kept, counted like a crash. |
| Usage limit | Bead released. New runs pause until the reset time, or for an hour when no reset time is given. Not counted as a failure. |
| The author's session is gone (changes mode) | Restarted with a fresh session, from the bead and branch. |
| No PR for a bead at ci, review or merge | Back to `stage:implement` with a `no-pr` record, where a new run opens the PR. If it happens again since your latest answer, you are asked; your answer sends it back once more. |
| PR closed on GitHub without merging | Dropped, with no question (see Drop). To undo it, restore the branch from the closed PR on GitHub, reopen the PR, then `bd reopen`. |
| bd, git or GitHub unreachable | That piece is skipped until the next tick. A failed call is never read as a transition. |

The lead's answer to an escalation, given in Telegram or with
`factory answer`, resets the failure count, and the counts behind the
dispatcher's own escalations (infra reruns, missing PRs).

## Drop

One action, used everywhere: `/drop`, the Drop button on every escalation
message, and a PR closed on GitHub without merging. It comments on the PR and
closes it if it is open, removes the worktree and the local and remote branch,
then closes the bead. The bead closes last, so a drop that fails halfway is
finished by the next one. A bead a run holds is not dropped: stop the run first. Escalation questions never list Drop as an option.
