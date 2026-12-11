package events

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
)

type oversizedRecords struct {
	path  string
	first int64
	count int
}

func (e *oversizedRecords) Error() string {
	return fmt.Sprintf("%s: skipped %d oversized event records, first at byte %d (limit %d bytes)", e.path, e.count, e.first, maxRecordBytes)
}

// Read returns complete events in path. If it skips oversized records, it
// returns the readable events alongside a warning. A missing file is empty.
func Read(path string) ([]Event, error) {
	evs, _, err := readFrom(path, 0, nil, nil)
	return evs, err
}

// ReadBead returns the complete events for id. It skips unrelated lines
// before decoding them and reports oversized records as Read does.
func ReadBead(path, id string) ([]Event, error) {
	key := []byte(id)
	evs, _, err := readFrom(path, 0, func(line []byte) bool { return bytes.Contains(line, key) }, func(e Event) bool { return e.Bead == id })
	return evs, err
}

// Read reads the journal and reports skipped records as an operational warning.
func (l *Log) Read() ([]Event, error) {
	evs, err := Read(l.path)
	return evs, l.warnOversized(err)
}

// ReadBead is Read filtered to events for id.
func (l *Log) ReadBead(id string) ([]Event, error) {
	evs, err := ReadBead(l.path, id)
	return evs, l.warnOversized(err)
}

func (l *Log) warnOversized(err error) error {
	if _, ok := errors.AsType[*oversizedRecords](err); ok {
		l.oversized.Do(func() { slog.Warn("recover event journal", "repo", l.repo, "error", err) })
		return nil
	}
	return err
}

// ReadFrom returns complete events after off and the offset just past the last
// complete line, including any oversized rows skipped with a warning. A
// trailing partial line is left for the next call. A missing file keeps off.
func ReadFrom(path string, off int64) ([]Event, int64, error) {
	return readFrom(path, off, nil, nil)
}

func readFrom(path string, off int64, scan func([]byte) bool, keep func(Event) bool) ([]Event, int64, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, off, nil
	}
	if err != nil {
		return nil, off, err
	}
	defer f.Close()
	if off != 0 {
		if _, err := f.Seek(off, io.SeekStart); err != nil {
			return nil, off, err
		}
	}
	return readRecords(f, path, off, scan, keep)
}

func readRecords(in io.Reader, path string, off int64, scan func([]byte) bool, keep func(Event) bool) ([]Event, int64, error) {
	r := bufio.NewReaderSize(in, 64<<10)
	skipped := oversizedRecords{path: path}
	var out []Event
	for {
		line, size, err := readRecord(r)
		switch {
		case errors.Is(err, io.EOF):
			if skipped.count > 0 {
				return out, off, &skipped
			}
			return out, off, nil
		case err != nil:
			return out, off, fmt.Errorf("read %s at byte %d: %w", path, off, err)
		case size > maxRecordBytes:
			if skipped.count == 0 {
				skipped.first = off
			}
			skipped.count++
		case scan == nil || scan(line):
			var e Event
			if json.Unmarshal(line, &e) == nil && (keep == nil || keep(e)) {
				out = append(out, e)
			}
		}
		off += size
	}
}

// readRecord discards an oversized line in bounded chunks and counts the
// bytes consumed so the caller can continue at the next record.
func readRecord(r *bufio.Reader) ([]byte, int64, error) {
	part, err := r.ReadSlice('\n')
	size := int64(len(part))
	if !errors.Is(err, bufio.ErrBufferFull) {
		return part, size, err
	}
	line := bytes.Clone(part)
	for errors.Is(err, bufio.ErrBufferFull) {
		part, err = r.ReadSlice('\n')
		size += int64(len(part))
		if size > maxRecordBytes {
			line = nil
		} else {
			line = append(line, part...)
		}
	}
	return line, size, err
}
