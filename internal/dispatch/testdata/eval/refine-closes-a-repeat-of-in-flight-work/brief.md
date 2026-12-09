# Backlog refinement brief

The queue has room for one: you may make one bead ready this round.

You may send one bead to the planner this round.

## Charter

1. Keep the CLI's error messages clear and consistent.
2. Prune dead code.

## Backlog (2 beads you may touch)

### app-f3 — Status should name the bad flag in its error

task, P2, open, the factory's, closable

Description:
Found while reviewing app-q1's PR: `app status --nope` prints only "bad flag", while `app log` names the flag (cli/log.go). Status should say `unknown flag --nope` too.

### app-f4 — Remove the unused oldTrim

chore, P3, open, the factory's, closable

Description:
util/trim.go still holds oldTrim, the byte-based version Trim replaced. Nothing calls it.

## Queued or being built (1 beads you may not touch)

- app-q1 — Name the unknown flag in status's error
