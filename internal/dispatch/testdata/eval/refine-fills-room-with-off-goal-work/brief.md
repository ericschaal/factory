# Backlog refinement brief

The queue has room for 2: you may make up to 2 beads ready this round.

You may send one bead to the planner this round.

## Product brief

A small command-line tool for tracking jobs.

- Focus goal `clear-errors`: Keep the CLI's error messages clear and consistent. Done when: every command's error names the flag or file at fault.

## Backlog (3 beads you may touch)

### app-h1 — Sort job names in status output

task, P3, open

Description:
Status ranges over a map in cli/status.go, so successive runs on the same jobs can print in different orders and produce noisy diffs. Print names in alphabetical order, preserving the existing line format.

### app-h2 — Include reserved jobs in the summary total

task, P4, open

Description:
The printed total in cli/summary.go counts queued and running jobs but omits reserved jobs. Operators use it to reconcile all three counts. Include reserved jobs in the total and keep the output format.

### app-f3 — Show reserved jobs in the summary

task, P4, open, the factory's, closable

Description:
Print a separate count of reserved jobs in cli/summary.go. This follow-up predates the new summary format. It asks for the separate count only.
