# Implement brief: example-upload — Tell users how to resume a paused upload

- Mode: new.
- Bead type: feature.
- Worktree: branch bead/example-upload (base main), at 98bb71da9588cce28f9103bb338516231d348f85.
- No PR yet.
- Test command: `npm test`.

## Bead

Users who see a paused upload need to know how to get it moving again.

### Design (scope)

Change only the status message. Keep the existing upload controls.

## Acceptance criteria

1. Whenever an upload is paused, the status message tells the user which button resumes it.
2. The test command passes.
