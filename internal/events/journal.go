package events

import (
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/ericschaal/factory/internal/filelock"
)

const maxRecordBytes = 1 << 20 // includes the newline

func appendRecord(path string, record []byte) (err error) {
	if len(record) >= maxRecordBytes {
		return fmt.Errorf("event record is %d bytes, exceeds journal limit of %d bytes", len(record)+1, maxRecordBytes)
	}
	lock, err := filelock.Lock(path + ".lock")
	if err != nil {
		return fmt.Errorf("lock event journal: %w", err)
	}
	defer lock.Close()

	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()

	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() > 0 {
		var last [1]byte
		if _, err := f.ReadAt(last[:], st.Size()-1); err != nil {
			return err
		}
		if last[0] != '\n' {
			// Invalidate the interrupted row in place so followers can keep
			// their offsets and the next record starts on its own line.
			if _, err := f.WriteString(" [incomplete event]\n"); err != nil {
				return err
			}
			slog.Warn("discard incomplete journal record", "path", path)
		}
	}
	_, err = f.Write(append(record, '\n'))
	return err
}
