package kb

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// HasRecordings reports whether the knowledge base at dir holds a recording. The manager asks before it opens the
// knowledge base, so this takes the directory, creates nothing, reads names only and stops at the first recording.
// A dir of "" is a manager without a knowledge base; a directory that does not exist yet holds none.
func HasRecordings(dir string) (bool, error) {
	if dir == "" {
		return false, nil
	}
	f, err := os.Open(filepath.Join(dir, KindRecording))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	for {
		entries, err := f.ReadDir(64)
		for _, e := range entries {
			if _, ok := RecordingID(e.Name()); ok && e.IsDir() {
				return true, nil
			}
		}
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
}
