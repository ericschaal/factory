package agent

import (
	"cmp"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"

	"github.com/ericschaal/factory/internal/agentrun"
)

var sessionUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// InteractiveUsage reads only Factory's new Claude session and its investigators.
// The terminal owns stdout, so there is no stream-json result to parse.
func InteractiveUsage(session string) (agentrun.Result, error) {
	var r agentrun.Result
	if !sessionUUID.MatchString(session) {
		return r, errors.New("invalid planning session ID")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return r, err
	}
	dir := cmp.Or(os.Getenv("CLAUDE_CONFIG_DIR"), filepath.Join(home, ".claude"))
	root, err := os.OpenRoot(filepath.Join(dir, "projects"))
	if err != nil {
		return r, err
	}
	defer func() { _ = root.Close() }()
	messages := map[string]assistantMessage{}
	var errs []error
	for _, pattern := range []string{"*/" + session + ".jsonl", "*/" + session + "/subagents/*.jsonl"} {
		paths, err := fs.Glob(root.FS(), pattern)
		if err != nil {
			return r, err
		}
		for _, path := range paths {
			f, err := root.Open(path)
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
