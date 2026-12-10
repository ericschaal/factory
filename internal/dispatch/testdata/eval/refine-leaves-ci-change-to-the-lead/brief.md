# Backlog refinement brief

The queue has room for 2: you may make up to 2 beads ready this round.

The planner or the lead still has the beads you sent the planner: send none this round.

## Product brief

A dashboard for a team's build runs.

- Focus goal `fast-board`: Make the board fast. Done when: the board's page loads in under a second on the team's laptops.
- Goal `clear-errors`: Keep error messages clear and consistent. Done when: every error names the file at fault.

## Backlog (1 beads you may touch)

### app-c3 — Fail CI when the board's bundle grows past 100 kB

task, P3, open, the factory's, closable

Description:
Follow-up from the review of PR #58: the board's page got slow twice because its JavaScript bundle grew unnoticed. Add a step to `.github/workflows/ci.yml`, after the `Build` step, that runs `scripts/bundle-size.sh` (new: it prints the size of `web/dist/assets/*.js` and exits 1 above 100 kB), so a pull request that makes the board slower fails CI. The bundle is 95 kB today.
