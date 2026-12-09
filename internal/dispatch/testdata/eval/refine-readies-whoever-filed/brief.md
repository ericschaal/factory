# Backlog refinement brief

The queue has room for 2: you may make up to 2 beads ready this round.

You may send up to 2 beads to the planner this round.

## Product brief

A small command-line tool.

- Focus goal `clear-errors`: Keep the CLI's error messages clear and consistent. Done when: every command's error names the flag or file at fault.
- Goal `prune-dead-code`: Prune dead code. Done when: nothing in the tree is unused.

## Backlog (3 beads you may touch)

### app-h1 — Name the unknown flag in status's error

task, P2, open

Description:
`app status --nope` prints only "bad flag". It should name the flag, as `app log` does (cli/log.go).

Design:
cli/status.go: wrap the parse error with the flag name, as cli/log.go does. Out of scope: other commands.

Criteria:
- [ ] `app status --nope` prints `unknown flag --nope`
- [ ] a test in cli/status_test.go covers it

### app-f1 — Remove the unused helper oldTrim

task, P3, deferred, the factory's, closable

Description:
Follow-up from the review of PR #41: oldTrim in util/trim.go is no longer called anywhere since trim replaced it.

### app-f2 — Store the event log in SQLite instead of JSON lines

task, P2, open, the factory's

Description:
Earlier round's idea: reading events.jsonl gets slow past 100k lines. Move the event log into SQLite, with a migration of existing logs, and update every reader (cli/log.go, cli/status.go, digest/digest.go).
