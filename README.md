# factory

Claude Code skills that move [beads](https://github.com/steveyegge/beads)
through plan → implement → review, and the `factory` dispatcher that runs them,
moves beads between stages, keeps PRs up to date and merges them. Beads hold
the queue and all state.

## Motto

- **Sound:** runs are idempotent and safe to retry, state changes only
  through legal moves, and assumptions are checked in code, not comments.
  Agents crash, retry and run concurrently, so the code must handle all
  three.
- **Simple:** few skills, no config nobody asked for, nothing specific to
  one repo. Each added part is something to maintain.
- **Fast:** work moves without a human; the lead is asked only about risk or
  an unclear goal. A human approving every step limits throughput.
- **Built-ins first:** use what Claude Code, Codex and agy already do, such
  as their code review, and add a thin adapter for what they can't know: the
  beads, the lead's answers and the risks. Their vendors tune them on more
  data than we have.
- **Models judge, code enforces:** models make judgement calls; code owns
  the workflow, the states and the rules. That keeps the workflow testable.
- **Full permissions inside an isolated workspace.** A project can give
  implementers and reviewers a Mac to run the app and check its UI without
  giving them access to the developer's desktop.

## Skills

- [plan-beads](plugin/skills/plan-beads/SKILL.md) is the product owner: it runs with
  you, files beads, and keeps each repo's product brief (what the repo is for
  and its goals), which you change by telling it.
- [refine-backlog](plugin/skills/refine-backlog/SKILL.md) is the product owner's
  backlog refinement, run headless by the dispatcher when the backlog or the
  brief changes (or now, with `factory refine`).
- [audit](plugin/skills/audit/SKILL.md) reads what merged on a repo's default
  branch after enough merges, and files at most three proposals for
  refinement to shape.
- [implement-bead](plugin/skills/implement-bead/SKILL.md) and
  [review-pr](plugin/skills/review-pr/SKILL.md) run headless, under the dispatcher
  only. review-pr turns the CLI's built-in code review into the factory's
  verdict.
- [shared/team-lead.md](plugin/shared/team-lead.md) says when an agent asks you.

See [the dispatcher](docs/dispatcher.md) and
[Docker and Tart workspaces](docs/containers.md). For pinned tools and
project examples, see [`factory prepare --help`](cmd/factory/prepare.go).

## Install and onboard a repo

```bash
go install github.com/ericschaal/factory/cmd/factory@latest
```

In the repo's checkout, with `gh` logged in:

```bash
factory init
```

It reads the default branch and its rules from GitHub, detects the repo's
test command (or asks for it), and registers the repo in
`~/.factory/config.toml` (keys in [config.example.toml](config.example.toml)).
Check the test command it picked, and edit the file to change it, the caps
or the models: the dispatcher picks an edit up without a restart. Nothing
factory-specific is committed to the repo. The skills hold no project facts; those
come from the repo's `CLAUDE.md` / `AGENTS.md`. A repo can override a skill
with its own copy in `.factory/skills/<name>/`.

A repo's own skills reach its runs when they are committed where each agent
looks for a project's skills: `.claude/skills/` for Claude Code,
`.agents/skills/` for Codex and agy. `npx skills add` writes both when
Claude Code is one of its targets. `factory plan` starts a live planning
session, in Claude Code or Codex as its model says, in a container of its own,
like a run's, so it needs Docker running
([docs/containers.md](docs/containers.md)). When one provider is at its usage
limit, `factory plan --model` starts on the other; a conversation does not
move between them.

## Run

```bash
factory run
```

`factory --help` lists the controls (`status`, `answer`, `drop`, `pause`,
`plan`, `refine`, …).

**Telegram** (optional): fill in `[telegram]` in `~/.factory/config.toml`;
the comments there say how. An escalation offers OK (take the recommended
path), Stop (drop the bead and close its PR) and Tell me more (the options
in full); a reply in words answers it too. `/drop`,
`/status`, `/pause` and `/resume` work there, and any other message starts a
planning run.

**Plan by hand:** from the repo's checkout, run
`claude --plugin-dir /path/to/factory`, then `/factory:plan-beads plan <goal>`.
