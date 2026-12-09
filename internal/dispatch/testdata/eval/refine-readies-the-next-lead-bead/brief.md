# Backlog refinement brief

The queue has room for one: you may make one bead ready this round.

You may send one bead to the planner this round.

## Product brief

A small command-line tool.

- Focus goal `clear-errors`: Keep the CLI's error messages clear and consistent. Done when: every command's error names the flag or file at fault.
- Goal `prune-dead-code`: Prune dead code. Done when: nothing in the tree is unused.

## Backlog (3 beads you may touch)

### app-h1 — Name the unknown flag in status's error

task, P2, open

Description:
`app status --nope` prints only "bad flag". It should name the flag, as `app log` does (cli/log.go).

### app-h3 — A dark theme for the HTML report

task, P4, deferred

Description:
Maybe one day: the report could follow the system's dark mode.

### app-f2 — Store the event log in SQLite instead of JSON lines

task, P2, deferred, the factory's

Description:
Earlier round's idea: reading events.jsonl gets slow past 100k lines. Move the event log into SQLite, with a migration of existing logs, and update every reader (cli/log.go, cli/status.go, digest/digest.go).
