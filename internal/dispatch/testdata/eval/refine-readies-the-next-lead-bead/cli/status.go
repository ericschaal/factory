package cli

import "errors"

// Status prints what is running.
func Status(args []string) error {
	for _, a := range args {
		if len(a) > 1 && a[0] == '-' {
			return errors.New("bad flag")
		}
	}
	return nil
}
