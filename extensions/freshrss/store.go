package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/pluginkit"
)

const (
	maxRequestIDBytes   = 128
	maxReceiptEntries   = 256
	maxReceiptStoreSize = 2 << 20
)

// validRequestID bounds the id that names a write receipt. The same id is the
// in-memory map key and the persisted JSON object key, so it must be nonempty,
// valid UTF-8 and short enough to survive the on-disk length validation.
func validRequestID(id string) error {
	if len(id) == 0 || len(id) > maxRequestIDBytes || strings.TrimSpace(id) == "" || !utf8.ValidString(id) {
		return errors.New("actions.do needs a nonempty request_id of at most 128 characters")
	}
	return nil
}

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
	// writeFn overrides the file writer so tests can inject a deterministic
	// persistence failure without chmod tricks.
	writeFn func(path string, data []byte) error
}

func newWriteStore(path string) *writeStore {
	return &writeStore{path: path, entries: map[string]writeReceipt{}}
}

func ensureRealDir(dir string) error {
	info, err := os.Lstat(dir)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errors.New("FreshRSS data directory must be a real directory")
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err = os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errors.New("FreshRSS data directory must be a real directory")
	}
	return nil
}

func openWriteStore(dir string) (*writeStore, error) {
	if dir == "" {
		return newWriteStore(""), nil
	}
	if err := ensureRealDir(dir); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "write-receipts.json")
	s := newWriteStore(path)
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil, errors.New("FreshRSS write receipts path must be a regular file")
		}
		if info.Size() > maxReceiptStoreSize {
			return nil, errors.New("FreshRSS write receipts are invalid")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if len(data) > maxReceiptStoreSize || checkStrictJSONObject(data, maxReceiptStoreSize, false) != nil {
		return nil, errors.New("FreshRSS write receipts are invalid")
	}
	if err := json.Unmarshal(data, &s.entries); err != nil || s.entries == nil || len(s.entries) > maxReceiptEntries {
		return nil, errors.New("FreshRSS write receipts are invalid")
	}
	for id, r := range s.entries {
		if err := validRequestID(id); err != nil || r.Status != "pending" && r.Status != "done" {
			return nil, errors.New("invalid write receipt")
		}
	}
	return s, nil
}

func (s *writeStore) commit(id, key string, fn func() (string, error)) (text string, err error) {
	if err := validRequestID(id); err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	defer func() {
		if r := recover(); r != nil {
			// A panic in the remote write leaves the persisted receipt pending;
			// contain it so the process survives and the lock is released.
			text = ""
			err = fmt.Errorf("FreshRSS change outcome is unknown; inspect it before retrying: %v", r)
		}
	}()
	if old, ok := s.entries[id]; ok {
		if old.Key != key {
			return "", errors.New("request_id was already used for different FreshRSS parameters")
		}
		if old.Status == "done" {
			return old.Text, nil
		}
		return "", errors.New("the previous FreshRSS change has an unknown outcome; inspect it before retrying")
	}
	if len(s.entries) >= maxReceiptEntries {
		return "", errors.New("FreshRSS write receipt history is full; preserve it before more changes")
	}
	pending := writeReceipt{Key: key, Status: "pending", StartedAt: time.Now().UTC()}
	s.entries[id] = pending
	if err := s.write(); err != nil {
		delete(s.entries, id)
		return "", err
	}
	text, err = fn()
	if err != nil {
		return "", fmt.Errorf("FreshRSS change outcome is unknown; inspect it before retrying: %w", err)
	}
	s.entries[id] = writeReceipt{Key: pending.Key, Status: "done", StartedAt: pending.StartedAt, Text: text}
	if err := s.write(); err != nil {
		// Roll memory back to the persisted pending receipt so memory stays
		// aligned with disk and a same-process retry fails closed instead of
		// replaying a success whose durable receipt was never saved.
		s.entries[id] = pending
		return "", fmt.Errorf("the FreshRSS change may have completed; inspect it before retrying: %w", err)
	}
	return text, nil
}

func (s *writeStore) write() error {
	if s.path == "" && s.writeFn == nil {
		return nil
	}
	if s.path != "" {
		if info, err := os.Lstat(s.path); err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
				return errors.New("FreshRSS write receipts path must be a regular file")
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	data, err := json.Marshal(s.entries)
	if err != nil {
		return err
	}
	if len(data) > maxReceiptStoreSize {
		return errors.New("FreshRSS write receipts exceed the size limit")
	}
	if s.writeFn != nil {
		return s.writeFn(s.path, data)
	}
	return pluginkit.WriteFileAtomic(s.path, data, 0o600)
}
