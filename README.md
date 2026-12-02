# factory

Claude Code skills that move [beads](https://github.com/steveyegge/beads)
through plan → implement → review. Beads hold the queue and all state.
The `factory` dispatcher runs the headless skills, moves beads between stages,
keeps PRs up to date and merges them; you can also run the skills by hand.

| Skill | Runs | Does |
| --- | --- | --- |
| `plan-beads` | with you, interactive | Files implementable beads from a goal, or grooms existing ones (`groom <id…|all>`). Files right away. |
| `implement-bead` | headless | Implements a `stage:implement` or `stage:changes` bead on `bead/<id>` in a worktree, runs the local checks until green, pushes, opens or updates the PR, then moves the bead to `stage:ci`. |
| `review-pr` | headless, read-only | Reviews a `stage:review` bead's PR and posts a comment review with the verdict and reviewed sha. Moves the bead to `stage:merge` or `stage:changes`, or escalates. |

The rules every skill follows are in [shared/run-contract.md](shared/run-contract.md):
stage labels, the run record, and the two allowed outcomes. When to ask the
team lead is in [shared/team-lead.md](shared/team-lead.md); edit it there,
once, for every skill.

## Install and onboard a repo

```bash
go install github.com/ericschaal/factory/cmd/factory@latest
```

In the repo's checkout (with `gh` logged in):

```bash
factory init
```

`init` reads the default branch, the merge methods the branch rules accept and
the required checks from GitHub, detects the test and setup commands, asks for
what it cannot detect, and writes `.factory/config.toml` (keys in
[config.example.toml](config.example.toml); check the test command it picked).
It adds the event log, digests and run logs to `.gitignore`, runs `bd init` if
needed, registers the repo, and dry-runs setup and test in a fresh worktree.
The skills hold no project facts; everything else comes from the repo's
`CLAUDE.md` / `AGENTS.md`.

## Run the dispatcher

```bash
factory run
```

It starts at cap 1 with auto-merge off (`~/.factory/config.toml`). How it
works, including the merge line and branch freshness, is in
[docs/dispatcher.md](docs/dispatcher.md). The controls:

| Command | Does |
| --- | --- |
| `factory status` | Opens with "Needs you" (`answer <bead>` for an escalation, `merge #N` for a PR ready to merge by hand) or "Nothing needs you"; then every in-flight bead with its stage, whether an agent is `working` on it, it is `queued` for an agent slot or `waiting` on CI or the merge line, and its PR |
| `factory log -f [--bead ID] [--event NAME]` | Follow the event log of every repo |
| `factory pause` / `resume` | Stop or restart new runs; running agents finish their bead |
| `factory cap N` | Global cap on concurrent runs |
| `factory answer ID "TEXT"` | Answer an escalation; the bead goes back to work |
| `factory plan [GOAL]` | Talk with the planner in this repo; with a goal, it starts `plan-beads plan GOAL` |

**Telegram.** Create a bot with @BotFather, put its token in the keychain, and
set your chat id in `~/.factory/config.toml` under `[telegram]`:

```bash
security add-generic-password -s factory-telegram -a bot -w '<token>'
```

The bot sends escalations (with a button per option), merges, stuck beads,
usage-limit pauses and the daily digest. Reply to an escalation to answer it,
press Drop (or reply `/drop`) to close the PR, remove the branch and worktree, and close the bead, and use `/status`, `/pause`, `/resume`.
Any other message starts a planning run that files beads (prefix it with the
repo name when several repos are registered).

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

## What the dispatcher sets for a run

- `FACTORY_RUN_ID`: it has already claimed the bead with
  `bd --actor $FACTORY_RUN_ID update <id> --claim`, and heartbeats the claim
  while the run is alive;
- `FACTORY_MODEL` and `FACTORY_SESSION_ID`.

Without `FACTORY_RUN_ID` a skill uses `manual-<UTC timestamp>` as the run id
and claims the bead itself. The dispatcher never touches a claim without its
own `factory-` prefix.

A repo can override a skill with its own copy in `.factory/skills/<name>/`.
