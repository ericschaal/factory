package events

import (
	"bytes"
	"io"
	"os"
)

// ReadFrom returns the events in the whole lines of path after byte offset
// off, and the offset just past the last of them. A trailing partial line is
// left for the next call, so a follower never decodes half an event. A
// missing file has no events and keeps off.
func ReadFrom(path string, off int64) ([]Event, int64, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, off, nil
	}
	if err != nil {
		return nil, off, err
	}
	defer f.Close()
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return nil, off, err
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return nil, off, err
	}
	i := bytes.LastIndexByte(b, '\n')
	if i < 0 {
		return nil, off, nil
	}
	return Decode(b[:i+1]), off + int64(i+1), nil
}
