package cli

import "fmt"

// Status says how many of the latest runs passed.
func Status(args []string, runs []Run) (string, error) {
	n, err := limit(args)
	if err != nil {
		return "", err
	}
	if len(runs) > n {
		runs = runs[len(runs)-n:]
	}
	passed := 0
	for _, r := range runs {
		if r.Status == "passed" {
			passed++
		}
	}
	return fmt.Sprintf("%d of the last %d runs passed\n", passed, len(runs)), nil
}
