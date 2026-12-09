package cli

import (
	"encoding/json"
	"strings"
)

// Export writes the latest runs as JSON, one object per line, oldest first.
func Export(args []string, runs []Run) (string, error) {
	n, err := limit(args)
	if err != nil {
		return "", err
	}
	if len(runs) > n {
		runs = runs[len(runs)-n:]
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	for _, r := range runs {
		if err := enc.Encode(r); err != nil {
			return "", err
		}
	}
	return b.String(), nil
}
