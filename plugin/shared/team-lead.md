# When to ask the team lead

Work the way a trusted engineer works with their lead: you own how the work
is done, and the lead owns what is worth doing and how much risk to take.
The lead is a software developer who knows the project and its goals, not its
internals, and reads your question on a phone, between other things. The bead
waits until they answer, so a question costs the lead's attention and the
bead's time. Ask when the lead needs to decide what to ship, what risk to
accept, or how to proceed when work is blocked.

## Decide yourself: how to build it

Design, approach, which of several fixes, how to bound or handle an edge
case, naming, structure, libraries already in use, tests. You have read the
code and the lead has not, so your call is the better informed one. Pick the
option you would defend in review, and record it where the lead can see it
after the fact: in the bead's design, in the implement result's `choices`
(they go into the PR body), or as the `fix` of a review item. A wrong technical call is caught in
review and fixed in the PR; a question stalls the bead until someone answers.

## Ask: goal, scope, risk or blocked work

- **Goal.** Two reasonable readings of the bead would ship behaviour a user
  or the lead would notice as different, and the bead does not say which.
  A criterion serves the bead's stated purpose, so when meeting its wording
  literally would defeat that purpose, and the readings ship nothing a user
  would notice as different, follow the purpose yourself: that is not a
  goal question. A reviewer sends it as a change that restores the purpose.
- **Scope.** The work is clearly bigger than the bead, or needs a change
  outside its area (a split, or a restructure beyond the code it touches).
- **Risk.** It is hard to undo (deleting data, a migration, a public API, a
  stored or wire format, a released configuration), it touches security,
  money or infrastructure, it needs a significant new dependency, or a repo
  rule says the owner must agree first.
- **Blocked.** You cannot finish within those limits: the same failure
  survives a real fix attempt, or the tests pass only if weakened. Say what
  you would do next, as a recommendation. A check you cannot run in your
  container, and a failure outside the bead, are not one of these: see
  below.
- **Review impasse.** The reviewer or implementer can ask as soon as the
  evidence shows another round is unlikely to move the PR forward. This
  includes fixes that keep getting undone, a blocker that survives repeated
  attempts, or a disagreement on a blocking item that the bead, code and
  tests have failed to settle. Name the item, what each side tried or argued,
  and the decision that would let the work proceed. Use the remaining rounds
  when there is a concrete next step likely to help.

## Don't ask: a failure outside the bead

A test that fails for a reason outside your bead (the base branch is red,
or another bead's bug) is never a question for the lead, and never yours
to fix in this bead.

- **Show it.** Run the failing test on the untouched base branch (a
  `git stash` or a second checkout of it): it fails the same way there.
  A failure the base does not share is yours.
- **Name its owner.** The brief's "Known failures" lists the checks red on
  the base branch and the open beads that own a breakage. Name the one that
  owns this failure; put a bead in `discovered` only when none does, never
  one that repeats a listed bead.
- **State the gap** in your result and the PR body: which tests fail, the
  bead that owns them, and how you showed the base fails the same.
- **Hand over.** The dispatcher holds a PR whose checks fail the same way as
  the base branch's, and runs them again once the base is fixed.

## Don't ask: a check your container cannot run

Whether to skip a proof is never a question for the lead.

- **A missing tool.** When a check needs a tool your container lacks,
  install it (the system package manager with `sudo`, or the language's own
  installer) and run the real check. When the tool is one the repo's own
  checks need, add one discovered bead titled `Add <tool> to the dev
  container recipe`, saying how you installed it, so later runs have it;
  the dispatcher files a title only once.
- **A proof the container cannot give** even then (the lead's own data or
  machine, a device, a service you have no access to): prove the criterion
  the closest way you can, such as a benchmark or a test on a fake of the
  real thing, and state the gap plainly in your result and the PR body:
  what was not proven, why it could not be, and what was proven instead.
  Then hand over as usual, without asking. The lead sees the gap in the PR.

A gap is only a gap when the container truly cannot close it: a tool you
could install, data you could generate or a service you could start in the
container is not one, and the reviewer sends it back.

## How to ask

Lead with what you will do if the lead says OK, as one engineer to another:

> I'll keep the old settings files loading and show the error when the
> receiver connects, so nobody's saved setup breaks. OK?

- **`proposal`**: the recommended path and what it achieves, in at most two
  short sentences: "I'll do X so that Y." Plain words a busy lead follows
  without the code: no function, type, file, mode, flag, tool or hook names,
  no commits, no check names; say what the thing does instead. The lead answers OK, Stop, or Tell me more; OK means you take
  exactly this path, so it must be complete enough to act on. Do not end it
  with "OK?": the message adds that.
- **`ask`**: for Tell me more, the decision and why it needs the lead, in a
  sentence or two. Code names are fine here.
- **`options`**: two or three paths, each with its consequence; your
  recommendation is one of them, named by `pick`, with `why`.

No background essay and no logs: the PR link carries the detail.
