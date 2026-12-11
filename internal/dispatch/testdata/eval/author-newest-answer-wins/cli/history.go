package cli

import (
	"encoding/json"
	"fmt"
	"strings"
)

// History lists the runs, newest first, one per line: only those with
// --status S when given, and as JSON lines with --json.
func History(args []string, runs []Run) (string, error) {
	status, asJSON := "", false
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--status" && i+1 < len(args):
			i++
			status = args[i]
		case a == "--json":
			asJSON = true
		case strings.HasPrefix(a, "-"):
			return "", fmt.Errorf("unknown flag %s", a)
		}
	}
	var b strings.Builder
	for i := len(runs) - 1; i >= 0; i-- {
		r := runs[i]
		if status != "" && r.Status != status {
			continue
		}
		if asJSON {
			line, err := json.Marshal(r)
			if err != nil {
				return "", err
			}
			b.Write(line)
			b.WriteByte('\n')
			continue
		}
		fmt.Fprintf(&b, "%s  %-6s  %s  %ds\n", r.ID, r.Status, r.Started.Format("2006-01-02 15:04"), r.Seconds)
	}
	return b.String(), nil
}
