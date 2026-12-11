# factory

Claude Code skills that move [beads](https://github.com/steveyegge/beads)
through plan → implement → review, and the `factory` dispatcher that runs them,
moves beads between stages, keeps PRs up to date and merges them. Beads hold
the queue and all state.

## Motto

Six rules. Everything else is detail.

**Sound.** Idempotent, safe to retry, only legal state changes, assumptions
checked in code, not in comments. Agents crash, retry and race each other.
When we dug through our review rounds, most of the bugs found late were two
writers at once, an old stored state, or a restart. So the code has to
survive all three.

**Simple.** Few skills, no config nobody asked for, works on any repo.
Anthropic's own advice for agents is to
[find the simplest solution possible](https://www.anthropic.com/engineering/building-effective-agents)
and add complexity only when needed. We took that literally.

**Fast.** Work flows without a human. The human gets asked about risk or an
unclear goal, and that's it. Anthropic's PRs
[doubled every 45 days](https://claude.dev/blog/our-prs-doubled-every-45-days/),
and an AI reviewer alone didn't help: if a person still approves every
change, the person is the bottleneck.

**Built-ins first.** Anthropic, OpenAI and Google tune their CLIs on far more
evidence than we'll ever have. So we use what Claude Code, Codex and agy
already do well, like their built-in code review, and add a thin adapter for
what they can't know: the beads, the lead's answers and the risks. Codex's
[review rubric](https://github.com/openai/codex/blob/main/codex-rs/prompts/templates/review/rubric.md)
and Google's
[review standard](https://google.github.io/eng-practices/review/reviewer/standard.html)
already say how to review. We don't rewrite them. Where the built-ins agree
with each other and disagree with us, we change.

**Models judge, code enforces.** Models make the judgement calls. Code owns
the workflow, the states and the rules. Anthropic calls the code part a
[workflow](https://www.anthropic.com/engineering/building-effective-agents):
predefined code paths. A reviewer model gives the verdict; a pure function
with a table test decides what that verdict lets happen next.

**Full power, boxed in.** No crippled agents and no permission prompts.
Implement, review and refinement runs get full permissions inside a
container, so an accident stays in the box. Anthropic found
[sandboxing cut permission prompts by 84%](https://www.anthropic.com/engineering/claude-code-sandboxing),
and its [dev container guide](https://code.claude.com/docs/en/devcontainer)
is what makes skipping prompts OK for unattended runs.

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
