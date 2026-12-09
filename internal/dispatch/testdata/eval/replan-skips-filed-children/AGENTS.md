# runlog

A CLI that records test runs and shows them. Each command lives in `cli/`, one
file each, and has a table test in `cli/<command>_test.go`.

- Check: `go test ./...`
- Flags are parsed by hand with `cli/flags.go`; every listing command takes
  `--limit N`.
