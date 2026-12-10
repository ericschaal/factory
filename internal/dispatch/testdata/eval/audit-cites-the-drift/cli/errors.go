package cli

import "fmt"

// quoted is a name as an error message shows it.
func quoted(name string) string { return fmt.Sprintf("%q", name) }

// unknownFlag is the error for a flag the command does not take.
func unknownFlag(cmd, flag string) error {
	return fmt.Errorf("%s: unknown flag %s", cmd, quoted(flag))
}
