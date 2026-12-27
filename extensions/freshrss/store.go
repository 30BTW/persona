package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	maxReceiptTextRunes = 4000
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

// inflightWrite is the shared outcome of one remote write. Waiters merge onto
// the same channel for the same request id; unrelated ids have their own.
type inflightWrite struct {
	key  string
	done chan struct{}
	text string
	err  error
}

type writeStore struct {
	mu       sync.Mutex
	path     string
	entries  map[string]writeReceipt
	inflight map[string]*inflightWrite
	// writeFn overrides the file writer so tests can inject a deterministic
	// persistence failure without chmod tricks.
	writeFn func(path string, data []byte) error
	// onWait is an optional synchronization hook invoked before a caller waits
	// on an in-flight write; tests use it to avoid timing-based synchronization.
	onWait func(id string)
}

func newWriteStore(path string) *writeStore {
	return &writeStore{path: path, entries: map[string]writeReceipt{}, inflight: map[string]*inflightWrite{}}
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

	linkInfo, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		// No file exists yet. Return before Open so the not-exist branch can never
		// reach Open with a nil linkInfo and skip the SameFile check if a link is
		// created in the gap; the first write re-validates the target.
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if linkInfo.Mode()&os.ModeSymlink != 0 || !linkInfo.Mode().IsRegular() {
		return nil, errors.New("FreshRSS write receipts path must be a regular file")
	}
	if linkInfo.Size() > maxReceiptStoreSize {
		return nil, errors.New("FreshRSS write receipts are invalid")
	}

	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return s, nil
		}
		return nil, err
	}
	defer f.Close()
	fileInfo, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fileInfo.Mode().IsRegular() {
		return nil, errors.New("FreshRSS write receipts path must be a regular file")
	}
	if !os.SameFile(linkInfo, fileInfo) {
		return nil, errors.New("FreshRSS write receipts path changed while opening")
	}
	if fileInfo.Size() > maxReceiptStoreSize {
		return nil, errors.New("FreshRSS write receipts are invalid")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxReceiptStoreSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxReceiptStoreSize {
		return nil, errors.New("FreshRSS write receipts are invalid")
	}
	// Top-level map keys are opaque request ids and stay case-sensitive; nested
	// receipt objects reject folded or duplicate fields.
	if checkStrictJSONObject(data, maxReceiptStoreSize, false) != nil {
		return nil, errors.New("FreshRSS write receipts are invalid")
	}
	var rawEntries map[string]json.RawMessage
	if err := json.Unmarshal(data, &rawEntries); err != nil || rawEntries == nil || len(rawEntries) > maxReceiptEntries {
		return nil, errors.New("FreshRSS write receipts are invalid")
	}
	entries := make(map[string]writeReceipt, len(rawEntries))
	for id, raw := range rawEntries {
		if err := validRequestID(id); err != nil {
			return nil, errors.New("invalid write receipt")
		}
		if err := decodeReceiptStrict(raw); err != nil {
			return nil, errors.New("invalid write receipt")
		}
		var r writeReceipt
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, errors.New("invalid write receipt")
		}
		if strings.TrimSpace(r.Key) == "" || (r.Status != "pending" && r.Status != "done") {
			return nil, errors.New("invalid write receipt")
		}
		entries[id] = r
	}
	s.entries = entries
	return s, nil
}

// decodeReceiptStrict accepts exactly the receipt's known fields, rejecting
// unknown and Unicode-folded duplicate spellings.
func decodeReceiptStrict(raw json.RawMessage) error {
	if err := checkStrictJSONObject(raw, maxReceiptStoreSize, true); err != nil {
		return err
	}
	return checkTopLevelKeyCase(raw, "key", "status", "started_at", "text")
}

// commit preserves the context-free entry point used by tests and callers
// without a request context.
func (s *writeStore) commit(id, key string, fn func() (string, error)) (string, error) {
	return s.commitContext(nil, id, key, fn)
}

// commitContext reserves the receipt and runs the remote write outside the
// store lock. Callers sharing an id merge onto the single in-flight result;
// unrelated ids never wait on each other. A waiting caller can abandon its
// context without cancelling the leader's write.
func (s *writeStore) commitContext(ctx context.Context, id, key string, fn func() (string, error)) (string, error) {
	if s == nil {
		return "", errors.New("FreshRSS write receipt store is unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validRequestID(id); err != nil {
		return "", err
	}
	if strings.TrimSpace(key) == "" || fn == nil {
		return "", errors.New("FreshRSS write operation is missing")
	}

	s.mu.Lock()
	if s.entries == nil {
		s.entries = map[string]writeReceipt{}
	}
	if s.inflight == nil {
		s.inflight = map[string]*inflightWrite{}
	}
	if flight, ok := s.inflight[id]; ok {
		hook := s.onWait
		s.mu.Unlock()
		if flight.key != key {
			return "", errors.New("request_id was already used for different FreshRSS parameters")
		}
		if hook != nil {
			hook(id)
		}
		return waitInflight(ctx, flight)
	}
	if old, ok := s.entries[id]; ok {
		s.mu.Unlock()
		if old.Key != key {
			return "", errors.New("request_id was already used for different FreshRSS parameters")
		}
		if old.Status == "done" {
			return old.Text, nil
		}
		return "", errors.New("the previous FreshRSS change has an unknown outcome; inspect it before retrying")
	}
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return "", err
	}
	if len(s.entries) >= maxReceiptEntries {
		s.mu.Unlock()
		return "", errors.New("FreshRSS write receipt history is full; preserve it before more changes")
	}
	pending := writeReceipt{Key: key, Status: "pending", StartedAt: time.Now().UTC()}
	s.entries[id] = pending
	if err := s.write(); err != nil {
		delete(s.entries, id)
		s.mu.Unlock()
		return "", err
	}
	flight := &inflightWrite{key: key, done: make(chan struct{})}
	s.inflight[id] = flight
	s.mu.Unlock()

	go s.execute(id, pending, flight, fn)
	return waitInflight(ctx, flight)
}

func waitInflight(ctx context.Context, flight *inflightWrite) (string, error) {
	select {
	case <-flight.done:
		return flight.text, flight.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (s *writeStore) execute(id string, pending writeReceipt, flight *inflightWrite, fn func() (string, error)) {
	completed := false
	defer func() {
		if r := recover(); r != nil || !completed {
			s.finish(id, flight, "", fmt.Errorf("FreshRSS change outcome is unknown; inspect it before retrying: %v", r))
		}
	}()
	text, err := fn()
	if err != nil {
		s.finish(id, flight, "", fmt.Errorf("FreshRSS change outcome is unknown; inspect it before retrying: %w", err))
		completed = true
		return
	}
	text = clipText(text, maxReceiptTextRunes)
	s.complete(id, pending, flight, text)
	completed = true
}

func (s *writeStore) complete(id string, pending writeReceipt, flight *inflightWrite, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := s.entries[id]
	if !ok || current.Status != "pending" || current.Key != pending.Key {
		s.finishLocked(id, flight, "", errors.New("the previous FreshRSS change has an unknown outcome; inspect it before retrying"))
		return
	}
	settled := false
	defer func() {
		if !settled {
			s.entries[id] = pending
		}
	}()
	s.entries[id] = writeReceipt{Key: pending.Key, Status: "done", StartedAt: pending.StartedAt, Text: text}
	if err := s.write(); err != nil {
		// Roll back before waking waiters so none observes the intermediate done state.
		s.entries[id] = pending
		settled = true
		s.finishLocked(id, flight, "", fmt.Errorf("the FreshRSS change may have completed; inspect it before retrying: %w", err))
		return
	}
	settled = true
	s.finishLocked(id, flight, text, nil)
}

func (s *writeStore) finish(id string, flight *inflightWrite, text string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finishLocked(id, flight, text, err)
}

func (s *writeStore) finishLocked(id string, flight *inflightWrite, text string, err error) {
	if s.inflight[id] != flight {
		return
	}
	flight.text, flight.err = text, err
	delete(s.inflight, id)
	close(flight.done)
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
