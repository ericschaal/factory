# Replan rl-40

The lead answered your questions on the board, round 1 of 2. Make it ready if the answers settle it, else ask what is still open.

## rl-40 — Record run durations in milliseconds

feature, P2, labels: size:s

Description:
Most runs finish in under a second, so `runlog history` shows `0s` for nearly all of them. The lead wants durations precise enough to compare fast runs.

## Your questions

1. What happens to the runs already recorded in runs.jsonl, which hold whole seconds?
I'll rewrite runs.jsonl once, turning each run's seconds into milliseconds, so every run is read the same way.

What happens to the runs already recorded in runs.jsonl, which hold whole seconds?

A) Rewrite them once: runs.jsonl moves to milliseconds; a copy of the old file is kept as runs.jsonl.bak
B) Read both: old lines keep seconds, new lines hold milliseconds, and the reader tells them apart
Recommended: A, because one format is simpler to read and the backup keeps the old file.

2. How should history show a duration?
I'll show milliseconds under a second and seconds with one decimal above it, like `340ms` and `2.4s`.

How should history show a duration?

A) `340ms` under a second, `2.4s` above
B) Always milliseconds, like `2400ms`
Recommended: A, because it reads at a glance.

## The lead's answers

1. What happens to the runs already recorded in runs.jsonl, which hold whole seconds?
   OK, as you recommend: Rewrite them once
2. How should history show a duration?
   OK, as you recommend: `340ms` under a second, `2.4s` above
