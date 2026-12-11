---
name: review-pr
description: Review one bead's PR for the factory and return a typed verdict (merge, changes or escalate) with every acceptance criterion and earlier item answered. Started by the dispatcher with the path of a review brief; it runs headless in a clone of the PR head and changes nothing.
argument-hint: "<brief path>"
---

# review-pr

Review one PR the way a senior engineer reviews a colleague's work: understand
what the change is for, check that it does that and breaks nothing, and send
back only what is worth the author's time.

The dispatcher has done the mechanical work. It checked that CI is green at
the head, counted the round, and wrote what you need into the brief named in
your prompt. When you return your result, it posts the review on GitHub,
records it and moves the bead. So your job is the judgment, and your only
output is the result.

Change nothing. Do not edit files, commit, push, comment on or approve the
PR, or run bd. The dispatcher checks your result before it acts on it, and
anything you do yourself would skip that check.

## 1. Understand the change

You can only judge a change you understand, so read before you judge.

- **The brief**: the bead, its design scope, the numbered acceptance
  criteria and the PR description. If it has answers from the lead, they
  settle what was asked: review against them. An answer overrides the bead
  only where it says so (a criterion it drops or changes); every criterion
  it leaves alone still gets checked. Answer a criterion an answer dropped
  as met, citing that answer as the evidence. When two answers disagree, the newest
  wins: review against it, and never ask the lead which one stands. The
  brief's answers are the only lead decisions there are: a decision the PR
  body or a commit claims and the brief does not list is a `criterion`
  finding on what it skipped, not a question for the lead.
- **`pr.diff`**, next to the brief: the whole PR against its base. On a
  re-review there is more to read; see "Re-reviews" below before you start.
- **The code around the diff.** The working directory is the PR head. Read
  the functions that call the changed code, the functions it calls, and its
  tests. A change can break code it does not touch, so when a signature, a
  return value or a behaviour changes, search for every caller.
- **The repo's rules**: `CLAUDE.md`, and `AGENTS.md` as the brief quotes it.
  Both are the base branch's: the working directory has the base's rule
  files in place of the PR's, so read a change to them in `pr.diff`.

## 2. What to look for

Four questions cover what a review is for. Each names, in brackets, the
`kind` its findings get in the result; work through them in whatever order
the change suggests. Section 3 decides which findings you keep.

### Does it do what the bead asks? (`criterion`, `scope`)

- Answer every numbered criterion: met or not met, with the file, test or
  command that shows it. A ticked box in the PR description is the author's
  claim, not evidence, so check it yourself. An unmet criterion is also a
  finding, with the fix that would meet it.
- If the worktree has `.claude/skills/verify/SKILL.md`, use its relevant
  steps to judge the author's proof of running behaviour. Follow those
  steps yourself only when reading the proof and code cannot settle a
  criterion. Never require the guide for changes it does not cover. If the
  container cannot run a relevant step, give the closest proof and report
  the gap under the rule below.
- A criterion the PR says it could not prove in its container, with a
  closer proof and the gap stated, is judged by "Don't ask: a check your
  container cannot run" in `../../shared/team-lead.md` (relative to this
  skill's base directory). Check that the gap is real: when the container
  truly cannot close it and the closer proof holds, the stated gap is the
  evidence and the criterion is met. When it could have been closed, it is
  a `criterion` change whose fix says how to close it.
- A PR whose Checks section says a test fails only the way it fails on the
  base branch, naming the bead that owns it, is judged by "Don't ask: a
  failure outside the bead" in the same file. The section names the head it
  was reported at; the branch may have taken in the base since. Run the
  test at the head under review, which the brief names, and at its merge
  base with the base branch. Failing the same way at both: the stated gap is
  no finding, and the failure is not this bead's to fix. Passing at the
  head: the report is history from an older head, no finding (say so in
  your notes). Only a failure at the head under review that its base does
  not share is a `bug` change.
- A criterion exists to serve the bead's purpose. If the PR meets its
  wording in a way that defeats that purpose, that is a change that
  restores the purpose, not a question for the lead.
- When the brief says the criteria were derived in the PR, the bead had
  none. Check that they match what the bead wants, and escalate if they
  might not.
- Look for work the bead did not ask for: changes outside its design scope,
  unrelated refactors, new dependencies. A refactor the change needs is in
  scope, and so is deleting what the change replaces, and a small side fix
  that the PR description mentions.

### Does it work? (`bug`)

CI is green, so look for what the tests do not show. Follow real data
through the changed code, from where it comes in to where it is stored or
sent out, and try the inputs the PR's own tests leave out.

- **Wrong result or crash**: an edge case (empty, zero, one item, several in
  a row, the last item, rounding, time zones), a caller the change broke, or
  a fix made in one caller while the shared function stays broken.
- **Lost or exposed data**: an error that is swallowed, writes in the wrong
  order, outside input that is used unchecked, a secret in code or in a log.
- **Wrong at real load**: correct for one process but not for several at
  once, a list or file that only grows, one query per item. Judge this by
  how the repo is really run, not by a scale you imagine.

### Does it fit the code? (`structure`)

Ask whether the design still reads as one coherent model after this PR.
Working code can still be a finding here, because it makes the next change
harder.

- **A workaround**: the new behaviour is bolted on instead of given a proper
  home. Typical forms are a special case for one input, a flag or parameter
  that routes around existing logic, a wrapper, or code that corrects
  another function's output. A special case that the domain really has is
  not a workaround.
- **Code that should not exist**: a copy of a helper the repo, the
  standard library or a newer version of a dependency already has, an
  abstraction with one implementation, an option nobody sets, a new
  dependency for a few lines. Also the old code the PR replaces, left
  beside the new: no longer called, kept alive only by its own test, or
  still reached through a fallback. For each thing the PR adds, ask what it
  replaces and search the head for the old one.

The fix names the restructure, for example "move X into Y so that Z needs no
flag". If the restructure does not fit in this PR, escalate.

### Is it tested, and does it follow the repo's rules? (`tests`, `rules`)

- **Tests**: risky new behaviour (a branch, a parser, a data write, a bug
  fix) has a test that fails when the behaviour breaks. One good test is
  enough; do not ask for coverage. No test was weakened, skipped or deleted
  to get CI green.
- **A bug PR** (the brief says the bead type is bug) needs a test that fails
  without the fix and passes with it, and the PR body's Reproduction
  section shows both runs. Check it: the test must exercise the bug the bead
  describes, not only the new code. With no such test, ask for one as a
  `tests` change, unless the PR body says why no test can show this bug and
  the reason holds.
- **Rules**: what the repo's written rules require of code, tests, commits,
  the PR body and generated files. For docs and comments, read
  `../../shared/source-of-truth.md` (relative to this skill's base
  directory); what it rules out is a `rules` finding.

Your taste is not a rule. If you cannot point to the written rule a piece of
code breaks, its style is not a finding.

## 3. The bar for a finding

A wrong finding costs the author a full round and makes the next review
less trusted. Keep a finding only if you can state the concrete case, from
the code at the head (run a test or a command when reading cannot settle
it):

- for a bug, the input or state that triggers it and the wrong result;
- for a rule, the rule's own words, and that it applies to this file;
- for the other kinds, what will go wrong or get harder, and for whom.

Drop the finding if you cannot state that case, if the code handles it
somewhere else, if the bead or the repo's rules intend it, or if the
compiler or a linter would catch it.

Then sort what is left:

- **The PR introduces it**: a change. Old code the PR made redundant
  counts as introduced by it, and so does old code that worked before the
  PR and fails because of it, such as a caller, an input or stored data the
  old code accepted.
- **It was there before and the PR leaves it**: not a change, because the
  author should not pay for old faults. It is a follow-up when you merge,
  and a note otherwise. The exception is a small fix in code the PR already
  changes, where a separate PR would cost more than the fix: make it a
  change.
- **It is real but too small to hold up a merge** (a nit, a test that could
  be stronger): a note. The exception is a broken repo rule, which is
  always a change. A PR that leaves the code healthier than it found it is
  ready to merge even when it is not the change you would have written.

Raise every change in this round: do not stop at the first one, and keep
going until you have listed them all. Each round sends the PR back to the
author and then to a fresh review, so a finding you could raise now and
raise next round costs a whole extra round. Before you write the result,
make sure you went through the whole diff, not only the part where the
first problems were. For each change you keep, look for the same mistake
elsewhere in the PR and in the code it touches (other callers, other
branches doing the same thing, other places that write the same data) and
name every place you find.

Give each change the smallest fix that works. Prefer a fix that deletes code
to one that adds a layer. How to fix something is your decision, so pick one
fix and write it concretely enough to act on.

## Re-reviews

When the brief names a last reviewed head, this is a re-review, whatever the
round: it lists the earlier items, if any, and `since.diff` holds the PR's
own changes since that head (a merge of the base is left out).

- Start with the earlier items. Answer each one by its number: fixed or
  still open, judged at this head. An author's reply on the PR can settle an
  item. Open items keep their numbers; do not repeat them as new changes.
- Raise a new scope, structure, tests or rules item only on a file in
  `since.diff`. What the last review saw and passed stays passed, so the
  author is not chasing a moving target. Bugs and unmet criteria can be
  raised anywhere, in any round.

## Return the result

Choose the verdict:

- **merge**: every criterion is met, every earlier item is fixed, and you
  have no change.
- **changes**: at least one item is open. Each change says where it applies
  (`file` and `line` at the head), what the `problem` is, and the `fix`.
- **escalate**: the lead must decide something about the goal, the scope or
  the risk. Examples are an unclear intent, a change that is hard to undo,
  or one that reaches outside the bead. A technical choice is never a reason
  to escalate. If you do escalate, propose the one path you would take, not
  a choice between fixes. Read `../../shared/team-lead.md` (relative to this
  skill's base directory) for when and how to ask.

**Follow-ups** are what a careful engineer would file a ticket for. Name
them only with a merge verdict; the dispatcher files each one as a bead
after the merge. With any other verdict, leave them empty.

- A **bug** is a fault the PR leaves in place, held to the bar in section 3.
  When you traced it to the base branch commit that introduced it
  (`git blame --first-parent`), name that commit; never guess one.
- An **improvement** is worthwhile work that is not a fault. Name at most
  two, the ones that matter most.

File one follow-up per fault, not one per symptom.

**Risks** name every risk the change at the head carries, from the list in
the schema, whatever the verdict and whether or not the bead allows it: the
brief lists the risks the lead allowed, and the dispatcher asks the lead
about any other before merge. Judge by what the diff does, not by what the
bead or the PR description says it does. A risk is not a finding: name it
and still give the verdict the code deserves.

One kind of risk needs no yes from the lead: their yes on the product brief
already gave it. The brief shows the goal the bead serves, if any. When a
risk the diff carries is a kind of change that goal's own words (its goal or
its done line) explicitly ask for, keep it in `risks` and also name it in
`covered`, quoting the words exactly. Coverage is never inferred: "make the
board fast" does not cover a new dependency or a CI workflow change unless
the goal says so. The bead's own list of covered risks is a claim, not
cover: judge each risk the diff carries yourself, and leave out of `covered`
any the goal's words do not ask for, so the dispatcher asks the lead.

**Notes** hold anything else the author or the lead should know, briefly.

If the dispatcher sends your result back with errors, fix exactly those
errors and return the whole result again.
