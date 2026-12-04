# Implement brief: factory-e34 — Approve AskUserQuestion in the factory plan session with a PreToolUse hook

- Mode: new.
- Worktree: /work/repo, your own clone of the repository, on branch bead/factory-e34 (base main), at 0de336032f71035ed0b39e47ff107960cd6697225d7eca07590173873052fdcf. Work only there, and commit there: the dispatcher takes the branch from it.
- No PR yet: the dispatcher opens it from your result.
- Test command: `test -z "$(gofmt -l .)" && go vet ./... && go tool staticcheck ./... && go test ./...`. It must pass at the head you hand over.

## Bead

`factory plan` starts claude with `--permission-mode dontAsk`, so any tool or command that is not listed is refused instead of asked. dontAsk also refuses the AskUserQuestion dialog, even though OwnerSession puts it in --tools and --allowedTools (commit 1580371 tried exactly that). As a result the planner can't ask the lead anything through the dialog. Keep dontAsk, and approve AskUserQuestion with a PreToolUse hook passed through --settings, so the lockdown stays and the dialog works.

## Steps to Reproduce
1. Run `factory plan` with no goal, so plan-beads has to ask which mode to use.
2. The planner calls AskUserQuestion.
3. It fails with: "Permission to use AskUserQuestion has been denied because Claude Code is running in don't ask mode."

### Design (scope)

internal/agent/agent.go: add `Settings string` to Spec, documented as JSON for claude's --settings. internal/agent/claude.go: toolArgs appends --settings when it is set (so Args and InteractiveArgs both get it). internal/dispatch/owner.go: in OwnerSession, build the settings with encoding/json from a small struct or map rather than a hand-written string: {"hooks":{"PreToolUse":[{"matcher":"AskUserQuestion","hooks":[{"type":"command","command":"<prints the allow decision>"}]}]}}. The command can be a printf of a fixed JSON object. Keep AskUserQuestion in Tools. The existing AskUserQuestion allow rule is harmless and can stay. Fix the OwnerSession comment if it no longer matches. Out of scope: changing the permission mode, hooks for any other tool, the headless ownerSpec, and skills/ or shared/.

## Acceptance criteria

1. Do this first: run a probe such as `claude -p --output-format stream-json --verbose --tools AskUserQuestion --permission-mode dontAsk --settings '<the hook JSON>' -- 'Ask me one question with AskUserQuestion'` and check that the AskUserQuestion tool result does not contain "running in don't ask mode". Paste the command and the relevant tool_result line into the PR description. If it does contain the denial, do not open a PR: add a bead comment with the probe output saying the hook approach does not work, so the lead can ready the fallback bead.
2. agent.Spec has a Settings field, and toolArgs passes it as `--settings <value>` when it is non-empty and leaves the flag out when it is empty. TestInteractiveArgs (internal/agent/agent_test.go) covers both cases.
3. OwnerSession sets Settings to JSON holding one PreToolUse hook whose matcher matches only AskUserQuestion, and whose command prints a hook output with hookEventName PreToolUse and permissionDecision allow.
4. A unit test in internal/dispatch/owner_test.go parses OwnerSession's Settings and checks that the matcher is exactly AskUserQuestion. It then runs the hook's command with `sh -c`, parses its stdout as JSON, and checks for hookEventName PreToolUse and permissionDecision allow.
5. The headless ownerSpec has no Settings (asserted in a test), and TestOwnerIsConfined passes unchanged: both sessions still run with --permission-mode dontAsk and --strict-mcp-config.
6. gofmt -l . prints nothing; go vet ./... and go test ./internal/agent/ ./internal/dispatch/ pass.
