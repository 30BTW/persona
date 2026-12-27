package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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

// receiptKeyDigest keeps a long URL's escaped JSON out of the persisted file:
// new receipts store a fixed-size hash instead of the full parameter blob.
func receiptKeyDigest(rawKey string) string {
	sum := sha256.Sum256([]byte(rawKey))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// receiptKeyMatches accepts the current digest form and the plaintext JSON key
// older versions persisted, so an in-flight or restarted write still coalesces.
func receiptKeyMatches(storedKey, rawKey, digestKey string) bool {
	return storedKey == digestKey || storedKey == rawKey
}

const (
	maxReceiptEntries    = 256
	backgroundWriteWait  = 30 * time.Second
	receiptStatusPending = "pending"
	receiptStatusDone    = "done"
)

type writeReceipt struct {
	Key       string    `json:"key"`
	Status    string    `json:"status"`
	StartedAt time.Time `json:"started_at"`
	Text      string    `json:"text,omitempty"`
}

type inflightCall struct {
	key  string
	done chan struct{}
	text string
	err  error
}

type writeStore struct {
	mu       sync.Mutex
	path     string
	entries  map[string]writeReceipt
	inflight map[string]*inflightCall
	// writeFn is a deterministic test seam for forcing a persist failure.
	writeFn func(path string, data []byte) error
}

func newWriteStore(path string) *writeStore {
	return &writeStore{path: path, entries: map[string]writeReceipt{}, inflight: map[string]*inflightCall{}}
}

// ensureRealDir rejects a symlinked or non-directory data path before any
// receipt file is created or replaced.
func ensureRealDir(dir string) error {
	info, err := os.Lstat(dir)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errors.New("Linkwarden data directory must be a real directory")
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
		return errors.New("Linkwarden data directory must be a real directory")
	}
	return nil
}

func openWriteStore(dir string) (*writeStore, error) {
	if dir == "" {
		return newWriteStore(""), nil
	}
	cleanDir := filepath.Clean(dir)
	if err := ensureRealDir(cleanDir); err != nil {
		return nil, err
	}
	s := newWriteStore(filepath.Join(cleanDir, "write-receipts.json"))

	info, err := os.Lstat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, errors.New("Linkwarden write receipts must be a regular file")
	}
	if info.Size() > maxReceiptBytes {
		return nil, errors.New("Linkwarden write receipt file is oversized")
	}

	// Open follows a swap only inside the check/use window: f.Stat plus
	// os.SameFile against the Lstat metadata closes the symlink/TOCTOU gap.
	f, err := os.Open(s.path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	finfo, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !finfo.Mode().IsRegular() || !os.SameFile(info, finfo) {
		return nil, errors.New("Linkwarden write receipts must be a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxReceiptBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxReceiptBytes {
		return nil, errors.New("Linkwarden write receipt file is oversized")
	}

	var entries map[string]writeReceipt
	if err := decodeStrictJSONObject(data, &entries, maxReceiptBytes, strictJSONOptions{
		allowUnknown:    false,
		exactStructKeys: true,
		mapTopLevel:     true,
	}); err != nil || entries == nil {
		return nil, errors.New("Linkwarden write receipts are invalid; preserve it and inspect the extension data")
	}
	if len(entries) > maxReceiptEntries {
		return nil, errors.New("Linkwarden write receipt history has too many entries")
	}
	for id, r := range entries {
		if !validRequestID(id) || strings.TrimSpace(r.Key) == "" ||
			(r.Status != receiptStatusPending && r.Status != receiptStatusDone) {
			return nil, errors.New("Linkwarden write receipt has an invalid entry")
		}
	}
	s.entries = entries
	return s, nil
}

func (s *writeStore) reservedCountLocked() int {
	count := len(s.entries)
	for id := range s.inflight {
		if _, exists := s.entries[id]; !exists {
			count++
		}
	}
	return count
}

// commitCtx runs fn at most once per request_id and coalesces concurrent
// callers for the same id and key. The external write is never performed while
// the store mutex is held, so unrelated requests do not block each other. A
// waiter's context cancellation only releases that waiter; the leader's write
// continues detached and its result is shared with later waiters.
func (s *writeStore) commitCtx(
	ctx context.Context,
	requestID, key string,
	fn func(context.Context) (string, error),
) (string, error) {
	if s == nil {
		return "", errors.New("write receipt store is unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !validRequestID(requestID) {
		return "", errors.New("actions.do needs a nonempty request_id of at most 128 characters")
	}
	if strings.TrimSpace(key) == "" {
		return "", errors.New("missing write receipt key")
	}
	if fn == nil {
		return "", errors.New("missing write operation")
	}
	rawKey := key
	key = receiptKeyDigest(rawKey)

	s.mu.Lock()
	if s.entries == nil {
		s.entries = map[string]writeReceipt{}
	}
	if s.inflight == nil {
		s.inflight = map[string]*inflightCall{}
	}
	if active, ok := s.inflight[requestID]; ok {
		matches := active.key == key
		s.mu.Unlock()
		if !matches {
			return "", errors.New("request_id was already used for different Linkwarden parameters")
		}
		select {
		case <-active.done:
			return active.text, active.err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	if previous, ok := s.entries[requestID]; ok {
		s.mu.Unlock()
		if !receiptKeyMatches(previous.Key, rawKey, key) {
			return "", errors.New("request_id was already used for different Linkwarden parameters")
		}
		if previous.Status == receiptStatusDone {
			return previous.Text, nil
		}
		return "", errors.New("the previous Linkwarden change has an unknown outcome; inspect it before retrying")
	}
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return "", err
	}
	if s.reservedCountLocked() >= maxReceiptEntries {
		s.mu.Unlock()
		return "", errors.New("Linkwarden write receipt history is full; preserve it before more changes")
	}
	call := &inflightCall{key: key, done: make(chan struct{})}
	s.inflight[requestID] = call
	s.mu.Unlock()

	// Detach from the leader's request deadline so cancelling one caller never
	// stops the shared write; bound the background run so a hung call cannot
	// leak a goroutine.
	bgCtx, cancelBg := context.WithTimeout(context.WithoutCancel(ctx), backgroundWriteWait)
	go func() {
		defer cancelBg()
		s.run(bgCtx, requestID, key, call, fn)
	}()

	select {
	case <-call.done:
		return call.text, call.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (s *writeStore) run(
	ctx context.Context,
	requestID, key string,
	call *inflightCall,
	fn func(context.Context) (string, error),
) {
	finished := false
	finish := func(text string, err error) {
		call.text, call.err = text, err
		s.mu.Lock()
		if s.inflight[requestID] == call {
			delete(s.inflight, requestID)
		}
		s.mu.Unlock()
		finished = true
		close(call.done)
	}
	defer func() {
		if r := recover(); r != nil {
			if !finished {
				finish("", fmt.Errorf("Linkwarden write aborted unexpectedly; inspect Linkwarden before retrying: %v", r))
			}
		} else if !finished {
			finish("", errors.New("Linkwarden write aborted unexpectedly; inspect Linkwarden before retrying"))
		}
	}()

	if err := ctx.Err(); err != nil {
		finish("", err)
		return
	}

	startedAt := time.Now().UTC()
	if err := s.persistPending(requestID, key, startedAt, call); err != nil {
		finish("", err)
		return
	}

	text, err := fn(ctx)
	if err != nil {
		finish("", fmt.Errorf("Linkwarden change outcome is unknown; inspect it before retrying: %w", err))
		return
	}
	if strings.TrimSpace(text) == "" {
		finish("", errors.New("Linkwarden returned no result text; inspect it before retrying"))
		return
	}

	if err := s.persistDone(requestID, key, startedAt, text, call); err != nil {
		finish("", fmt.Errorf("the Linkwarden change may have completed, but its receipt could not be stored; inspect it before retrying: %w", err))
		return
	}
	finish(text, nil)
}

func (s *writeStore) persistPending(requestID, key string, startedAt time.Time, call *inflightCall) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.entries) >= maxReceiptEntries {
		if s.inflight[requestID] == call {
			delete(s.inflight, requestID)
		}
		return errors.New("Linkwarden write receipt history is full; preserve it before more changes")
	}
	s.entries[requestID] = writeReceipt{Key: key, Status: receiptStatusPending, StartedAt: startedAt}
	wrote := false
	defer func() {
		if !wrote {
			delete(s.entries, requestID)
			if s.inflight[requestID] == call {
				delete(s.inflight, requestID)
			}
		}
	}()
	if err := s.writeLocked(); err != nil {
		return err
	}
	wrote = true
	return nil
}

func (s *writeStore) persistDone(requestID, key string, startedAt time.Time, text string, call *inflightCall) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.entries[requestID]
	s.entries[requestID] = writeReceipt{Key: key, Status: receiptStatusDone, StartedAt: startedAt, Text: text}
	wrote := false
	defer func() {
		if !wrote {
			// Roll back to the persisted pending receipt so memory and disk
			// stay aligned and a same-process retry fails closed.
			s.entries[requestID] = previous
			if s.inflight[requestID] == call {
				delete(s.inflight, requestID)
			}
		}
	}()
	if err := s.writeLocked(); err != nil {
		return err
	}
	wrote = true
	return nil
}

// writeLocked persists entries. The caller must hold s.mu.
func (s *writeStore) writeLocked() error {
	if s.path == "" {
		return nil
	}
	dir := filepath.Dir(s.path)
	if err := ensureRealDir(dir); err != nil {
		return err
	}
	if info, err := os.Lstat(s.path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return errors.New("Linkwarden write receipts must be a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	data, err := json.Marshal(s.entries)
	if err != nil {
		return err
	}
	if len(data) > maxReceiptBytes {
		return errors.New("Linkwarden write receipts exceed the size limit")
	}
	if s.writeFn != nil {
		return s.writeFn(s.path, data)
	}
	return pluginkit.WriteFileAtomic(s.path, data, 0o600)
}

// write persists entries for direct callers and tests that do not hold the lock.
func (s *writeStore) write() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeLocked()
}
