# Run contract

Every factory skill follows this file. It covers the inputs a run gets, where
its settings come from, how it claims and releases a bead, the run record it
leaves and the two ways a run may end.

**implement-bead and review-pr are briefed runs.** Each takes a brief from
the dispatcher and returns a typed result (`internal/contract`, checked
against a JSON Schema generated from the Go type). They touch no bd and no
GitHub state, and implement-bead pushes nothing: the dispatcher pushes,
opens or answers the PR, posts the review, writes their run records and
moves the bead. For them only the stage labels and the escalation guide below
apply; the inputs, claims, records and outcome calls are the dispatcher's.

## Beads hold the queue and all state

A work bead carries:

| Field | Meaning |
| --- | --- |
| title, description | What to change and why, in plain words. |
| acceptance criteria | A checklist (`- [ ] …`). Each item is checkable by reading the diff, running a command or using the product. |
| design | Scope hint: likely files or modules, and what is out of scope. |
| label `size:s` or `size:m` | `s`: one focused change. `m`: a few files, still one PR. Anything bigger is split before it is queued. |
| priority | 0 (urgent) to 4 (someday). |
| deps, parent | Blocking beads; the epic it belongs to. |
| label `area:<x>` | Optional. The part of the repo it touches. |

### Stage labels

A bead in the pipeline has exactly one stage label:

| Label | Who acts | Next |
| --- | --- | --- |
| `stage:implement` | implement-bead, new mode | `stage:ci` |
| `stage:ci` | dispatcher waits for the required checks, then triages a red result | `stage:review`; cancelled or timed-out jobs are rerun; a failed check goes to `stage:changes`, unless the author called it flaky at this head (then a bead is filed and the jobs rerun) |
| | dispatcher, when GitHub reports the PR conflicting | `stage:changes` with "update from <default branch>" (also from `stage:review`) |
| `stage:review` | review-pr | `stage:merge` or `stage:changes` |
| `stage:changes` | implement-bead, changes mode (same author and session where possible) | `stage:ci` |
| `stage:merge` | dispatcher: a first-come merge line; only its head is updated from the default branch and merged | closed. A clean update (the new head only merges the default branch into the reviewed head) keeps the approval and waits for CI; any other new head goes back to `stage:ci`, then review; a conflict or red CI goes to `stage:changes` |

A bead with no stage label is waiting for planning. Discovered beads are filed
that way.

### Status is beads-native

- `open`: waiting for its stage's actor.
- `in_progress`: a run holds it; the assignee is the run id.
- `blocked` + label `needs-human`: waiting for the team lead. The stage label
  stays, so the bead resumes at the same stage once answered.
- `closed`: merged (the dispatcher closes it) or dropped.

## Inputs

A skill is started with a bead id. When the dispatcher starts it, the
environment also holds:

| Variable | Meaning |
| --- | --- |
| `FACTORY_RUN_ID` | The run id. The dispatcher has already claimed the bead with it. |
| `FACTORY_MODEL` | The model id running this skill. |
| `FACTORY_SESSION_ID` | The agent session id, so a later run can resume it. |

Read them with `env | grep '^FACTORY_'` (macOS `printenv` takes a single
name, so a multi-name call prints nothing). Do not guess them.

Run by hand (no `FACTORY_RUN_ID`):

- run id: `manual-<UTC time as YYYYMMDDTHHMMSSZ>`, for example
  `manual-20261201T170500Z`;
- model: your own model id; session: `unknown` unless you know it;
- claim the bead yourself (see below).

`$RUN` below means the run id.

## Config

Read the first file that exists:

1. `.factory/config.toml` in the current checkout;
2. `.factory/config.toml` in the main checkout (the first path that
   `git worktree list` prints). The config may be untracked, so a fresh
   worktree may not have it.

The keys are documented in `config.example.toml` at the plugin root. A missing
key takes the default shown there. With no config at all, read the default
branch from `gh repo view --json defaultBranchRef --jq .defaultBranchRef.name`
(a local `origin/HEAD` can be stale). Take the setup and test
commands from the repo's docs. Say in your handoff that no config was found.

## Repo rules and precedence

Read the repo's `CLAUDE.md` and `AGENTS.md` (and what they link to for code,
commits, tests and checks) before changing anything. They govern how code is
written, committed and checked.

Workflow instructions in those files are superseded by this contract: do not
follow them. That covers another orchestrator's commands (priming, claiming,
"done" or hand-off commands) and the tracker's own session protocol (closing
beads, syncing or pushing the bead database, "always push before you stop").
Repo rules that require the owner's go-ahead (for example before touching shared hardware, production or
customer data) still apply. Treat such a rule as an escalation trigger.

## bd usage

Every bd command a skill runs is in `bd.md`, next to this file, with who may
change what. In short: every write passes `--actor "$RUN"`. A run never closes
its bead and never syncs or pushes the bead database. It edits no other bead
except to file a new one (plan-beads grooming is the one exception).

## The bead's PR and branch

- **PR**: the `pr:` of the latest run record that has one. If no record has a
  PR, the open PR whose head branch is `bead/<id>`.
- **Branch**: that PR's head branch (`gh pr view <pr> --json headRefName`).
  It may have any name. Work that started outside the factory keeps its
  branch. With no PR yet, the branch is `bead/<id>`.
- **Author model**: the `model:` of the latest implement-bead record. If there
  is none (the work was adopted), the author is unknown.

## Run record

Each run appends exactly one comment to the bead before it releases the bead.
The dispatcher writes its own records, and review-pr's, as `factory-run v2`:
the header line, then one JSON document with the same keys (the question and
the review are typed objects there). Skill runs that still write their own
records use the v1 text format below; both are read.
Write it to a file and post it with `bd --actor "$RUN" comment <id> --file <path>`.
The dispatcher counts attempts from these comments, and the reviewer counts its
rounds from them, so keep
the keys exact. The dispatcher writes records of its own too, with
`skill: dispatcher` (see below).

```
factory-run v1
run: <run id>
skill: <plan-beads | implement-bead | review-pr>
mode: <new | changes | plan | groom | adopt | review>
model: <model id>
session: <session id or unknown>
started: <UTC ISO 8601>
ended: <UTC ISO 8601>
outcome: <stage:… label set | needs-human>
pr: <PR URL or none>
head: <commit sha the run ended on or reviewed, or none>
handoff: <1-3 short lines for the next run or the lead>
```

Never type a sha, URL or time from memory. Copy the full 40-character sha
from the output of `git rev-parse HEAD` (or the PR's `headRefOid`), and check
it with `git cat-file -e <sha>` before posting the record. A wrong `head:`
blocks the merge.

Extra keys by skill:

- review-pr's record (written by the dispatcher, v2) holds the review: the
  verdict, the round (the number of earlier `changes` verdicts on the PR,
  plus one), each criterion's answer, the open items by number, and the
  follow-ups. Older v1 review records carry `verdict:`, `round:` and
  `followups:` lines; they are still read for PRs already in review.
- An escalation adds a `question:` block (see below).
- implement-bead's record (written by the dispatcher, v2) holds the run's
  typed result, including a flaky claim (the checks and the evidence) when
  it judged a CI failure flaky and changed nothing. Older v1 records carry a
  `flaky:` line; it is still read for beads in flight.

## Outcome: exactly one of two

A run ends with one bd call after the run record. Anything else is a broken run.

**Advance**: next stage, open, unassigned:

```
bd --actor "$RUN" update <id> --status open --assignee "" --remove-label stage:<current> --add-label stage:<next>
```

**Escalate**: blocked, `needs-human`, unassigned, stage label kept:

```
bd --actor "$RUN" update <id> --status blocked --assignee "" --add-label needs-human
```

An escalation's run record carries one concrete question, written for a busy
lead (see `team-lead.md`):

```
question: <the decision needed, one sentence>
options:
  A) <option>: <consequence>
  B) <option>: <consequence>
pick: <A or B>, because <reason>
```

The lead answers with a bd comment, removes `needs-human` and sets the bead back
to `open`. The next run reads every comment since the last record written by a
skill (not by the dispatcher), and treats the lead's comment as the answer.

## Dispatcher records

The dispatcher writes a record with `skill: dispatcher` when it moves a bead for
a reason the next run must know, or when a run ends without the outcome
contract. Its `mode` says why:

| mode | Meaning | Next run |
| --- | --- | --- |
| `crash` | The run ended without an outcome. Retried once; the second failure in a row escalates. | Read the handoff: it says what was left. |
| `timeout` | The run was stopped at the timeout. The branch is kept. | Continue from the branch. |
| `interrupted` | A usage limit or a dispatcher restart stopped the run. Not a failure. | Start over from the bead and branch. |
| `ci` | Required checks failed on the PR head. | changes mode: fix the failing checks named in the handoff, or call them flaky (`flaky:`). |
| `rerun` | The dispatcher reran failed jobs at `head:` (`rerun: infra` for cancelled or timed-out jobs, `flaky` after the author called a failure flaky), listed in `checks:`. | Nothing: not a review or a failure. |
| `merge` | The PR conflicts with the default branch ("update from <default branch>"), the head changed after an approval (re-review), or the merge gate escalated. | As the handoff says. |

A dispatcher record never counts as a review round or an implement attempt.
Read the PR and author from skill records; `pr:` in a dispatcher record is a
copy.

## Shared rules

- Run one command per Bash call where you can, from the right directory
  (`git -C <dir>`, or `cd <dir>` alone first). Headless permission rules match
  whole commands, and a `cd … && …` chain is often refused.

- Stay inside the bead. File what you find instead of widening scope.
- Never merge, push to the default branch, or change CI unless the bead says
  so.
- Keep the handoff short. The PR and the diff carry the detail.
- Use non-interactive flags. A prompt hangs a headless run.
