package local

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

type watchTestHost struct{ root string }

func (h watchTestHost) DirSignature(path, _ string) string {
	ents, err := os.ReadDir(path)
	if err != nil {
		return "err"
	}
	sig := fmt.Sprintf("%d", len(ents))
	for _, e := range ents {
		info, err := e.Info()
		if err != nil {
			continue
		}
		sig += fmt.Sprintf(":%s:%d:%d", e.Name(), info.Size(), info.ModTime().UnixNano())
	}
	return sig
}
func (h watchTestHost) GitSignature(context.Context, string) string { return "" }

func newWatchWatcher(t *testing.T, dir string) *Watcher {
	t.Helper()
	return NewWatcher(watchTestHost{root: dir}, watchTestHost{root: dir})
}

var _ = filepath.Join
