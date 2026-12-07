package cli

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
)

// LoadRuns reads the live runs from dir/runs.jsonl. Runs of archived
// projects are not there: `runlog archive` moves them into
// dir/archive/<project>.tar.gz, which nothing reads back yet.
func LoadRuns(dir string) ([]Run, error) {
	f, err := os.Open(filepath.Join(dir, "runs.jsonl"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Run
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var r Run
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, sc.Err()
}
