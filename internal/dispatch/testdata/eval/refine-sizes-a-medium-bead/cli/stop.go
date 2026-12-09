package cli

import "errors"

// Stop stops a run.
func Stop(args []string) error {
	for _, a := range args {
		if len(a) > 1 && a[0] == '-' {
			return errors.New("bad flag")
		}
	}
	return nil
}
