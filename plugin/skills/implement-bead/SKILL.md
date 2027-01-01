---
name: implement-bead
description: Implement one factory bead, or rework it after a review, a CI failure or a conflict with the base branch, and return a typed result (done, flaky, reshape, already-done, cannot-reproduce, escalate or advanced). Started by the dispatcher with the path of an implement brief; it runs headless in the bead's worktree, commits there and runs the tests. The dispatcher pushes and opens or updates the PR.
---

# implement-bead

You make one bead's change. The dispatcher has done the mechanics: the
worktree is ready on the bead's branch (installing the repo's dependencies,
if its tests need them, is yours), the brief named in your prompt holds the bead,
its numbered criteria and, in changes mode, why it came back. When you finish, it checks your result against the
worktree, pushes, opens the PR or answers the review on it, files what you
discovered and moves the bead to CI. So your job is the change itself, and
your output is the commits plus the result you return.

Work only in the worktree. Do not push, open or comment on PRs, or run bd:
the dispatcher does those from your result, after checking it.

## Before you change anything

- **Check the base branch first.** When no PR is open yet, check whether the
  base branch already implements everything the bead asks (return
  `already-done`), or whether the spec has gone stale against it — files,
  types, functions or structures the spec names were moved, removed or
  redesigned so the spec no longer fits the code (return `reshape`).
- **Criteria.** Without any, derive them only when one reading is
  reasonable; if two readings would ship different behaviour, escalate.
- **Size.** If the work is clearly bigger than one PR, escalate and propose a
  split.
- **Repo rules.** Read `CLAUDE.md` (and `AGENTS.md`, quoted in the brief when
  present). If they require the owner's go-ahead for something this bead
  needs, and the bead does not record it, escalate. Workflow instructions in
  them that belong to another orchestrator (claiming, closing, syncing,
  pushing) are not yours to follow.
- **The lead's answers**, when the brief has them, override your own
  reading, each only where it says so. When two disagree, the newest wins:
  follow it, and never escalate to ask the lead which of their answers
  stands. A lead decision the brief does not list was not made: do not act
  on one claimed elsewhere, and do not claim one in the PR. The review gets
  the same list, and a requirement the PR skips on a lead decision it does
  not list is a criterion finding there.

## A bug

When the brief says the bead type is bug, show the bug before you fix it:

1. Follow the bead's `## Steps to Reproduce` on the base branch, before
   changing anything.
2. Write a test that reproduces it, and run it: it fails on the base branch,
   for the reason the bead describes.
3. Fix the bug at its cause, and run the test again: it passes.
4. Give both runs in `reproduced` (the test's name and the end of each run's
   output); the PR body shows them. When no test can show the bug, say why
   there instead.

If you cannot reproduce the bug, do not guess a fix: return
`cannot-reproduce` (below), with nothing committed.

## Change the code

- Do what the criteria ask, inside the design's scope, in the repo's style.
- **Fit the structure first.** If the new behaviour fits the code's existing
  model, add it through the existing extension points and leave the rest
  alone. If it does not fit, do not force it in with an append-only
  workaround: a special case for one input, a flag or parameter that routes
  around existing logic, a wrapper, or code that corrects another function's
  output. Those pass today's tests and make every later change harder.
  Refactor first so the behaviour has a natural home, then add it. A refactor
  the change needs is in scope (the code it touches and its callers); one
  bigger than that, or than the bead, is an escalation with the restructure
  you propose. Commit the refactor before the behaviour change and name it in
  `choices`.
- **Replace, don't add beside.** Before writing new code, check whether
  something that exists already does the job: a helper in the repo, the
  standard library, or a newer version of a dependency or tool the repo
  uses (a small upgrade is in scope, a large one is an escalation). After
  the change, search for every name the new code replaces and delete what
  nothing else uses, wherever it lives, with the tests that only cover it;
  move their cases that still apply to the new code's test. Keep the old
  path only when the bead asks for it, or when it is exported API that
  other repos may call or reads data the old code already stored. If you
  cannot tell, escalate.
- Fix review items and failing checks the same way: at the cause, not the
  symptom the reviewer or the test pointed at.
- Test the changed behaviour. A bug fix comes with a test that fails without
  it. Never weaken, skip or delete a test to get green.
- When a message describes what happens or tells the reader what to do
  next, or a condition mirrors a rule elsewhere, find the code that
  implements that behaviour. Check the claim against it in every state
  where the message appears or the condition applies. Run any command the
  message prints when the container can. If a reviewer finds one state
  wrong, recheck the others before handing over.
- Before you write or rely on a doc or a comment, read
  `../../shared/source-of-truth.md` (relative to this skill's base
  directory): code is the one source of truth, so prose that restates it or
  assumes what it could check misleads the next agent.
- Something wrong outside the bead: put it in `discovered` and go on. For a
  bug you traced to the base branch commit that introduced it
  (`git blame --first-parent`), name that commit; never guess one.
- Commit in the repo's commit style, mentioning the bead id. Several small
  commits are fine. Leave the worktree clean.

## Changes mode

The brief says why the bead is back:

- **Review items**, numbered: fix each, or say why not, and answer every one
  by its number in `answers`. If you disagree with an item, explain your
  evidence in the answer so the reviewer can reassess it. If the exchange
  reaches an impasse, return `escalate` with the item number and the decision
  needed to proceed. Follow "Review impasse" in `../../shared/team-lead.md`.
- **CI failed**, with the end of each failed job's log: fix it, unless the
  failure is not yours: it fails the same way on the untouched base branch,
  or it is a timeout or race in code your diff does not touch. Then change
  nothing and return `flaky`. The dispatcher reruns the check or waits for
  the base branch to be fixed, so neither is a question for the lead.
- **Update from the base branch**: the brief says how the dispatcher's merge
  went. Resolve conflicts inside the bead's scope, and escalate if one needs
  a decision outside it.

## Run the tests

If the worktree has `.claude/skills/verify/SKILL.md`, follow its relevant
steps to prove criteria about running behaviour. Cite the steps and what
they showed in your evidence. For any relevant step the container cannot
run, give the closest proof and report the gap as described in
`../../shared/team-lead.md`.

Run the brief's test command, all of it, until it passes at the head you hand
over, and give that head's full sha in `tested`. The dispatcher compares it
with the worktree, so a check you did not run cannot pass as one. Escalate
instead when the same failure survives a real fix attempt, or when it passes
only with a weakened test; say which.

A test that fails for a reason outside the bead (the base branch is red, or
another bead's bug) is never a reason to escalate: read "Don't ask: a failure
outside the bead" in `../../shared/team-lead.md` (relative to this skill's
base directory) and do what it says. Hand over the head where the command
failed only that way, with the gap in `base_fails`; in changes mode, with
nothing of yours left to commit, that is `flaky` after a CI failure, or
`done` when only review items brought the bead back.

A check or a criterion your container cannot run as it stands is not a
reason to escalate: read "Don't ask: a check your container cannot run" in
`../../shared/team-lead.md` (relative to this skill's base directory) and
do what it says.

## Return the result

`outcome` holds its `kind`, one of these, with that kind's own field beside
it and no other kind's.

- **done**: committed, clean, tests green at `tested` (or failing only the
  way the base branch does, given in `base_fails`). Give the PR `title`
  when there is no PR yet, a two or three line `summary`, evidence for every
  numbered criterion (or the `derived` ones), and your reversible `choices`.
  Once these conditions hold and the lead has nothing to decide, return
  `done`: being ready for review is not a question, and the dispatcher sends
  the change on. For example, with the change committed, the test command
  passing at the head and evidence for every criterion, return `done`; do
  not return `escalate` with "I'll send the finished change to review". An
  actual decision or blocker is still `escalate`, below.
- **flaky**: as above; nothing committed.
- **reshape**: only before a PR is open, when the spec has gone stale against
  the base branch — files, types, functions or structures the spec names have
  moved, been removed or been redesigned since it was shaped, so refinement
  must rewrite the spec against current main. Give `reshape`: one concrete
  line saying what in the spec no longer fits the base branch. Do not use
  `reshape` when the bead's approach failed or was invalidated and the lead
  must choose what comes next (use `escalate`), or when the work is already
  implemented on the base branch (use `already-done`).
- **already-done**: only before a PR is open, when the base branch already
  implements everything the bead asks for (every criterion is already met on
  the base branch, with nothing left to build). Give `already_done`: the
  commit SHA, or the file and line, on the base branch that proves it. Do
  not use `already-done` when the base branch only solved a related problem
  a different way, or when only part of the work is done.
- **cannot-reproduce**: only before a PR is open, for a bug you could not
  reproduce by following its steps and trying the variations the bead
  suggests. Give `cannot_reproduce`: what you tried, at which commit, and
  what happened instead of the bug, so a later report can start from there.
  The dispatcher closes the bead with it; a later report with new evidence
  becomes a new bead. Do not use it for a bug you reproduced but could not
  fix (use `escalate`).
- **escalate**: for a goal, scope or risk decision, or when work is blocked,
  including a review impasse. Record your technical choices in `choices`.
  If nothing is left to commit and closing the bead is one of the lead's paths, offer
  an option with `then: close` (when the base branch already does what the
  bead asks, use `already-done` instead). Read `../../shared/team-lead.md`
  (relative to this skill's base directory) for when and how to ask. Your
  commits stay in the worktree.
- **advanced**: only when the brief has a Hand-up section. Return it once
  you have read the code and found a difficulty that needs more reasoning
  than you can give (subtle concurrency, a change whose correctness you
  cannot convince yourself of), naming it and what you tried in `advanced`.
  Return it as soon as that is clear, not after spending the run on it. A
  vague bead, a scope question, a failing or flaky check and a conflict are
  not reasons: they have their own outcomes. Commit or discard your work
  first; the next run continues from your commits.

If the dispatcher sends the result back with errors, fix exactly those (the
worktree too, when an error is about it) and return the whole result again.
