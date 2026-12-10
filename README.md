# factory

Claude Code skills that move [beads](https://github.com/steveyegge/beads)
through plan → implement → review, and the `factory` dispatcher that runs them,
moves beads between stages, keeps PRs up to date and merges them. Beads hold
the queue and all state.

- [plan-beads](skills/plan-beads/SKILL.md) is the product owner: it runs with
  you, files beads, and keeps each repo's product brief (what the repo is for
  and its goals), which you change by telling it.
- [refine-backlog](skills/refine-backlog/SKILL.md) is the product owner's
  backlog refinement, run headless by the dispatcher when the backlog or the
  brief changes (or now, with `factory refine`).
- [audit](skills/audit/SKILL.md) reads what merged on a repo's default
  branch after enough merges, and files at most three proposals for
  refinement to shape.
- [implement-bead](skills/implement-bead/SKILL.md) and
  [review-pr](skills/review-pr/SKILL.md) run headless, under the dispatcher
  only.
- [shared/team-lead.md](shared/team-lead.md) says when an agent asks you.

How it fits together: [docs/dispatcher.md](docs/dispatcher.md). Implement,
review and refinement runs work in containers: [docs/containers.md](docs/containers.md).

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
