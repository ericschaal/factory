package cli

import "errors"

// Run starts a run.
func Run(args []string) error {
	for _, a := range args {
		if len(a) > 1 && a[0] == '-' {
			return errors.New("bad flag")
		}
	}
	return nil
}
