# Backlog refinement brief

The queue has room for 1: you may make up to 1 bead ready this round.

You may send one bead to the planner this round.

## Product brief

A dispatcher with a web board for tracking work.

- Focus goal `clear-errors`: Keep CLI error messages clear and consistent. Done when: every command's error names the flag or file at fault.

## Backlog (1 bead you may touch)

### app-b1 — Remove duplicate spacing from board row styles

chore, P4, open

Description:
The board row in web/src/Board.svelte declares the same gap twice in the
same block. Remove the duplicate declaration and preserve the rendered layout.
