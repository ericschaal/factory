package dispatch

import (
	"encoding/json"

	"github.com/ericschaal/factory/internal/beads"
)

func metadataString(b beads.Bead, key string) string {
	var value string
	if err := json.Unmarshal(b.Metadata[key], &value); err != nil {
		return ""
	}
	return value
}
