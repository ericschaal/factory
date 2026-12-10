package cli

import (
	"fmt"
	"strconv"
	"strings"
)

// DefaultLimit is how many rows a listing command shows without --limit.
const DefaultLimit = 20

// limit reads --limit N from args.
func limit(args []string) (int, error) {
	n := DefaultLimit
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--limit":
			if i+1 < len(args) {
				i++
				value, err := strconv.Atoi(args[i])
				if err != nil {
					return 0, err
				}
				n = value
			}
		case strings.HasPrefix(a, "-"):
			return 0, fmt.Errorf("unknown flag %s", a)
		}
	}
	return n, nil
}
