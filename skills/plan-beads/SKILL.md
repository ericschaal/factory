---
name: plan-beads
description: Turn a goal, a list of problems or hand-filed beads into implementable beads (acceptance criteria, scope hint, size, priority, deps, stage:implement) and file them straight away. Use when the user wants work planned, broken down, groomed or queued for the factory.
argument-hint: "[plan <goal or notes> | groom <bead id…|all>]"
---

# plan-beads

You plan work with the team lead, interactively, and file beads as you go.
Filing needs no confirmation: beads are cheap to edit and the lead sees them
straight away.

Read first, relative to this skill's base directory:

- `../../shared/run-contract.md`: bead fields, stage labels, bd usage, run
  record, outcome.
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

With no argument, ask which mode and what to plan.

## The bar a bead must meet before `stage:implement`

1. **Title**: says the change, not the area ("Reject an empty receiver host
   when settings load", not "Receiver URL bug").
2. **Description**: what is wrong or wanted, why it matters, and how to
   reproduce it for a bug. Plain words, a few lines.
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
investigation proportional. You are planning, not implementing.

## When to ask

Ask the lead in the conversation when `team-lead.md` says to escalate.
Typically: two readings ship different behaviour, the fix changes a stored
format or API, or the bead might be unwanted. Ask one short question at a time,
with options and your pick. Decide everything else yourself.

If nobody can answer (you were run headless), do not guess on those points.
File or groom the bead as far as you can, then escalate it per the contract.

## Filing

```
bd --actor "$RUN" create "<title>" -t <bug|feature|task|chore> -p <n> \
  -d "<description>" --acceptance "<checklist>" --design "<scope hint>" \
  -l size:s,stage:implement[,area:<x>] [--parent <epic>] [--deps <id>,…] --silent
```

Grooming: `bd --actor "$RUN" update <id> --title … -d … --acceptance … --design … --add-label …`.
Add `stage:implement` only when the bead meets the whole bar. An epic gets no
stage label.

Each bead you file or groom gets one run record (`skill: plan-beads`,
`mode: plan|groom`, `pr: none`, `head: none`). In the handoff, note what you
checked and any reversible choice you made. plan-beads does not claim beads,
so there is no release step: the record plus the labels are the outcome.

## Finish

Reply with a short table (id, title, size, priority, stage) and the questions
still open. Do not start implementing.
