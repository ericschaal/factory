package cli

import (
	"fmt"
	"io"
)

func Status(w io.Writer, jobs map[string]string) {
	for name, state := range jobs {
		fmt.Fprintf(w, "%s: %s\n", name, state)
	}
}
