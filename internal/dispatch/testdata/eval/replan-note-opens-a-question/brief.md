# Replan rl-12

The lead answered your questions on the board, round 1 of 2. Make it ready if the answers settle it, else ask what is still open.

## rl-12 — Export run history

feature, P2, labels: size:s

Description:
The lead wants to take run history out of runlog, to look at it elsewhere and keep a record. Today `runlog history` only prints a table to the terminal.

## Your questions

1. Should the export be CSV or JSON? It decides who can use it without extra tools.
I'll print the history as CSV, so it opens in a spreadsheet.

Should the export be CSV or JSON? It decides who can use it without extra tools.

A) CSV: opens in a spreadsheet; nested fields are flattened
B) JSON: scripts read it; people need a tool to view it
Recommended: A, because the lead's team reads run history in spreadsheets.

2. Should failed runs be in the export?
I'll include failed runs, marked by their status, so the export matches the history screen.

Should failed runs be in the export?

A) Include them: the export matches what history shows
B) Passed runs only: smaller, but hides failures
Recommended: A, because history shows them too.

## The lead's answers

1. Should the export be CSV or JSON? It decides who can use it without extra tools.
   OK, as you recommend: CSV
2. Should failed runs be in the export?
   OK, as you recommend: Include them

Also include the runs of archived projects, if that is not a big deal.
