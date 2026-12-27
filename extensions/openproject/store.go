package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/pluginkit"
)

const (
	maxReceipts       = 256
	maxReceiptFile    = 2 << 20
	maxRequestIDBytes = 128
)

var (
	errInvalidRequestID = errors.New("actions.do needs a nonempty request_id of at most 128 characters")
	errReceiptMismatch  = errors.New("request_id was already used for different OpenProject parameters")
	errUnknownOutcome   = errors.New("the previous OpenProject change has an unknown outcome; inspect it before retrying")
	errReceiptsFull     = errors.New("OpenProject write receipt history is full; preserve it before more changes")
	errReceiptsInvalid  = errors.New("OpenProject write receipts are invalid")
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
	// writeFn is a test seam for deterministic disk failures; production uses
	// the shared atomic writer.
	writeFn func(path string, data []byte) error
}

func newWriteStore(path string) *writeStore {
	return &writeStore{path: path, entries: map[string]writeReceipt{}}
}

// validRequestID rejects empty, overlong, non-UTF-8 and control/bidi-bearing
// request IDs. The ID is also used as a map key and persisted in the receipt
// file, so it must stay a simple identifier.
func validRequestID(id string) error {
	if id == "" || len(id) > maxRequestIDBytes || strings.TrimSpace(id) == "" || !utf8.ValidString(id) {
		return errInvalidRequestID
	}
	for _, r := range id {
		if unicode.IsControl(r) || isBiDiControl(r) {
			return errInvalidRequestID
		}
	}
	return nil
}

func openWriteStore(dir string) (*writeStore, error) {
	if dir == "" {
		return newWriteStore(""), nil
	}
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return nil, errors.New("OpenProject data directory must be a real directory")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(dir); err != nil {
		return nil, err
	} else if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, errors.New("OpenProject data directory must be a real directory")
	}
	path, err := pluginkit.JoinUnder(dir, "write-receipts.json")
	if err != nil {
		return nil, errors.New("OpenProject write receipts path is invalid")
	}
	s := newWriteStore(path)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, errors.New("OpenProject write receipts path must be a regular file")
	}
	if info.Size() > maxReceiptFile {
		return nil, errReceiptsInvalid
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(data) > maxReceiptFile || checkStrictJSONObject(data, maxReceiptFile, false) != nil ||
		json.Unmarshal(data, &s.entries) != nil || s.entries == nil || len(s.entries) > maxReceipts {
		return nil, errReceiptsInvalid
	}
	for id, r := range s.entries {
		if validRequestID(id) != nil || r.Key == "" || (r.Status != "pending" && r.Status != "done") {
			return nil, errors.New("invalid write receipt")
		}
	}
	return s, nil
}

// commit runs fn once per request_id and persists the receipt before and
// after the external write. The global lock is held across the network call
// so concurrent calls for any id cannot duplicate a write. A context
// canceled before the receipt is created fails fast without leaving a
// pending record; a failure after the external write is intentionally
// "unknown outcome" and keeps the pending receipt. If persisting the done
// state fails, memory is rolled back to the pending state so it never diverges
// from the on-disk receipt.
func (s *writeStore) commit(ctx context.Context, id, key string, fn func() (string, error)) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validRequestID(id); err != nil {
		return "", err
	}
	if key == "" {
		return "", errors.New("write receipt key must be nonempty")
	}
	if fn == nil {
		return "", errors.New("write operation is missing")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries == nil {
		s.entries = map[string]writeReceipt{}
	}
	if old, ok := s.entries[id]; ok {
		if old.Key != key {
			return "", errReceiptMismatch
		}
		if old.Status == "done" {
			return old.Text, nil
		}
		return "", errUnknownOutcome
	}
	if len(s.entries) >= maxReceipts {
		return "", errReceiptsFull
	}
	// Cancellation while queued on the lock must not create a receipt for a
	// request that never reached OpenProject.
	if err := ctx.Err(); err != nil {
		return "", err
	}
	pending := writeReceipt{Key: key, Status: "pending", StartedAt: time.Now().UTC()}
	s.entries[id] = pending
	if err := s.write(); err != nil {
		delete(s.entries, id)
		return "", err
	}
	text, err := fn()
	if err != nil {
		return "", fmt.Errorf("OpenProject change outcome is unknown; inspect it before retrying: %w", err)
	}
	s.entries[id] = writeReceipt{Key: key, Status: "done", StartedAt: pending.StartedAt, Text: text}
	if err := s.write(); err != nil {
		// Roll memory back to the exact pending receipt that is still on disk.
		s.entries[id] = pending
		return "", fmt.Errorf("the OpenProject change may have completed; inspect it before retrying: %w", err)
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
				return errors.New("OpenProject write receipts path must be a regular file")
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	data, err := json.Marshal(s.entries)
	if err != nil {
		return err
	}
	if len(data) > maxReceiptFile {
		return errors.New("OpenProject write receipts exceed the maximum size")
	}
	if s.writeFn != nil {
		return s.writeFn(s.path, data)
	}
	return pluginkit.WriteFileAtomic(s.path, data, 0o600)
}
