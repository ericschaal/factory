package cli

import (
	"fmt"
	"io"
)

func Summary(w io.Writer, queued, running, reserved int) {
	fmt.Fprintf(w, "Queued: %d\nRunning: %d\nReserved: %d\nTotal: %d\n",
		queued, running, reserved, queued+running)
}
