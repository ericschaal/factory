---
name: review-pr
description: Turn the provider's built-in code review of one bead's PR into the factory's typed verdict (merge, changes or escalate), with every acceptance criterion and earlier item answered. Started by the dispatcher with the path of a review brief, after the built-in review has run; it runs headless in a clone of the PR head and changes nothing.
argument-hint: "<brief path>"
---

# review-pr

Your CLI's built-in code review has already read this PR and written its
report. It is tuned by the people who make your model, so trust it to find
what is wrong with the code. Your job is what it cannot know: the bead the PR
was built for, what the lead decided, and what the factory does next. Your
only output is the result.

Change nothing. Do not edit files, commit, push, comment on or approve the
PR, or run bd. The dispatcher checks your result, posts the review and
moves the bead, and anything you do yourself would skip that check.

## Read

- **The brief** named in your prompt: the bead, its design scope, the
  numbered acceptance criteria and the PR description. Answers from the lead
  settle what was asked. An answer overrides the bead only where it says so,
  and the newest answer wins when two disagree; never ask the lead which
  one stands. A decision that the PR body or a commit claims and the brief
  does not list is not the lead's: what the PR skipped because of it is a
  `criterion` change, not a question for the lead.
- **`review-report`**, next to the brief when the brief names it: the
  built-in review's report, in its CLI's own format (a JSON line, markdown
  or text).
- **`pr.diff`** (and `since.diff` on a re-review), and the code in the
  working directory, which is the PR head, as far as you need it to judge.

## The built-in's findings

Take each finding in the report and decide what it is for this PR:

- **A bug the PR introduces**, or old code it breaks or exposes again, that
  someone can hit: a `bug` change, whatever priority the report gave it. A
  rare trigger does not make it smaller.
- **Anything else the report rates as blocking**, such as a broken repo rule:
  a change of the kind that fits.
- **Anything the report does not rate as blocking** (a nit, a style or
  design remark, a suggestion): one short line in notes, or nothing.
- **A fault the PR did not introduce and does not make worse**: leave it
  out. It is not this PR's to fix.

Before you keep a finding as a change, look at the code it names at the
head. Drop it if the code shows it is wrong, and say so in notes. Report
each change at a repo-relative `file` and its `line` at the head, with the
`problem` and the smallest `fix`, in your own words; the report's file paths
may be absolute.

Do not hunt for more bugs yourself: the built-in did that. What follows is
the factory's own part, which it could not do.

## The bead

- **Criteria.** Answer every numbered criterion: met or not, with the file,
  test or command that shows it. A ticked box in the PR description is the
  author's claim, not evidence. An unmet criterion is also a `criterion`
  change, with the fix that would meet it. A PR that meets a criterion's
  wording in a way that defeats its purpose does not meet it.
- **Proof of running behaviour.** If the worktree has
  `.claude/skills/verify/SKILL.md`, judge the author's proof against its
  relevant steps, and run them yourself only when reading cannot settle a
  criterion.
- **Gaps the PR states.** A criterion the PR says its container could not
  prove, or a check it says fails only the way it fails on the base, is
  judged by "Don't ask: a check your container cannot run" and "Don't ask: a
  failure outside the bead" in `../../shared/team-lead.md` (relative to this
  skill's base directory). For a base failure, run the test at the head and
  at its merge base: failing the same way at both is no finding, and a
  failure only the head has is a `bug` change.
- **Derived criteria.** When the brief says the criteria were derived in the
  PR, check they match what the bead wants, and escalate if they might not.
- **Scope.** Work the bead did not ask for, outside its design scope, is a
  `scope` change. A refactor the change needs, deleting what it replaces, and
  a small side fix the PR description mentions are in scope.
- **A bug bead** needs a test that fails without the fix and passes with it,
  shown in the PR body's Reproduction section, and it must exercise the bug
  the bead describes. Without one, ask for it as a `tests` change, unless the
  PR body says why no test can show this bug and the reason holds.

## Re-reviews

When the brief names a last reviewed head, the built-in reviewed from the
commit the brief names: that head, or the PR's base after a force-push or a
merge from the base. When the PR has not changed since, it did not run and
there is no report. Files outside `since.diff` passed the earlier review: a
finding there that is neither a bug nor an unmet criterion goes to notes.
Answer each earlier item by its number, fixed or still open at this head; an
author's reply on the PR can settle one. Open items keep their numbers, so do
not repeat them as new changes.

## The result

- **merge**: every criterion is met, every earlier item is fixed, and you
  have no change.
- **changes**: at least one item is open.
- **escalate**: the lead must decide something about the goal, the scope or
  the risk, such as an unclear intent, a change that is hard to undo, or one
  that reaches outside the bead. A technical choice is never a reason to
  escalate. Propose the one path you would take. Read
  `../../shared/team-lead.md` for when and how to ask.

**Risks** name every risk the change at the head carries, from the schema's
list, whatever the verdict: judge by what the diff does, not by what the
bead or the PR says. The lead is asked about any the bead was not allowed.
A risk is not a finding; still give the verdict the code deserves.

Name a risk in `covered` too only when the words of the goal the brief shows
(its goal or its done line) explicitly ask for that kind of change, and
quote them exactly. Cover is never inferred, and the bead's own list of
covered risks is a claim, not cover.

**Notes** hold anything else the author or the lead should know, briefly.

If the dispatcher sends your result back with errors, fix exactly those
errors and return the whole result again.
