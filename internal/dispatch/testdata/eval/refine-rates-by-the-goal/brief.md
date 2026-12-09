# Backlog refinement brief

The queue has room for 2: you may make up to 2 beads ready this round.

You may send one bead to the planner this round.

## Product brief

A small command-line tool.

- Focus goal `clear-errors`: Keep the CLI's error messages clear and consistent. Done when: every command's error names the flag or file at fault.
- Goal `prune-dead-code`: Prune dead code. Done when: nothing in the tree is unused.

## Backlog (2 beads you may touch)

### app-h1 — Name the unknown flag in status's error

task, P3, open

Description:
`app status --nope` prints only "bad flag". It should name the flag, as `app log` does (cli/log.go).

### app-h4 — Print errors in red when the terminal supports color

task, P3, open

Description:
Errors would stand out more in red. Use the terminal's color support when it has one, plain text otherwise.
