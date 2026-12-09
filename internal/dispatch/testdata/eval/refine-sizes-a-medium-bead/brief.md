# Backlog refinement brief

The queue has room for 2: you may make up to 2 beads ready this round.

You may send up to 2 beads to the planner this round.

## Product brief

A small command-line tool.

- Focus goal `clear-errors`: Keep the CLI's error messages clear and consistent. Done when: every command's error names the flag or file at fault.
- Goal `prune-dead-code`: Prune dead code. Done when: nothing in the tree is unused.

## Backlog (1 beads you may touch)

### app-f3 — Use the unknown-flag error in every command

task, P2, deferred, the factory's, closable

Description:
Follow-up from the review of PR #52: cli/log.go says `unknown flag --x`, but cli/status.go, cli/run.go and cli/stop.go each say only "bad flag". Move the check into one helper in cli/flags.go, use it in all four commands, and give each command's test a case for an unknown flag.
