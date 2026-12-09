package cli

import (
	"fmt"
	"strings"
)

// History lists the latest runs, newest first, one per line.
func History(args []string, runs []Run) (string, error) {
	n, err := limit(args)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for i := len(runs) - 1; i >= 0 && len(runs)-i <= n; i-- {
		r := runs[i]
		fmt.Fprintf(&b, "%s  %-6s  %s  %ds\n", r.ID, r.Status, r.Started.Format("2006-01-02 15:04"), r.Seconds)
	}
	return b.String(), nil
}
