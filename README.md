# factory

Claude Code skills that move [beads](https://github.com/steveyegge/beads)
through plan → implement → review, and the `factory` dispatcher that runs them,
moves beads between stages, keeps PRs up to date and merges them. Beads hold
the queue and all state.

## Motto

- **Sound:** idempotent, safe to retry, only legal state changes,
  assumptions checked in code, not comments.
- **Simple:** lean, few skills, no config nobody asked for, generic for any
  repo.
- **Fast:** work flows without a human; the human is asked only about risk
  or an unclear goal.
- **Built-ins first:** trust each provider's tuning (Anthropic, OpenAI,
  Google). The factory uses what each agent CLI (Claude Code, Codex, agy)
  already does well, such as its built-in code review, and adds a thin
  adapter for what the CLI cannot know: the beads, the lead's answers and
  the risks.
- **Models judge, code enforces:** models make the judgement calls; code
  owns the workflow, the states and the rules.
- **Full power, boxed in:** agents run with full permissions, never
  crippled; containers keep them from breaking anything outside what the
  factory's code does.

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

A repo's own skills reach its runs when they are committed where each agent
looks for a project's skills: `.claude/skills/` for Claude Code,
`.agents/skills/` for Codex and agy. `npx skills add` writes both when
Claude Code is one of its targets. `factory plan` starts Claude Code in
restricted mode, which loads no project skills.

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
