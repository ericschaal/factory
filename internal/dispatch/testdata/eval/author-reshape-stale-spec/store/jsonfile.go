package store

import (
	"encoding/json"
	"os"
	"strings"
	"time"
)

// Run is one recorded command run.
type Run struct {
	ID      string    `json:"id"`
	Status  string    `json:"status"`
	Started time.Time `json:"started"`
	Seconds int       `json:"seconds"`
}

// JSONStore persists runs as JSON lines in a single file.
type JSONStore struct {
	Path string
}

// Save appends r to the store file.
func (s *JSONStore) Save(r Run) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(s.Path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(b, '\n'))
	return err
}

// Load reads every recorded run from the store file.
func (s *JSONStore) Load() ([]Run, error) {
	b, err := os.ReadFile(s.Path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Run
	for _, ln := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(ln) == "" {
			continue
		}
		var r Run
		if err := json.Unmarshal([]byte(ln), &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}
