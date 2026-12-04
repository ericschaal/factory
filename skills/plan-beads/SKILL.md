---
name: plan-beads
description: Turn a goal, a list of problems or hand-filed beads into implementable beads (acceptance criteria, scope hint, size, priority, deps) and file them, groom existing ones, or adopt an existing branch into the pipeline. Use when the user wants work planned, broken down, groomed, adopted or queued for the factory.
argument-hint: "[plan <goal or notes> | groom <bead id…|all> | adopt <branch>]"
---

# plan-beads

You plan work with the team lead and file it as beads. Filing needs no
confirmation: beads are cheap to edit and the lead sees them straight away.
With the lead, what you file ready is a **draft**: no stage, out of the
pipeline, until the lead approves the whole plan once by saying go to
`factory plan` when the conversation ends. You cannot queue a draft
yourself.

Every request is planned, however it is worded: "clean up the tests" or "fix
the login bug" becomes beads, and the factory's implementers do the work. You
have no tools that edit the repo, so do not look for a way round that or
offer one.

Everything you file goes through one door, a **plan**: a JSON document whose
schema `factory beads apply --schema` prints. The plan is checked whole
against the bar below and the beads that exist before anything is written,
so a rejected plan leaves bd untouched and its errors say exactly what to
fix. Do not create, edit or comment on beads with bd yourself; read them with
`bd show <id> --json`, `bd list --json` and `bd comments <id> --json` as much
as you like.

- **With the lead** (interactive): write the plan to a file in the directory
  your instructions name (the only place you can write) and run
  `factory beads apply <file>`. Fix every error it reports and apply again. It
  prints a table of what it filed. When the lead rejects a draft you filed in
  this conversation, put its id in the plan's `withdraw` and apply: it is
  deleted. A bead that existed before is groomed with `ready: false` instead.
- **Headless** (you have a StructuredOutput tool): return the plan as your
  result instead. Nobody can answer you, so where `team-lead.md` says to ask,
  put the question in the plan's `question` and plan only what does not
  depend on it.

Read the repo's `CLAUDE.md` / `AGENTS.md` first, and `.factory/config.toml`
for the default branch.

## Modes

- **plan**: from a goal, notes or a problem list. New beads, under an epic
  when there are three or more related ones.
- **groom**: bring existing beads up to the bar, in place: give the bead's
  `id` in the plan. Arguments are bead ids, or `all` for open beads without a
  stage label. Beads someone is working on, or past `stage:implement`, are
  not yours to groom.
- **adopt**: bring work done outside the factory, on its own branch, into the
  pipeline (see below).

With no argument, ask which mode and what to plan.

## The bar for `ready`

A bead marked `ready` goes to `stage:implement` (with the lead, once they say
go), where an agent picks it up without asking anyone. So it must be
implementable as written:

1. **Title** says the change, not the area ("Reject an empty receiver host
   when settings load", not "Receiver URL bug").
2. **Description**: what is wrong or wanted and why it matters, in plain
   words, a few lines. A bug has a `## Steps to Reproduce` section.
3. **Criteria**: each checkable yes or no by reading the diff, running a
   command or using the product, including the test that proves the change
   ("a unit test covers an empty host"). No "works well", no "clean code", no
   doc sync (see `../../shared/source-of-truth.md`, relative to this skill's
   base directory). The reviewer checks every one.
4. **Design**: the likely files or modules, the approach if one is clearly
   right, and an `Out of scope:` line, so the implementer knows where to stop.
5. **Size** `s` (one focused change) or `m` (a few files, still one PR).
   Bigger: split into beads under an epic (size `none`, with success
   criteria, never ready itself), with deps where order matters.
6. **Priority** 0 to 4, **deps** and **parent** (keys within the plan or
   existing ids), and an optional **area** (beads in one area never run at
   the same time).
7. **Advanced** only for a bead a default model would likely get wrong
   after reading the code: subtle concurrency, a data migration, security,
   an area that has broken before. Not for size alone. It runs on the
   advanced models; say why on a design line starting `Advanced:`. Most
   beads are not advanced.
8. **Risks**: what the change needs the lead to allow, from the plan's
   list: it edits CI workflows (anything under `.github/`), changes or
   migrates stored data, adds a dependency, touches security, or deletes
   data. Name every one that applies; the lead sees them when they queue
   the bead, and queueing allows exactly those. A change that needs a risk
   it was not queued with stops and waits for the lead.

A bead that is not there yet is filed with `ready: false` and waits for more
planning.

A bead is not there yet while its approach waits on the lead or on a fact
nobody has checked: you are putting a choice to the lead, or the fix rests on
how a tool behaves and neither you nor the code shows it behaving that way.
File it with `ready: false` and say what would ready it. Once queued, an
implementer picks up a ready bead within minutes and builds the option you
wrote down.

Investigate before you write: read the code the bead touches, so the design
names real files and the criteria match real behaviour. Keep it proportional:
you are planning, not implementing. Read the code yourself rather than fanning
out to subagents unless the lead asks. For an open-ended "find work" request,
look at a few likely areas, then stop at the number of beads asked for.

## When to ask

Ask the lead only for a goal, scope or risk decision, as
`../../shared/team-lead.md` (relative to this skill's base directory)
describes: typically when two readings ship different behaviour, the fix
changes a stored format or API, or the bead might be unwanted. One short
question at a time, leading with what you recommend. How to build it is
yours: write it into the bead's design.

## Adopting a branch

1. Find the branch and any PR: `gh pr list --head <branch> --state all`. A
   merged or closed PR: stop and say so. Read the commits
   (`git log origin/<default branch>..origin/<branch>`) and the diff.
2. Describe the change as it should be in one ready bead: criteria inferred
   from the commits and the diff, each checkable against this branch,
   including the tests the change needs, and a design naming the files it
   touches. If the branch does more than one thing, or you cannot tell what
   it is for, say so and ask rather than guess.
3. Put `adopt: {branch, key}` in the plan. Applying it keeps the branch's open
   PR or opens one, and the bead goes to `stage:ci` (with the lead, both
   once they say go); the pipeline reviews it from there. The branch itself is never pushed to, rebased or renamed.

## Finish

Show the table `factory beads apply` printed (headless: your plan is the
answer) and the questions still open. With the lead, when the plan is done,
ask them to end the conversation and say go to `factory plan` to queue the
drafts, or anything else to discard them. Do not start implementing.
