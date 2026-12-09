# Replan rl-12

The lead answered your questions on the board, round 1 of 2. Make it ready if the answers settle it, else ask what is still open.

## rl-12 — Export run history

epic, P2

Description:
The lead wants to take run history out of runlog, to look at it elsewhere and keep a record. Today `runlog history` only prints a table to the terminal.

## Your questions

1. Which formats should the export write? It decides who can use it without extra tools.
I'll write JSON only, so scripts can read it.

Which formats should the export write? It decides who can use it without extra tools.

A) JSON only: scripts read it; people need a tool to view it
B) JSON and CSV: CSV opens in a spreadsheet too, chosen with a flag
Recommended: A, because one format is less to build and test.

2. Should the export hold the runs of archived projects?
I'll export only live runs, since archived ones are packed away and nothing reads them back yet.

Should the export hold the runs of archived projects?

A) Live runs only: what history shows today
B) Live and archived runs: a complete record, but archives must be read back first
Recommended: A, because reading archives back is work of its own.

## The lead's answers

1. Which formats should the export write? It decides who can use it without extra tools.
   B) JSON and CSV
2. Should the export hold the runs of archived projects?
   B) Live and archived runs

## Its children, already filed
- rl-12.1 — Export the latest runs as JSON with --limit (closed)
- rl-12.2 — Add --format csv to the export (open)
