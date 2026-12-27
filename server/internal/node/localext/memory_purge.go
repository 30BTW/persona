package localext

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// PurgeMemoryFile erases the live and recoverable copies in the scope the
// node reserved. The caller holds the memory lock through readback.
func PurgeMemoryFile(a MemoryOp, dirs []string, mergeRoot, dreamReceiptsDir string) (any, error) {
	if !memoryNameRe.MatchString(a.Name) || a.Name == memoryIndexName || a.PolicyEpoch == 0 {
		return nil, errors.New("invalid memory purge")
	}
	for _, path := range dirs {
		if err := eraseMemoryFile(filepath.Join(path, a.Name)); err != nil {
			return nil, err
		}
		if err := DropIndexLine(filepath.Join(path, memoryIndexName), a.Name); err != nil {
			return nil, err
		}
	}
	// The profile merger archives prior versions and their index files.
	// Remove the corresponding note and index reference in every run.
	if err := walkMemoryPurge(mergeRoot, func(path string, entry fs.DirEntry) error {
		switch entry.Name() {
		case a.Name:
			return eraseMemoryFile(path)
		case memoryIndexName:
			return DropIndexLine(path, a.Name)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	// Dream receipts carry before/after copies of dreaming.md and the
	// memory index. Receipts that could restore the forgotten file or
	// its index entry must be invalidated.
	if err := walkMemoryPurge(dreamReceiptsDir, func(path string, entry fs.DirEntry) error {
		if a.Name == DreamNoteName {
			return eraseMemoryFile(path)
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(content), a.Name) {
			return eraseMemoryFile(path)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "purge_id": a.PurgeID, "policy_epoch": a.PolicyEpoch, "verified": true}, nil
}

func eraseMemoryFile(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		if err != nil {
			return err
		}
		return errors.New("memory purge readback found a retained file")
	}
	return nil
}

func walkMemoryPurge(root string, visit func(string, fs.DirEntry) error) error {
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if os.IsNotExist(err) && path == root {
			return nil
		}
		if err != nil {
			return err
		}
		if entry.IsDir() || !entry.Type().IsRegular() {
			return nil
		}
		return visit(path, entry)
	})
}
