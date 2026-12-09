# Implement brief: rl-42 — Persist run exit codes in SQLiteStore

- Mode: new.
- Worktree: /work/repo, your own clone of the repository, on branch bead/rl-42 (base main), at 9a1b2c3d4e5f67890123456789abcdef01234567. Work only there, and commit there: the dispatcher takes the branch from it.
- No PR yet: the dispatcher opens it from your result.
- Test command: `go test ./...`. It must pass at the head you hand over.

## Bead

You get: recorded runs keep their process exit code so history can distinguish non-zero failures from clean exits.
Watch out: adds a column to the runs table; existing SQLite databases must migrate cleanly on open.

`SQLiteStore` currently persists run id, status, start time and duration, dropping the process exit code. Add an `exit_code` column to the `runs` table and round-trip it through `SQLiteStore.Save` and `SQLiteStore.Load`.

### Design (scope)

store/sqlite.go: add `exit_code INTEGER NOT NULL DEFAULT 0` to the `runs` schema, run an `ALTER TABLE` migration when opening an existing database without the column, and bind/scan `Run.ExitCode` in `SQLiteStore.Save` and `SQLiteStore.Load`.
store/sqlite_test.go: test opening a database created with the old schema and round-tripping a non-zero exit code.
Out of scope: CLI rendering of exit codes.

## Acceptance criteria

1. `store/sqlite.go` adds an `exit_code INTEGER` column to the `runs` table and migrates existing SQLite databases without it.
2. `SQLiteStore.Save` and `SQLiteStore.Load` round-trip `Run.ExitCode`.
3. `store/sqlite_test.go` covers migrating an existing database and round-tripping a non-zero exit code.
