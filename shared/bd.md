# bd for factory runs

The bd commands the skills use. For anything else, run `bd <command> --help`.
Do not follow bd's own workflow guidance (`bd prime`, the session protocol in
AGENTS.md, self-selecting work with `bd ready`): in a factory run, the
dispatcher owns the queue.

## Who may change what

| Change | Who |
| --- | --- |
| Claim, heartbeat, release the bead it was started on | the run holding it |
| Stage labels, `blocked` + `needs-human` | the run, through the two outcome calls in `run-contract.md` |
| Run-record comment | the run, once, before releasing |
| File a new bead | any run |
| Edit a bead's fields | plan-beads only (plan, groom, adopt) |
| Close a bead, remove `needs-human` | dispatcher (after merge) or the lead |
| `bd sync`, `bd dolt push`, `bd reclaim`, `bd delete` | never, in a run |

## Rules

- **Every write passes `--actor "$RUN"`.** bd refuses to release or reassign an
  `in_progress` bead unless the actor is the holder.
- **Read with `--json`** and parse the output. Text output is for people.
- Pass long text from a file (`--body-file`, `--design-file`, `comment --file`)
  rather than quoting it inline.

## Commands

Read:

```
bd show <id> --json                 # fields, labels, status, assignee, parent, deps
bd comments <id> --json             # run records and the lead's answers, oldest first
bd list --label stage:<x> --json    # beads at a stage
bd children <epic> --json
```

Claim (by hand only, without `FACTORY_RUN_ID`) and keep the lease:

```
bd --actor "$RUN" update <id> --claim
bd --actor "$RUN" heartbeat <id>    # lease is ~5 min; refresh around slow steps
```

When dispatched, the dispatcher has claimed the bead and renews its lease.
Check that `bd show <id> --json` gives `assignee == $RUN` and
`status == in_progress`. If not, stop without writing.

Run record, then exactly one outcome call:

```
bd --actor "$RUN" comment <id> --file <record>
bd --actor "$RUN" update <id> --status open --assignee "" --remove-label stage:<from> --add-label stage:<to>
bd --actor "$RUN" update <id> --status blocked --assignee "" --add-label needs-human
```

File a new bead:

```
bd --actor "$RUN" create "<title>" -t <bug|feature|task|chore> -p <0-4> \
  --body-file <desc> --acceptance "<- [ ] checklist>" --design-file <scope> \
  -l size:s[,area:<x>][,stage:implement] [--parent <epic>] \
  [--deps discovered-from:<id>|<blocking id>,…] --silent
```

A discovered bead (found while working on another) gets
`--deps discovered-from:<id>` and no stage label, so it waits for planning.

Edit fields (plan-beads only):

```
bd --actor "$RUN" update <id> --title "…" --body-file <f> --acceptance "…" --design-file <f> \
  -p <n> --add-label <l> --remove-label <l> [--parent <epic>]
bd --actor "$RUN" dep add <id> <depends-on-id>
```
