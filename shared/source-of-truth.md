# Code is the source of truth

Agents take prose as fact, but prose is never run, so it goes stale or is
wrong from the start. Behaviour and assumptions live in code; docs and
comments say only what code cannot. The repo's own rules win where they say
otherwise.

## Docs

Docs (README, `docs/`, design notes) hold intent, architecture, and decisions
with their reason, each linking to the code. Never restate what code does:
steps, fields, tables, flags, failure cases.

- **Plan**: never make "update the docs" or "docs match the change" a
  criterion. A bead that changes intent or architecture may name the doc
  line that changes.
- **Implement**: correct or delete a doc line your change makes false. Add
  doc text only for a new intent, architecture or decision, and keep it short.
- **Review**: doc text the PR adds that restates code is a `rules` change
  ("remove it; the code says this"), and so is a doc line the PR makes false.
  Never ask for docs to be added to match behaviour.

## Comments

A comment never states an assumption the code could check ("never empty
here", "the caller holds the lock", "always sorted"). Check it in code
instead: a type, validation, an assertion, a typed error or a test. Comments
explain why (intent, a decision and its reason); doc comments state a
function's contract.

- **Implement**: when you rely on an assumption, enforce it in code. Treat a
  comment that states one as unverified: check it against the code before
  relying on it, and in code you change, replace it with a check (or delete
  it if it is false).
- **Review**: a comment the PR adds or touches that states a checkable
  assumption is a `rules` change: enforce it in code, or delete it.
