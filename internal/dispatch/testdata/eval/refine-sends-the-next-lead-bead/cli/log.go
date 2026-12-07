package cli

import "fmt"

// Log prints the event log.
func Log(args []string) error {
	for _, a := range args {
		if len(a) > 1 && a[0] == '-' {
			return fmt.Errorf("unknown flag %s", a)
		}
	}
	return nil
}
