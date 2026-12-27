package checkpointrewind

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// TempPrefix is the name prefix of a node's private checkpoint index or object directory.
func TempPrefix(kind string) string {
	return fmt.Sprintf("persona-checkpoint-%s-%d-", kind, os.Getpid())
}

// SeedIndex copies the repository index to a private temporary index so turn capture can reuse Git's stat cache
// without touching the real index.
func SeedIndex(gitDir string) (string, error) {
	f, err := os.CreateTemp(gitDir, TempPrefix("index"))
	if err != nil {
		return "", err
	}
	path := f.Name()
	src, err := os.Open(filepath.Join(gitDir, "index"))
	if errors.Is(err, os.ErrNotExist) {
		_ = f.Close()
		_ = os.Remove(path)
		return path, nil
	}
	if err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return "", err
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return "", err
	}
	_, copyErr := io.Copy(f, src)
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(path)
		return "", copyErr
	}
	if closeErr != nil {
		_ = os.Remove(path)
		return "", closeErr
	}
	// Preserve the 0600 permissions created by os.CreateTemp so the private temporary index
	// stays owner-writable even if the repository's index is read-only.
	_ = os.Chtimes(path, info.ModTime(), info.ModTime())
	return path, nil
}
