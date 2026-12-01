# bd for factory runs

Sources: the beads skill and its resources at the installed version
(`plugins/beads/skills/beads/` in the beads repository, v1.3.4: `SKILL.md`,
`resources/ISSUE_CREATION.md`, `resources/WORKTREES.md`,
`resources/DEPENDENCIES.md`), plus `bd prime` and `bd <command> --help`. As
that skill says, `bd <command> --help` is the reference for anything not
listed here. Never use `bd edit`: it opens an editor and hangs a headless run.

## Where the factory departs from the beads workflow

The beads session protocol is: find work with `bd ready`, claim it, work,
`bd close`, then `bd dolt push`. In the factory a dispatcher owns the queue,
so a run keeps the beads mechanics but not that ownership:

| Beads default | In a factory run |
| --- | --- |
| The agent picks work with `bd ready` | The dispatcher picks it and starts the skill with a bead id. A run never self-selects. |
| The agent claims (`update --claim`) | The dispatcher claims as `$FACTORY_RUN_ID`. Only a run started by hand claims for itself. |
| The agent closes (`bd close`) | Never in a run. The dispatcher closes after merge. |
| `bd dolt push` at session end | Never in a run. Syncing the database is the dispatcher's or the lead's job. |
| Notes field for handoffs (`--notes`) | One run-record comment per run (`bd comment`), so attempts and rounds can be counted. Runs leave `notes` alone. |
| `bd human` for human decisions | Not used: `bd human respond` closes the bead. Escalation is `blocked` + label `needs-human`, and the bead resumes at its stage. |

## Who may change what

| Change | Who |
| --- | --- |
| Claim, heartbeat and release the bead it was started on | the run holding it |
| Stage label, `blocked` + `needs-human` | the run, through the two outcome calls in `run-contract.md` |
| Run-record comment | the run, once, before releasing |
| File a new bead | any run |
| Edit a bead's fields | plan-beads only (plan, groom, adopt) |
| Close a bead, remove `needs-human`, unclaim a dead run | the dispatcher or the lead |
| `bd close`, `bd dolt push`, `bd sync`, `bd reclaim`, `bd delete`, `bd edit` | never, in a run |

## Rules

- **Every write passes `--actor "$RUN"`.** bd refuses to release or reassign an
  `in_progress` bead unless the actor is the holder.
- **Read with `--json`** when parsing (beads skill, "Output").
- Linked worktrees share the main checkout's `.beads/` (`WORKTREES.md`). If bd
  finds the wrong workspace, `bd where` shows the one it uses.
- **Acceptance criteria** say what must be true, not how to build it. **Design**
  holds the approach and trade-offs (`ISSUE_CREATION.md`). Each criterion is
  verifiable yes or no.

## Commands

Read:

```
bd show <id> --json                    # fields, labels, status, assignee, parent, deps
bd comments <id> --json                # run records and the lead's answers, oldest first
bd list --label stage:<x> --json       # beads at a stage
bd children <epic> --json
bd lint <id>                           # missing sections for the bead's type
```

Claim (by hand only, without `FACTORY_RUN_ID`) and keep the lease:

```
bd --actor "$RUN" update <id> --claim
bd --actor "$RUN" heartbeat <id>       # refresh the ~5 minute lease around slow steps
```

When dispatched, check that `bd show <id> --json` gives `assignee == $RUN` and
`status == in_progress`. If not, stop without writing.

The run record, then exactly one outcome call. `--if-assignee` makes the
release write nothing if the claim has moved:

```
bd --actor "$RUN" comment <id> --file <record>
bd --actor "$RUN" update <id> --if-assignee "$RUN" --status open --assignee "" --remove-label stage:<from> --add-label stage:<to>
bd --actor "$RUN" update <id> --if-assignee "$RUN" --status blocked --assignee "" --add-label needs-human
```

Exit code 13 means the claim moved: stop, and say so in your reply.

File a bead (`--parent` makes a child of an epic; it inherits the parent's
labels unless `--no-inherit-labels`):

```
bd --actor "$RUN" create --title="<title>" --type=<bug|feature|task|chore|epic> --priority=<0-4> \
  --body-file <description> --acceptance="<- [ ] checklist>" --design-file <design> \
  --labels size:s,area:<x>[,stage:implement] [--parent <epic>] [--deps <dep>,…] --silent
```

`--deps` takes `type:id`: a bare id or `blocked-by:<id>` means this bead waits
for that one, and `discovered-from:<id>` records where it was found. A
discovered bead gets `--deps discovered-from:<id>` and no stage label, so it
waits for planning (beads skill, "Discover work mid-task").

Edit fields (plan-beads only):

```
bd --actor "$RUN" update <id> --title="…" --body-file <f> --acceptance="…" --design-file <f> \
  --priority=<n> --add-label <l> --remove-label <l> [--parent <epic>]
bd --actor "$RUN" dep add <id> <depends-on-id>
```
