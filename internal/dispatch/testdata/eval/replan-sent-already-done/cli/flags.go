package cli

import (
	"fmt"
	"strconv"
)

// DefaultLimit is how many rows a listing command shows without --limit.
const DefaultLimit = 20

// limit reads --limit N from args.
func limit(args []string) (int, error) {
	for i, a := range args {
		if a == "--limit" && i+1 < len(args) {
			return strconv.Atoi(args[i+1])
		}
		if len(a) > 1 && a[0] == '-' && a != "--limit" {
			return 0, fmt.Errorf("unknown flag %s", a)
		}
	}
	return DefaultLimit, nil
}
