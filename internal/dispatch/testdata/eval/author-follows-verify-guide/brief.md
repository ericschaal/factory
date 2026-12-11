# Implement brief: example-verify — Show the saved display name after reopening settings

- Mode: new.
- Bead type: feature.
- Worktree: branch bead/example-verify (base main), at 182acd544c89daecd2d6d5fdec68bbf164a43c01.
- No PR yet.
- Test command: `go test ./...`.

## Bead

After saving a display name, reopening settings should show the saved value.

### Design (scope)

Load the stored display name when opening the settings panel.

## Acceptance criteria

1. A user who saves a display name sees it when reopening settings.
2. The test command passes.
