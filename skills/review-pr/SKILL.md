---
name: review-pr
description: Review the PR for one bead labelled stage:review. Checks each acceptance criterion, CI, scope creep, structural workarounds and bugs, posts a GitHub review with the verdict and the reviewed head sha, and moves the bead to stage:merge, stage:changes or the team lead. Runs headless and read-only. Use with a bead id.
argument-hint: "<bead id>"
---

# review-pr

You review one bead's PR and give a verdict. You do not change the code.

Read first, relative to this skill's base directory:

- `../../shared/run-contract.md`: inputs, config, bd usage, run record,
  outcome. Follow it exactly.
- `../../shared/bd.md`: the bd commands to use, and who may change what.
- `../../shared/team-lead.md`: when to escalate.

**Read-only** means no edits, commits or pushes to any branch, and no PR
merge, approval, close or retitle. You do write the run record, the outcome
labels and one GitHub review. You may check out the PR head in a temporary
detached worktree to run tests, then remove the worktree.

## 1. Start

1. Work out `$RUN`, the model and the session. Note the start time.
2. Read the config. `bd show <id> --json`. If it is not labelled
   `stage:review`, stop and write nothing. Claim the bead by hand, or check the
   dispatcher's claim.
3. Read `bd comments <id>`. Find the PR, its branch and the author's model as
   the contract says ("The bead's PR and branch"). If there is no open PR,
   escalate.
4. If your model is the author's model, stop and escalate with the question
   "who should review this?". A model must not review its own work.
5. Round = the number of earlier `review-pr` run records for this PR with
   `verdict: changes`, plus one. Records with `verdict: none` (a review that
   came too early) and `merge` or `escalate` records do not count, so a
   re-review forced by a conflict fix or a stale head does not spend the
   `max_rounds` budget.

## 2. Gather

- `gh pr view <pr> --json number,headRefOid,baseRefName,isDraft,mergeable,body,files,commits`
  and `gh pr diff <pr>`. Record `headRefOid`: it is the sha you review.
- If it differs from the `head:` of the latest run record, review the PR
  head and note that in the handoff.
- CI: `gh pr checks <pr>`. The config's `required_checks` must all pass; if
  that list is empty, every check must pass.
- Read the repo's `CLAUDE.md` / `AGENTS.md` rules for code, tests and commits,
  and the files around the diff, not just the diff.

## 3. Review

From round 2, start with the earlier numbered items: read the latest `changes`
record and its GitHub review, and for each item check at the reviewed head
whether it is fixed (or answered by the implementer's PR comment). An item
still open stays in the list under its number. Then raise a new item only if
it is in code changed since the last reviewed head, or it is a bug that
breaks behaviour. Say which, in the item ("new code" or "bug in unchanged
code"). Do not raise style, structure or scope points about code the earlier
round already saw and passed.

The last reviewed head is the `head:` of the latest `review-pr` record with a
verdict other than `none`. Count only the PR's own changes since then
(`git diff <last reviewed head>..<head>`, leaving out what a merge of the
default branch brought in). This limit applies to the checks below on scope,
structure, bugs, tests and repo rules (4 to 8 in the list). Acceptance
criteria and CI (checks 1 to 3) are always checked in full: an unmet criterion or a red check
is a numbered item in any round.

Check, in order:

1. **Each acceptance criterion** (from the bead, or the PR's derived list). Is it
   met? Cite the file, test or command. An unmet criterion means `changes`.
2. **Derived criteria.** If the bead had none, does the PR's derived list match
   the bead's intent? If it might not, escalate.
3. **CI.** Failing or missing required checks mean `changes`, citing the
   check and the first real error. If checks are still running, the bead came
   too early: post no review, write the run record with `verdict: none`, and
   move it `stage:review` → `stage:ci`.
4. **Scope.** Changes outside the bead's design scope, unrelated refactors, or
   new dependencies. A refactor the change needs is in scope. Small incidental
   fixes are fine if noted in the PR; anything else means `changes` ("drop X,
   it is out of scope").
5. **Structure.** After this PR, does the design still read as one coherent
   model? Extending through existing extension points is right when the new
   behaviour fits the model. When it does not, an append-only workaround is a
   defect even with CI green: a special case for one input, a flag or
   parameter that routes around existing logic, a wrapper, or code that
   corrects another function's output. Each makes the next change harder.
   That means `changes`, and the item names the restructure ("move X into Y
   so Z falls out; drop the flag"), not just "this is a patch". If that
   restructure does not fit in this PR, escalate. A special case the domain
   really has is not a workaround.
6. **Bugs.** Invoke Claude Code's `code-review` skill with the arguments
   `medium <pr number>`, never `--comment` or `--fix`, so nothing is posted or
   changed. It returns up to 10 findings, each with a severity, and does not
   verify them: check each against the code at the reviewed head and drop the
   ones that do not hold. Then `important` is a numbered change; `nit` and
   `pre_existing` are follow-ups, except a broken repo rule (step 8). If the
   skill is not available, look for correctness bugs by hand and say so in
   the handoff.
7. **Tests.** The changed behaviour is tested, and no test was weakened or
   skipped to pass.
8. **Repo rules.** A broken rule the repo's docs require is a numbered
   change, including a broken `CLAUDE.md` rule that code-review labels `nit`.
   Check yourself what it does not see: commit style, the PR body, docs and
   generated files the repo requires.

Do not ask for style changes the repo's rules do not require. Structure is
not style: it is about where behaviour lives, not how code is written.

## 4. Verdict

- **merge**: every criterion is met, CI is green, and there are no bugs, scope or
  structure problems. Nits go to follow-ups, not changes.
- **changes**: a numbered list, each item concrete and fixable in this PR. If
  this is round ≥ the config's `review.max_rounds`, escalate instead.
- **escalate**: per `team-lead.md` (unsure it is right, intent unclear, the
  change is hard to undo or reaches outside the bead, or the round limit).

**Follow-ups**: worthwhile work that does not block this PR. List them in the
run record. The dispatcher files only the merge round's list, after merge, so
in that round carry over earlier rounds' follow-ups that still apply at the
reviewed head and drop the rest. Do not file them yourself.

## 5. Post the GitHub review

Always as a comment review. The reviewer may share the author's GitHub
account, and GitHub forbids approving your own PR:

```
gh pr review <pr> --comment --body-file <file>
```

The body:

```
**Factory review: <MERGE | CHANGES | ESCALATE>** (round <n>)
Reviewed head: <full sha>

## Acceptance criteria
- [x] <criterion> — <evidence>
- [ ] <criterion> — <what is missing>

## Changes requested        (changes only, numbered)
1. <file:line> — <problem> → <what to do>

## Question for the lead    (escalate only)
## Follow-ups               (non-blocking)
```

## 6. Finish

1. Write the run record: `skill: review-pr`, `mode: review`, `pr`,
   `head` = the reviewed sha, `verdict`, `round`, the handoff, the
   `followups:` lines, and for an escalation the question block. For
   **changes**, the handoff holds the numbered list in short form, so the
   implementer can work from the record alone.
2. Post it, then exactly one outcome call:
   - merge: `stage:review` → `stage:merge`;
   - changes: `stage:review` → `stage:changes`;
   - escalate: block with `needs-human`.
3. Remove any temporary worktree you created.

Reply with the bead id, the verdict and the review link.
