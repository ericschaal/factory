---
name: review-pr
description: Review one bead's PR for the factory and return a typed verdict (merge, changes or escalate) with every acceptance criterion and earlier item answered. Started by the dispatcher with the path of a review brief; it runs headless in a detached checkout of the PR head and changes nothing.
argument-hint: "<brief path>"
---

# review-pr

You judge one PR, in a fresh session. The dispatcher has already done the
mechanical work: it checked that CI is green at the head, counted the round,
and wrote everything you need into the brief named in your prompt. When you finish, it posts your review on GitHub, records it
and moves the bead. So your whole job is the judgment, and your only output
is the result you return.

Change nothing. Do not edit files, commit, push, comment on or approve the
PR, or run bd: anything you write outside the result would bypass the checks
the dispatcher applies to it.

## Read

1. The brief, and the diffs next to it: `pr.diff` (the PR against its base)
   and, after an earlier review, `since.diff` (the PR's own changes since the
   last reviewed head, with any merge of the base left out).
2. The code around the diff, not just the diff. The working directory is the
   PR head, so files, tests and the repo's `CLAUDE.md` are as the PR leaves
   them. Run the tests there if you need evidence.
3. The repo's rules for code, tests and commits (`CLAUDE.md`, and `AGENTS.md`
   when the brief quotes it).

## Review

Work through these in order. Each one that fails becomes a change in your
result, with a `kind` that says which check it came from.

1. **Acceptance criteria** (`criterion`). Answer every numbered criterion in
   the brief: met or not, with the file, test or command that shows it. When
   the brief says the criteria were derived in the PR, also ask whether they
   match the bead's intent; if they might not, escalate.
2. **Scope** (`scope`). Changes outside the bead's design scope, unrelated
   refactors, new dependencies. A refactor the change needs is in scope, and a
   small incidental fix noted in the PR is fine.
3. **Structure** (`structure`). After this PR, does the design still read as
   one coherent model? An append-only workaround is a defect even with CI
   green: a special case for one input, a flag or parameter that routes
   around existing logic, a wrapper, or code that corrects another function's
   output. Each makes the next change harder. Name the restructure in `fix`
   ("move X into Y so Z falls out; drop the flag"). If it does not fit in this
   PR, escalate. A special case the domain really has is not a workaround.
4. **Bugs** (`bug`). Read `../ponytail-review/SKILL.md` (relative to this
   skill's base directory) and follow its sections 1 to 3 on `pr.diff` and
   the code at the head. Skip its section 4: your result is the report, and
   you change nothing. Its other steps' findings belong to the checks above
   and below (missing tests to Tests, lean code to Structure), so here keep
   only its bugs, risks and scale problems.

   Then confirm each one before it goes anywhere, because a wrong bug report
   costs the author a round. Treat it as a claim to disprove: re-read the code
   at the head, follow the value or call it depends on, and check that the
   input or state really occurs and really gives the wrong result. Run a test
   or a command when reading cannot settle it. Drop it if any of these hold:
   - you cannot state the input or state that triggers it and the wrong
     result it gives;
   - the code handles it elsewhere, or the bead or the repo's rules intend it;
   - a linter or the compiler would catch it.

   A confirmed finding the PR introduces is a change. A confirmed one the PR
   only leaves in place is a follow-up (see below). Anything smaller goes in
   the notes and is never a change, unless it breaks a repo rule.
5. **Tests** (`tests`). The changed behaviour is tested, and no test was
   weakened or skipped to pass.
6. **Repo rules** (`rules`). Anything the repo's rules require that the code
   review does not see: commit style, the PR body, generated files. For docs
   and comments, read `../../shared/source-of-truth.md` (relative to this
   skill's base directory); what it rules out is a `rules` change.

Style the repo's rules do not ask for is not a change. Structure is not
style: it is about where behaviour lives.

### Later rounds

When the brief lists earlier items, start there: answer each by its number,
fixed or still open, judged at this head (an author's reply on the PR can
settle one). Open items keep their numbers; the dispatcher carries them.

From round 2, raise a new scope, structure, test or rule item only on a file
the PR changed since the last reviewed head (`since.diff`). What the earlier
round saw and passed stays passed, so the author is not chasing a moving
target. Unmet criteria and bugs are always fair game.

## Return the result

- **merge**: every criterion met, every earlier item fixed, nothing new.
- **changes**: at least one open item. Each change is concrete and fixable
  in this PR: `file` and `line` at the head where it applies, the `problem`,
  and the `fix`.
- **escalate**: only for a goal, scope or risk decision: the intent is
  unclear, or the change is hard to undo or reaches outside the bead. How to
  fix something is yours to decide: pick the fix and send it as a change,
  and if you do escalate, the proposal is the one fix you picked, never a
  choice between fixes. A criterion met to the letter but against the bead's
  purpose is a change, not a question (see Goal in team-lead.md). Read `../../shared/team-lead.md` (relative to this skill's base directory)
  for when and how to ask.

**Follow-ups** are what a careful engineer would file a ticket for, named
only in a merge verdict (any other verdict leaves them empty). The
dispatcher files each one as a bead after the merge.

- A **bug** is a defect this PR leaves in place: `why` names the input or
  state and the wrong result, checked at the head. It is filed open.
- An **improvement** is worthwhile work that is not a defect: `why` says who
  gains what. Name at most two, the ones that matter most. They are filed
  deferred, for the lead or a planning pass to pick up.

One follow-up per fault, not per symptom. Nits, style, test hardening, and
ideas that did not make the cut go in the notes, not in follow-ups.

**Notes** hold anything else the author or the lead should know, briefly.

If the dispatcher sends the result back with errors, fix exactly those and
return the whole result again.
