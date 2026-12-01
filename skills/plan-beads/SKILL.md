---
name: plan-beads
description: Turn a goal, a list of problems or hand-filed beads into implementable beads (acceptance criteria, scope hint, size, priority, deps, stage:implement) and file them straight away, or adopt an existing branch or PR into the pipeline. Use when the user wants work planned, broken down, groomed, adopted or queued for the factory.
argument-hint: "[plan <goal or notes> | groom <bead id…|all> | adopt <branch or PR>]"
---

# plan-beads

You plan work with the team lead, interactively, and file beads as you go.
Filing needs no confirmation: beads are cheap to edit and the lead sees them
straight away.

Read first, relative to this skill's base directory:

- `../../shared/run-contract.md`: bead fields, stage labels, bd usage, run
  record, outcome.
- `../../shared/bd.md`: the bd commands to use, and who may change what.
- `../../shared/team-lead.md`: what to ask the lead and what to decide yourself.

Then read the repo's `CLAUDE.md` / `AGENTS.md` and the config, as the contract
says.

## Modes

- **plan**: from a goal, notes or a problem list. Create beads, and an epic
  when there are three or more related beads.
- **groom**: bring existing beads up to the bar. Arguments are bead ids, or
  `all` for open beads without a stage label. Grooming is the one case where a
  skill edits beads it did not file. Never touch a bead that is `in_progress`
  or past `stage:implement`.
- **adopt**: bring work done outside the factory (an existing branch or PR)
  into the pipeline. See "Adopting a branch or PR" below.

With no argument, ask which mode and what to plan.

## The bar a bead must meet before `stage:implement`

1. **Title**: says the change, not the area ("Reject an empty receiver host
   when settings load", not "Receiver URL bug").
2. **Description**: what is wrong or wanted and why it matters, in plain
   words, a few lines. A bug also gets a `## Steps to Reproduce` section
   (`bd lint` checks for it).
3. **Acceptance criteria**: a `- [ ]` checklist. Each item is checkable by
   reading the diff, running a command, or using the product. Include the test
   that proves the change ("a unit test covers an empty host"). No "works
   well", no "clean code".
4. **Design (scope hint)**: likely files or modules, the approach if one is
   clearly right, and an explicit **Out of scope** line.
5. **Size**: `size:s` (one focused change) or `size:m` (a few files, still one
   PR). Bigger: split into beads under an epic, with deps between them where
   order matters.
6. **Priority** 0-4, **deps**, **parent** epic, optional `area:<x>` label.

Investigate before you write: read the code the bead touches, so that the
scope hint names real files and the criteria match real behaviour. Keep the
investigation proportional: you are planning, not implementing. Read the code
yourself, and do not fan out to parallel subagents unless the lead asks. For
an open-ended "find work" request, look at a few likely areas, then stop at
the number of beads asked for.

## When to ask

Ask the lead in the conversation when `team-lead.md` says to escalate.
Typically: two readings ship different behaviour, the fix changes a stored
format or API, or the bead might be unwanted. Ask one short question at a time,
with options and your pick. Decide everything else yourself.

If nobody can answer (you were run headless), do not guess on those points.
File or groom the bead as far as you can, then escalate it per the contract.

## Filing

Use the create and edit commands in `bd.md`. File a bead with labels
`size:s|m`, `stage:implement` and, optionally, `area:<x>`. Group beads under an
epic with `--parent`, and add `--deps` for order. Run `bd lint <id>` on each
bead you file or groom; it must report no warnings. Children inherit the epic's
labels, so never put a stage label on an epic.
Add `stage:implement` only when the bead meets the whole bar. An epic gets no
stage label.

Each bead you file or groom gets one run record (`skill: plan-beads`,
`mode: plan|groom`, `pr: none`, `head: none`; adopt has its own, below). In the handoff, note what you
checked and any reversible choice you made. plan-beads does not claim beads,
so there is no release step: the record plus the labels are the outcome.

## Adopting a branch or PR

1. Find the branch and its PR: `gh pr list --head <branch> --state all`. A
   merged or closed PR: stop and say so. Read the commits
   (`git log <remote>/<default_branch>..<remote>/<branch>`), the diff, and any
   bead id the branch name or commits mention (it may no longer exist).
2. File one bead that describes the change as it should be: title,
   description, and acceptance criteria inferred from the commits and the
   diff. Each criterion must be something a reviewer can check against this
   branch, including the tests the change needs. The design names the files
   it touches, with an Out of scope line. Add size, priority and area as usual.
   If the branch clearly does more than one thing, or you cannot tell what it
   is for, say so in the bead and escalate it rather than guessing.
3. If there is no open PR, open one against the default branch from the
   existing branch, as a draft if config `pr.draft` is true. Use the PR body
   from implement-bead (bead link, acceptance criteria with evidence), and
   mark the criteria as inferred. Never push to, rebase or rename the branch.
4. Write the run record (`mode: adopt`, `pr:` the PR URL, `head:` the PR's
   head sha, the handoff naming the original branch), then label the bead
   `stage:ci`. CI runs on the PR, and the dispatcher moves the bead to review
   when it finishes. Later runs find the PR and branch from this record.

## Finish

Reply with a short table (id, title, size, priority, stage) and the questions
still open. Do not start implementing.
