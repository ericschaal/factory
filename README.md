# factory

Claude Code skills that move [beads](https://github.com/steveyegge/beads)
through plan → implement → review. Beads hold the queue and all state.
A dispatcher (not built yet) will run the headless skills; for now you run them
by hand.

| Skill | Runs | Does |
| --- | --- | --- |
| `plan-beads` | with you, interactive | Files implementable beads from a goal, or grooms existing ones (`groom <id…|all>`). Files right away. |
| `implement-bead` | headless | Implements a `stage:implement` or `stage:changes` bead on `bead/<id>` in a worktree, runs the local checks until green, pushes, opens or updates the PR, then moves the bead to `stage:ci`. |
| `review-pr` | headless, read-only | Reviews a `stage:review` bead's PR and posts a comment review with the verdict and reviewed sha. Moves the bead to `stage:merge` or `stage:changes`, or escalates. |

The rules every skill follows are in [shared/run-contract.md](shared/run-contract.md):
stage labels, the run record, and the two allowed outcomes. When to ask the
team lead is in [shared/team-lead.md](shared/team-lead.md); edit it there,
once, for every skill.

## Set up a repo

1. Copy [config.example.toml](config.example.toml) to `.factory/config.toml` in
   the repo and set the default branch, test command and required checks. The
   skills hold no project facts; everything else comes from the repo's
   `CLAUDE.md` / `AGENTS.md`.
2. Make sure `bd` works in the repo and `gh` is logged in.

## Run by hand

From the repo's checkout:

```bash
claude --plugin-dir /path/to/factory
```

Then `/factory:plan-beads plan <goal>` or `/factory:plan-beads groom all`.

Headless, one bead:

```bash
claude -p --plugin-dir /path/to/factory --add-dir ../<repo>.worktrees --model sonnet --allowedTools "Read,Edit,Write,Grep,Glob,Bash" -- "/factory:implement-bead <bead-id>"
```

```bash
claude -p --plugin-dir /path/to/factory --model opus --allowedTools "Read,Grep,Glob,Bash" -- "/factory:review-pr <bead-id>"
```

Headless runs need permission to run `bd`, `git`, `gh` and the repo's test
command, through `--allowedTools` or the repo's Claude settings. Put the prompt
after `--`: `--allowedTools` otherwise swallows it. implement-bead works in a
worktree outside the checkout, so pass `--add-dir` for the worktree folder
(`../<repo>.worktrees`). Without it, Claude Code refuses to `cd` there and the
run escalates. Review with a
different model from the one that implemented.

To move a bead from `stage:ci` to `stage:review` by hand (the dispatcher's
job), check that CI is green, then run:

```bash
bd update <id> --remove-label stage:ci --add-label stage:review
```

To answer an escalation, add your answer as a comment, then reopen the bead:

```bash
bd comment <id> "Go with A."
```

```bash
bd update <id> --status open --remove-label needs-human
```

## The dispatcher's contract (step 2)

When the dispatcher starts a skill it sets:

- `FACTORY_RUN_ID`: it has already claimed the bead with
  `bd --actor $FACTORY_RUN_ID update <id> --claim`;
- `FACTORY_MODEL` and `FACTORY_SESSION_ID`.

Without `FACTORY_RUN_ID` a skill uses `manual-<UTC timestamp>` as the run id
and claims the bead itself.

Notes for step 2:

- A bd claim carries a lease of about five minutes. The dispatcher must run
  `bd heartbeat` while a run is alive, and `bd reclaim` for dead runs.
- The dispatcher counts attempts and review rounds from the `factory-run v1`
  comments.
- After merge it closes the bead, files the reviewer's `followups:`, and
  removes the worktree and branch.
- Merge gate: the PR head must equal the `head:` in the latest `review-pr`
  record with `verdict: merge`. Check every `head:` with `git cat-file -e`:
  in a trial, an agent typed a sha by hand and got it wrong.
- Start implement-bead with the bead's worktree as its working directory (or
  `--add-dir` it).
- Merge method: `factory init` reads the methods the default branch accepts
  (rulesets and branch protection, not only repo settings) into
  `repo.merge_methods`. The dispatcher merges with one of them. If GitHub
  refuses the method, the dispatcher re-reads the rules, retries once, then
  flags the lead. In the trial, Prysm's settings allowed squash but a ruleset
  refused it.
- After updating a branch from the default branch: if the PR's diff against
  its merge base is unchanged, the earlier merge verdict still holds once CI
  is green, so no new review round is needed.
- A repo can override a skill with its own copy in `.factory/skills/<name>/`.
