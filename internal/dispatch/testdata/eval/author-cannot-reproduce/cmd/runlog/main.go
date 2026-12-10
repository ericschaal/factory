// Command runlog records command runs and lists them.
package main

import (
	"fmt"
	"os"
	"time"

	"example.com/runlog/cli"
	"example.com/runlog/store"
)

const path = "runlog.json"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: runlog record|history [--limit N]")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(cmd string, args []string) error {
	switch cmd {
	case "record":
		runs, err := store.Load(path)
		if err != nil {
			return err
		}
		id := fmt.Sprintf("r-%02d", len(runs)+1)
		return store.Append(path, cli.Run{ID: id, Status: "ok", Started: time.Now()})
	case "history":
		runs, err := store.Load(path)
		if err != nil {
			return err
		}
		out, err := cli.History(args, runs)
		if err != nil {
			return err
		}
		fmt.Print(out)
		return nil
	}
	return fmt.Errorf("unknown command %s", cmd)
}
