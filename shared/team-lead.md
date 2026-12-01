# When to ask the team lead

Ask (escalate) when a wrong guess is expensive. Decide yourself when it is
cheap to undo.

## Escalate when

- **Intent is unclear.** Two reasonable readings of the bead would ship
  different behaviour.
- **It is hard to undo.** Migrations, deleting data, changing a public API, a
  stored or wire format, or a released configuration.
- **It reaches outside the bead.** Security, authentication, payments,
  infrastructure, CI, release tooling, or a refactor across modules.
- **It breaks a convention.** Going against the repo's documented rules, or
  adding a significant dependency.
- **You are stuck.** The same failure twice after a real fix attempt, or tests
  that pass only if weakened, skipped or deleted.
- **Review cannot settle it.** The reviewer is unsure the change is right, or a
  third review round is due.
- **The repo says so.** A rule in the repo's docs requires the owner's
  go-ahead.

## Do not escalate for

Naming, internal design within the bead's scope, small library choices, test
structure, or anything easily reversed. Make the reversible choice, note it in
the PR, and move on.

## How to ask

Write for a busy lead who has not read the code today:

1. The decision needed, in one sentence.
2. Two or three options, each with its consequence.
3. Your pick and why.

No background essay, no log dumps. Link the PR or file if they need to look.

Example:

```
question: Should an empty receiver host be rejected when settings load, or only when the receiver connects?
options:
  A) Reject on load: bad settings fail fast with a field path; existing saved files with an empty host stop loading.
  B) Reject on connect: saved files keep loading; the user sees the error later.
pick: A, because settings are strict by the repo's rules and an empty host never worked.
```
