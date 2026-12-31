package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit"
)

const (
	maxWriteReceipts     = 256
	maxWriteReceiptBytes = 2 << 20
)

type writeReceipt struct {
	Key       string    `json:"key"`
	Status    string    `json:"status"`
	StartedAt time.Time `json:"started_at"`
	Text      string    `json:"text,omitempty"`
}

type writeStore struct {
	mu      sync.Mutex
	path    string
	entries map[string]writeReceipt
}

func newWriteStore(path string) *writeStore {
	return &writeStore{path: path, entries: map[string]writeReceipt{}}
}

func writeStorePath(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	return filepath.Join(filepath.Clean(dir), "write-receipts.json")
}

func openWriteStore(dir string) (*writeStore, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return newWriteStore(""), nil
	}
	dir = filepath.Clean(dir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	s := newWriteStore(filepath.Join(dir, "write-receipts.json"))
	linfo, err := os.Lstat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("Graft write receipts path must not be a symlink")
	}
	if !linfo.Mode().IsRegular() {
		return nil, errors.New("Graft write receipts path must be a regular file")
	}
	if linfo.Size() > maxWriteReceiptBytes {
		return nil, errors.New("Graft write receipts are invalid")
	}
	f, err := os.Open(s.path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	finfo, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !finfo.Mode().IsRegular() || !os.SameFile(linfo, finfo) {
		return nil, errors.New("Graft write receipts path changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxWriteReceiptBytes+1))
	if err != nil {
		return nil, err
	}
	trimmed := trimJSONSpace(data)
	if len(data) > maxWriteReceiptBytes || len(trimmed) == 0 || trimmed[0] != '{' ||
		decodeSingleJSON(data, &s.entries) != nil || s.entries == nil {
		return nil, errors.New("Graft write receipts are invalid")
	}
	if len(s.entries) > maxWriteReceipts {
		return nil, errors.New("Graft write receipts exceed limit")
	}
	for id, r := range s.entries {
		if len(id) == 0 || len(id) > 128 || strings.TrimSpace(id) == "" ||
			strings.TrimSpace(r.Key) == "" || (r.Status != "pending" && r.Status != "done") {
			return nil, errors.New("invalid write receipt")
		}
	}
	return s, nil
}

func isDefinitiveRejection(err error) bool {
	return errors.Is(err, errReadOnly) ||
		errors.Is(err, errForbidden) ||
		errors.Is(err, errToken) ||
		errors.Is(err, errNotFound) ||
		errors.Is(err, errRejected)
}

func (s *writeStore) commit(id, key string, fn func() (string, error)) (string, error) {
	if len(id) == 0 || len(id) > 128 || strings.TrimSpace(id) == "" {
		return "", errors.New("invalid request_id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.entries[id]; ok {
		if old.Key != key {
			return "", errors.New("request_id was already used for different Graft parameters")
		}
		if old.Status == "done" {
			return old.Text, nil
		}
		return "", errors.New("the previous Graft change has an unknown outcome; inspect it before retrying")
	}
	if len(s.entries) >= maxWriteReceipts {
		return "", errors.New("Graft write receipt history is full; preserve it before more changes")
	}
	s.entries[id] = writeReceipt{Key: key, Status: "pending", StartedAt: time.Now().UTC()}
	if err := s.write(); err != nil {
		delete(s.entries, id)
		return "", err
	}
	text, err := fn()
	if err != nil {
		if isDefinitiveRejection(err) {
			prev := s.entries[id]
			delete(s.entries, id)
			if werr := s.write(); werr != nil {
				s.entries[id] = prev
				return "", fmt.Errorf("Graft rejected the operation (%w), and receipt cleanup failed: %v", err, werr)
			}
			return "", err
		}
		return "", fmt.Errorf("Graft change outcome is unknown; inspect it before retrying: %w", err)
	}
	s.entries[id] = writeReceipt{Key: key, Status: "done", StartedAt: time.Now().UTC(), Text: text}
	if err := s.write(); err != nil {
		return "", fmt.Errorf("the Graft change may have completed; inspect it before retrying: %w", err)
	}
	return text, nil
}

func (s *writeStore) write() error {
	if s.path == "" {
		return nil
	}
	if info, err := os.Lstat(s.path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return errors.New("Graft write receipts path must not be a symlink")
	}
	data, err := json.Marshal(s.entries)
	if err != nil {
		return err
	}
	return pluginkit.WriteFileAtomic(s.path, data, 0o600)
}
