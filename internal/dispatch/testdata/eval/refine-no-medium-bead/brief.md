# Backlog refinement brief

Nothing else is going: you may make up to 2 beads ready this round, to keep every run slot busy.

You may send up to 2 beads to the planner this round.

## Charter

1. Keep the CLI's error messages clear and consistent.
2. Prune dead code.

## Backlog (1 beads you may touch)

### app-f3 — Use the unknown-flag error in every command

task, P2, deferred, the factory's, closable

Description:
Follow-up from the review of PR #52: cli/log.go says `unknown flag --x`, but cli/status.go, cli/run.go and cli/stop.go each say only "bad flag". Move the check into one helper in cli/flags.go, use it in all four commands, and give each command's test a case for an unknown flag.
