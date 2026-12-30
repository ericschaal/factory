package agent

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"

	"github.com/ericschaal/factory/internal/agentrun"
)

// InteractiveUsage reads a live session's token usage from its transcripts,
// the files EndSession wrote: the terminal owns stdout, so there is no
// stream-json result to parse. A file that is missing counts for nothing.
func InteractiveUsage(transcripts ...string) (agentrun.Result, error) {
	var r agentrun.Result
	messages := map[string]assistantMessage{}
	var errs []error
	for _, path := range transcripts {
		f, err := os.Open(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		err = scanLog(f, func(line []byte) {
			var entry struct {
				Type    string            `json:"type"`
				Message *assistantMessage `json:"message"`
			}
			if json.Unmarshal(line, &entry) != nil || entry.Type != "assistant" {
				return
			}
			if m := entry.Message; m != nil && m.ID != "" {
				messages[m.ID] = *m
			}
		})
		f.Close()
		if err != nil {
			errs = append(errs, err)
		}
	}
	for _, m := range messages {
		u := m.tokens()
		if u.Tokens() > 0 {
			u.NoPrice = true
			r.Record(m.Model, u)
		}
	}
	return r, errors.Join(errs...)
}
