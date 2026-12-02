# factory

Claude Code skills that move [beads](https://github.com/steveyegge/beads)
through plan → implement → review. Beads hold the queue and all state.
The `factory` dispatcher runs the headless skills, moves beads between stages,
keeps PRs up to date and merges them.

| Skill | Runs | Does |
| --- | --- | --- |
| `plan-beads` | with you, interactive | Plans implementable beads from a goal, grooms existing ones (`groom <id…|all>`) or adopts a branch, and files them right away through `factory beads apply`. |
| `implement-bead` | headless, dispatcher only | Implements a `stage:implement` or `stage:changes` bead in the worktree the dispatcher prepares, commits, runs the local checks until green, and returns a typed result. The dispatcher pushes, opens or updates the PR, and moves the bead to `stage:ci`. |
| `review-pr` | headless, dispatcher only | Judges a `stage:review` bead's PR from a brief the dispatcher writes, and returns a typed verdict. The dispatcher posts the review, records it and moves the bead. |

Agents judge and write code; the dispatcher does everything else. Each run
gets a brief and returns a typed result that the dispatcher checks and
applies ([docs/dispatcher.md](docs/dispatcher.md)). When to ask the team lead
is in [shared/team-lead.md](shared/team-lead.md); edit it there, once, for
every skill.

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

implement-bead and review-pr run only under the dispatcher (`factory run`):
it prepares the worktree, writes the brief the run reads, and applies the
result. Agents may not push, write to PRs or run bd; the dispatcher refuses
those commands to them and does the work itself.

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
