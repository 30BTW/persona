package localext

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// MemoryTemp stages a private, synced note beside its destination for atomic publication.
func MemoryTemp(dir string, data []byte, mod time.Time) (string, error) {
	tmp, err := os.CreateTemp(dir, ".merge-*.tmp")
	if err != nil {
		return "", err
	}
	name := tmp.Name()
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(name, 0o600)
	}
	if err == nil && !mod.IsZero() {
		err = os.Chtimes(name, mod, mod)
	}
	if err != nil {
		os.Remove(name)
		return "", err
	}
	return name, nil
}

// WriteMemoryFile writes path through a temporary file beside it; a zero mod leaves the time as written.
func WriteMemoryFile(path string, data []byte, mod time.Time) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := MemoryTemp(filepath.Dir(path), data, mod)
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// CopyMemoryTree copies src's regular files to dst, keeping their times. A missing src is an empty memory. A src that
// is itself a link is followed (WalkDir does not follow its root); links inside it are not.
func CopyMemoryTree(src, dst string) error {
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	if real, err := filepath.EvalSymlinks(src); err == nil {
		src = real
	} else if !os.IsNotExist(err) {
		return err
	}
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) && path == src {
				return fs.SkipAll
			}
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil || rel == "." {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o700)
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() || strings.HasSuffix(d.Name(), ".tmp") && strings.HasPrefix(d.Name(), ".merge-") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return WriteMemoryFile(filepath.Join(dst, rel), b, info.ModTime())
	})
	return err
}
