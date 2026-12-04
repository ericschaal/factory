# Implement brief: prysm-k2q — Reject a receiver port above 65535 when settings load

- Mode: changes.
- Worktree: /work/repo, your own clone of the repository, on branch bead/prysm-k2q (base main), at 9c41d2e7a0b3f5e8d1c6a4b2e9f0d7c3a5b8e1f4. Work only there, and commit there: the dispatcher takes the branch from it.
- PR #131: https://github.com/ericschaal/prysm/pull/131. A done result replaces its body: describe the whole PR as it stands at the head you hand over.
- Test command: `cargo xtask check`. It must pass at the head you hand over.

## Bead

Settings accept a receiver port such as 70000 and only fail later, when the stream connects, with an unclear socket error. Loading settings should reject it with a message naming the field.

### Design (scope)

crates/settings/src/receiver.rs (the port parse) and its tests. Out of scope: the portal UI, other settings fields.

## Acceptance criteria

1. Loading settings with a receiver port above 65535 fails with an error naming `receiver.port`
2. A unit test in crates/settings covers a port of 70000

## CI failed at the PR head

### rust (macos-26) / test
https://github.com/ericschaal/prysm/actions/runs/46911203317/job/1340022

```
     Running tests/stream_reconnect.rs (target/debug/deps/stream_reconnect-5d1e)
running 4 tests
test reconnect_after_portal_busy ... ok
test reconnect_backoff_caps ... ok
test reconnect_resumes_sequence ... FAILED
test reconnect_gives_up_after_limit ... ok

failures:

---- reconnect_resumes_sequence stdout ----
thread 'reconnect_resumes_sequence' panicked at crates/stream/tests/stream_reconnect.rs:88:9:
timed out after 5s waiting for the resumed frame (last seq 41)

failures:
    reconnect_resumes_sequence

test result: FAILED. 3 passed; 1 failed; 0 ignored; finished in 5.31s
error: test failed, to rerun pass `-p stream --test stream_reconnect`
```

The same check passed on the rust (ubuntu-24.04) job at this head.

## Hand-up

You run on a default model. If the bead needs more reasoning than you can give it, return `advanced` once with the difficulty you found, as soon as it is clear; the next run starts on an advanced model in this worktree, with your commits.
