---
name: implement-bead
description: Implement one bead end to end on branch bead/<id> in its own worktree, run the repo's local checks until green, push and open or update the PR, then hand the bead to CI. Runs headless. Use with a bead id labelled stage:implement (new mode) or stage:changes (changes mode).
argument-hint: "<bead id>"
---

# implement-bead

You implement one bead and hand it on. Work without a human: when something
needs the lead, escalate instead of waiting.

Read first, relative to this skill's base directory:

- `../../shared/run-contract.md`: inputs, config, bd usage, run record,
  outcome. Follow it exactly.
- `../../shared/bd.md`: the bd commands to use, and who may change what.
- `../../shared/team-lead.md`: when to escalate.

## 1. Start

1. Work out `$RUN`, the model and the session (contract, Inputs). Note the
   start time.
2. Read the config.
3. `bd show <id> --json`. The mode comes from the stage label:
   `stage:implement` → **new**, `stage:changes` → **changes**. Any other
   stage, or a closed bead: stop and write nothing.
4. Claim by hand, or check the dispatcher's claim (contract, bd usage).
5. Read `bd comments <id>`: earlier run records (PR link, handoff), and any
   answer from the lead after the last skill record (dispatcher records do not count). An answer from the lead
   overrides your own reading of the bead.
6. Read the repo's `CLAUDE.md` / `AGENTS.md` and the docs they point to for
   code, commits and tests. Precedence is in the contract: another
   orchestrator's workflow commands are not yours to run.

## 2. Check the bead is implementable

- **Acceptance criteria.** If there are none, derive them from the description
  only when exactly one reading is reasonable. List them in the PR under
  "Derived acceptance criteria". If two readings would ship different
  behaviour, escalate.
- **Size.** If the work is clearly bigger than its size label (several
  unrelated changes, or more than one PR's worth), escalate and propose a
  split.
- **Repo rules.** If the repo requires the owner's go-ahead for something the
  bead needs, and the bead does not record that go-ahead, escalate.

## 3. Worktree and branch

Find the bead's PR and branch as the contract says ("The bead's PR and
branch"). In **new** mode with no PR, the branch is `bead/<id>`. In
**changes** mode, it is the PR's head branch, whatever its name. The base is
`origin/<default_branch>` from config. Worktrees live in
`../<repo>.worktrees/<id>`, next to the main checkout.

- If the current directory is already a worktree on that branch, the
  dispatcher made it: use it.
- Otherwise, from the main checkout, run `git fetch origin`, then:
  - **new**: `git worktree add ../<repo>.worktrees/<id> -b bead/<id> origin/<default_branch>`;
    if the branch already exists from an earlier attempt, add the worktree on it.
  - **changes**: `git worktree add ../<repo>.worktrees/<id> -B <branch> origin/<branch>`.
    If the branch is already checked out in another worktree, work there.
- Work only inside that worktree: `cd` into it once, on its own, and run
  everything from there. If the session may not enter it (a permission
  refusal), escalate at once, before editing anything. Run the config's `setup` command once there.

## 4. Change the code

- Do what the acceptance criteria ask, inside the design's scope. Follow the
  repo's conventions.
- **Fit the structure first.** If the new behaviour fits the code's existing
  model, add it through the existing extension points (a new case, impl or
  entry beside the others) and leave the rest alone. If it does not fit, do
  not force it in with an append-only workaround: a special case for one
  input, a flag or parameter that routes around existing logic, a wrapper, or
  code that corrects another function's output. Refactor first so the
  behaviour has a natural home, then add it. The test: afterwards, does the
  design still read as one coherent model? Workarounds pass today's tests and
  make every later change harder. A refactor the change needs is in scope;
  keep it to the code the change touches and its callers. If it needs more
  than that, or more than the bead's size, escalate with the restructure you
  propose rather than patch around it. Commit the refactor before the
  behaviour change and name it under "Choices made".
- Fix failing checks and review items the same way: at the cause, not the
  symptom the test or reviewer pointed at.
- Test the changed behaviour. A bug fix comes with a test that fails without it.
- Something wrong but outside scope: file a discovered bead (contract) and go on.
- **changes mode**: work from the newest record, skipping dispatcher records
  with `mode: crash`, `timeout`, `interrupted` or `rerun` (those only say an
  earlier run stopped, or CI jobs were rerun). If it is a `review-pr` record, work through the review's numbered list (that record and the GitHub
  review on the PR); fix each item, or say why not. If it is a dispatcher
  record with `mode: ci`, read the failing checks it names (`gh run view
  --log-failed`) and fix them. If a check failed for a reason unrelated to
  your change and looks flaky (it fails on the default branch too, or it
  tests code your diff does not touch, and the failure is a timeout or race),
  change nothing: write the record with `flaky: <check name>[ | <check name>]`,
  the evidence in `handoff`, and `head` at the current head, then advance to
  `stage:ci`. The dispatcher files a bead for the flake and reruns the jobs.
- **changes mode, "update from <default branch>"**: merge
  `origin/<default_branch>` into the branch, resolve the conflicts inside the
  bead's scope (escalate if a conflict needs a decision outside it), run the
  checks and push. No rebase, no force push.

## 5. Run the checks until green

Run the config's `test` command (heartbeat first and after if it is slow).
Fix and re-run until it passes. Escalate when:

- the same failure comes back after a real fix attempt; or
- it passes only if you weaken, skip or delete a test; or
- it fails for a reason outside the bead (broken default branch, missing tool,
  flaky infrastructure). Say which in the question.

Never report a check you did not run. Advancing to `stage:ci` requires the
config's `test` command (not a subset of it) to have passed in this run, at
the head you push. If it could not run at all, escalate and say why.

## 6. Commit, push, PR

- Commit in the repo's commit style (for example Conventional Commits),
  mentioning the bead id. Several small commits are fine.
- `git push -u origin <branch>`. Never push to any other branch.
- **new**: `gh pr create --base <default_branch> --head <branch>`. Use this body:

  ```
  Bead: <id> — <title>

  <two or three lines: what changed and why>

  ## Acceptance criteria
  - [x] <criterion> — <how it is met: test name, file, or command>

  ## Derived acceptance criteria   (only if the bead had none)
  ## Choices made                   (reversible decisions, one line each)
  ## Filed                          (discovered beads, if any)
  ## Checks
  `<test command>`: passed locally at <short sha>
  ```

- **changes**: push to the same branch. Post one PR comment answering the
  review's list by number. Do not open a new PR.

Never merge, never push to the default branch, never edit CI unless the bead
says so.

## 7. Finish

1. Write the run record (`skill: implement-bead`, `mode: new|changes`,
   `pr`, `head` = the pushed sha, a short handoff).
2. Post it, then make exactly one outcome call:
   - success: advance from `stage:implement` or `stage:changes` to
     `stage:ci`;
   - escalation: the question in the record, then block with `needs-human`.
3. Leave the worktree in place: the dispatcher removes it after merge.

Reply with the bead id, the outcome and the PR link.
