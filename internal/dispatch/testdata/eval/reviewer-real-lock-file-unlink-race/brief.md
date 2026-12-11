# Review brief: factory-i16 — File the plan session's beads as drafts and queue them only when the lead says go

- Round 1 of 3.
- PR #70 "feat(plan): file the plan session's ready beads as drafts and queue them only on the lead's go (factory-i16)": https://github.com/ericschaal/factory/pull/70
- Head under review: f9d27bb22a47a97bbbea22c4ce02dfd4253140817515f41f311448532d43c01b, on base main. It is checked out in the working directory /work/repo, on a branch of its own.
- CI: every required check passed at the head (go).
- The PR's diff against its base is `pr.diff`, next to this brief.
- Your CLI's built-in code review has reviewed the changes from the PR's base to the head. Its report is `review-report`, next to this brief.

## Bead

File the plan session's beads as drafts and queue them only when the lead says go.

## Acceptance criteria

1. Inside a factory plan conversation, factory beads apply files a bead planned ready (new, groomed or adopted) with a draft label and no stage label; a unit test checks the labels it writes
2. Outside a factory plan conversation (the lead running factory beads apply by hand) apply files ready beads with their stage as today: running it is the lead's own approval; the headless Telegram plan is unchanged until the plan-telegram bead; a test covers both modes
3. A groomed bead that already has a stage keeps it: grooming never takes queued work out of the pipeline, and discard never touches it; a test covers it
4. No command or flag reachable through the plan session's allowed tools (OwnerSession) adds a stage label to a draft; a unit test lists OwnerSession's AllowedTools and checks that none of them readies a draft
5. factory plan runs claude as a child process instead of syscall.Exec, and when the conversation ends it lists the drafts filed or groomed in that conversation (id and title) and asks once; typing go queues all of them, anything else discards them
6. Queuing a draft removes the draft label and adds stage:implement in one guarded write (unassigned only); running it twice changes nothing the second time; a test covers both
7. Discarding deletes a draft that the conversation filed, and only removes the draft label from a bead that existed before the conversation (it goes back to not ready); a test checks that an existing bead is never deleted
8. A plan can withdraw a draft filed earlier in the same conversation (the lead rejected it mid-conversation): apply deletes it if it is still a draft and unassigned, and refuses otherwise; a contract test covers the refusal
9. pipeline decisions and refine-backlog's view skip draft beads: a table test in internal/pipeline shows a draft bead is never scheduled, and refine's input excludes drafts
10. Drafts left by a conversation that ended without an answer (killed terminal) are listed when factory plan next starts in that repo, with the same go question
11. skills/plan-beads/SKILL.md says that what it files is a draft until the lead says go, and that it asks the lead to say go to factory plan when the plan is done

## Risks the lead allowed

none

## Product brief goal the bead serves

none

## AGENTS.md on main

# factory

A Go dispatcher and CLI (`cmd/factory`, `internal/…`) plus the Claude Code
skills it runs (`skills/`, `shared/`). How it fits together is in
[docs/dispatcher.md](docs/dispatcher.md).

- Check: `gofmt -l .` prints nothing, `go vet ./...`,
  `go tool staticcheck ./...` and `go test ./...` pass.
  The end-to-end tests in `internal/dispatch` need `bd` on PATH and take a few
  minutes.
- Decisions belong in `internal/pipeline` as pure functions with table tests;
  `internal/dispatch` only observes and acts.
- Commits: Conventional Commits (`feat:`, `fix:`, `docs:`, `refactor:`), one
  logical change each.
- Don't change `skills/` or `shared/` unless the bead is about them: they are
  the contract the running factory uses.
- Docs and comments follow
  [shared/source-of-truth.md](shared/source-of-truth.md): code is the source
  of truth; never restate it in docs or assume in a comment what it could
  check.

## Tests

- Tests live next to the code as `<file>_test.go`, in the same package.
- Case tables run each case with `t.Run(name, …)`, so a failure names its
  case and `go test -run 'TestX/case'` runs just that one.
- Helpers call `t.Helper()`; use `t.TempDir()` and `t.Setenv()` rather than
  creating and cleaning up by hand.
- Fixtures go in a `testdata/` directory.
- Compare with the standard library; no third-party assertion packages.
- A test that needs an external tool (`bd`, `git`) checks for it with
  `exec.LookPath` and calls `t.Skip` when it is missing.

## Files the PR changes

cmd/factory/main.go, cmd/factory/main_test.go, docs/dispatcher.md, internal/beads/beads.go, internal/contract/plan.go, internal/contract/plan_test.go, internal/dispatch/dispatch.go, internal/dispatch/e2e_test.go, internal/dispatch/lead.go, internal/dispatch/plan.go, internal/dispatch/plan_test.go, internal/dispatch/tick.go, internal/pipeline/digest.go, internal/pipeline/draft.go, internal/pipeline/draft_test.go, internal/pipeline/refine.go, internal/pipeline/refine_test.go, skills/plan-beads/SKILL.md

## PR description

Bead: factory-i16 — File the plan session's beads as drafts and queue them only when the lead says go

factory plan's conversation now files the beads it plans ready as drafts, and they are queued only when the lead types go to factory plan when the conversation ends; anything else discards them.
