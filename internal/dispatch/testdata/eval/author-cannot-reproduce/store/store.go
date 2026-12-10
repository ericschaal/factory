// Package store keeps recorded runs in a JSON file, oldest first.
package store

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"

	"example.com/runlog/cli"
)

// Load reads every recorded run from path, oldest first. A missing file
// holds no runs.
func Load(path string) ([]cli.Run, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var runs []cli.Run
	return runs, json.Unmarshal(b, &runs)
}

// Append adds r after the runs already in path.
func Append(path string, r cli.Run) error {
	runs, err := Load(path)
	if err != nil {
		return err
	}
	b, err := json.Marshal(append(runs, r))
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}
