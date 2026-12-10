package cli

import (
	"encoding/json"
	"fmt"
	"io"
)

// printRow prints one row in the format f asks for.
func printRow(w io.Writer, f Flags, row map[string]string) error {
	if f.Format == "json" {
		return json.NewEncoder(w).Encode(row)
	}
	_, err := fmt.Fprintln(w, row["id"], row["title"])
	return err
}

// printJSON printed a row as JSON when --json was set. Every caller now
// goes through printRow.
func printJSON(w io.Writer, row map[string]string) error {
	return json.NewEncoder(w).Encode(row)
}
