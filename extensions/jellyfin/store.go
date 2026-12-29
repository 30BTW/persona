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

const (
	maxReceiptEntries   = 256
	maxReceiptBytes     = 2 << 20
	backgroundWriteWait = 30 * time.Second
)

var (
	errReceiptMismatch  = errors.New("request_id was already used for different Jellyfin parameters")
	errOutcomeUnknown   = errors.New("the previous Jellyfin change has an unknown outcome; inspect it before retrying")
	errHistoryFull      = errors.New("Jellyfin write receipt history is full; preserve it before more changes")
	errStoreUnavailable = errors.New("Jellyfin write receipt store is unavailable")
	errReceiptInvalid   = errors.New("Jellyfin write receipts are invalid; preserve and inspect the extension data")
	errReceiptPath      = errors.New("Jellyfin write receipt path is unsafe")
)

type writeReceipt struct {
	Key       string    `json:"key"`
	Status    string    `json:"status"`
	StartedAt time.Time `json:"started_at"`
	Text      string    `json:"text,omitempty"`
}

type inFlightWrite struct {
	key  string
	done chan struct{}
	text string
	err  error
}

// preWriteError marks a failure before the remote write was attempted (for
// example the read-only current-user GET). Such a failure must not leave the
// request id locked as an unknown-outcome pending receipt.
type preWriteError struct{ err error }

func (e *preWriteError) Error() string { return e.err.Error() }
func (e *preWriteError) Unwrap() error { return e.err }

func markPreWrite(err error) error {
	if err == nil {
		return nil
	}
	return &preWriteError{err: err}
}

func isPreWrite(err error) bool {
	var pre *preWriteError
	return errors.As(err, &pre)
}

type writeFunc func(context.Context) (string, error)

type writeStore struct {
	mu       sync.Mutex
	path     string
	entries  map[string]writeReceipt
	inflight map[string]*inFlightWrite
	// writeFn is a deterministic test seam for forcing a persist failure.
	writeFn func(path string, data []byte) error
	// onWait is copied under the lock and invoked outside it before parking on
	// an in-flight write; it is a test synchronization hook.
	onWait func(requestID string)
}

func newWriteStore(path string) *writeStore {
	return &writeStore{
		path:     path,
		entries:  map[string]writeReceipt{},
		inflight: map[string]*inFlightWrite{},
	}
}

// receiptKeyDigest bounds the persisted key regardless of argument size.
func receiptKeyDigest(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// receiptKeyMatches accepts the current digest and plaintext keys written by
// older versions, so existing receipts keep replaying.
func receiptKeyMatches(stored, digest, legacyKey string) bool {
	return stored == digest || (legacyKey != "" && stored == legacyKey)
}

// ensureSafeDir rejects a symlinked or non-directory data path before any
// receipt file is created or replaced.
func ensureSafeDir(dir string) error {
	info, err := os.Lstat(dir)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errReceiptPath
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
		return errReceiptPath
	}
	return nil
}

func resolveWriteStorePath(dir string) (string, error) {
	if dir == "" {
		return "", nil
	}
	cleanDir := filepath.Clean(dir)
	if err := ensureSafeDir(cleanDir); err != nil {
		return "", err
	}
	return filepath.Join(cleanDir, "write-receipts.json"), nil
}

func openWriteStore(dir string) (*writeStore, error) {
	path, err := resolveWriteStorePath(dir)
	if err != nil {
		return nil, err
	}
	if path == "" {
		return newWriteStore(""), nil
	}

	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		// Return before opening: a symlink planted in the Lstat-to-Open gap must
		// not be followed.
		return newWriteStore(path), nil
	}
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, errReceiptPath
	}
	if info.Size() > maxReceiptBytes {
		return nil, errReceiptInvalid
	}

	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return newWriteStore(path), nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	// info is non-nil here (the NotExist case returned above); compare the open
	// descriptor to the Lstat identity unconditionally.
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, errReceiptPath
	}

	data, err := io.ReadAll(io.LimitReader(f, maxReceiptBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxReceiptBytes {
		return nil, errReceiptInvalid
	}

	var entries map[string]writeReceipt
	if err := decodeStrictJSONObject(data, &entries, maxReceiptBytes, strictJSONOptions{
		allowUnknown:    false,
		exactStructKeys: true,
		mapTopLevel:     true,
	}); err != nil || entries == nil {
		return nil, errReceiptInvalid
	}
	if len(entries) > maxReceiptEntries {
		return nil, errReceiptInvalid
	}
	for id, r := range entries {
		if !validRequestID(id) || strings.TrimSpace(r.Key) == "" ||
			(r.Status != "pending" && r.Status != "done") {
			return nil, errReceiptInvalid
		}
	}
	s := newWriteStore(path)
	s.entries = entries
	return s, nil
}

// commit is the context-free wrapper for callers that do not need cancellation.
func (s *writeStore) commit(id, key string, fn func() (string, error)) (string, error) {
	text, _, err := s.commitCtx(context.Background(), id, key, func(context.Context) (string, error) {
		return fn()
	})
	return text, err
}

// commitCtx runs fn at most once per request id. Distinct ids proceed
// concurrently because the global lock is released across network I/O; same id
// + same key coalesces onto one leader, while same id + different key conflicts
// immediately. A waiter cancellation only stops that wait and never aborts the
// leader.
func (s *writeStore) commitCtx(ctx context.Context, id, key string, fn writeFunc) (text string, replayed bool, err error) {
	if s == nil {
		return "", false, errStoreUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if fn == nil {
		return "", false, errors.New("Jellyfin write operation is missing")
	}
	if !validRequestID(id) {
		return "", false, errInvalidRequestID
	}
	if strings.TrimSpace(key) == "" {
		return "", false, errors.New("Jellyfin write receipt key must be nonempty")
	}
	digest := receiptKeyDigest(key)

	s.mu.Lock()
	if s.entries == nil {
		s.entries = map[string]writeReceipt{}
	}
	if s.inflight == nil {
		s.inflight = map[string]*inFlightWrite{}
	}
	if flight, active := s.inflight[id]; active {
		if flight.key != digest {
			s.mu.Unlock()
			return "", false, errReceiptMismatch
		}
		hook := s.onWait
		s.mu.Unlock()
		if hook != nil {
			hook(id)
		}
		return waitForFlight(ctx, flight)
	}
	if old, ok := s.entries[id]; ok {
		s.mu.Unlock()
		if !receiptKeyMatches(old.Key, digest, key) {
			return "", false, errReceiptMismatch
		}
		if old.Status == "done" {
			return old.Text, true, nil
		}
		return "", false, errOutcomeUnknown
	}
	if len(s.entries) >= maxReceiptEntries {
		s.mu.Unlock()
		return "", false, errHistoryFull
	}
	// A canceled caller must not leave a pending receipt before the write starts.
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return "", false, err
	}

	pending := writeReceipt{Key: digest, Status: "pending", StartedAt: time.Now().UTC()}
	s.entries[id] = pending
	if werr := s.writeLocked(); werr != nil {
		delete(s.entries, id)
		s.mu.Unlock()
		return "", false, werr
	}
	flight := &inFlightWrite{key: digest, done: make(chan struct{})}
	s.inflight[id] = flight
	s.mu.Unlock()

	// The write runs in its own goroutine detached from the leader's wait, so
	// canceling the leader only stops waiting; the shared write and its receipt
	// still finish and wake coalesced waiters.
	go s.run(ctx, id, flight, pending, fn)

	text, _, err = waitForFlight(ctx, flight)
	// The leader is the first real write; report replayed=false so callers can
	// bind success effects to the write closure instead of the wait result.
	return text, false, err
}

func waitForFlight(ctx context.Context, flight *inFlightWrite) (string, bool, error) {
	select {
	case <-flight.done:
		if flight.err != nil {
			return "", false, flight.err
		}
		return flight.text, true, nil
	case <-ctx.Done():
		return "", false, ctx.Err()
	}
}

// run executes the external write with an independent bounded context. It is
// invoked outside the store mutex; a panic is recovered here (outside the lock)
// and still wakes every waiter through finishFlight.
func (s *writeStore) run(parent context.Context, id string, flight *inFlightWrite, pending writeReceipt, fn writeFunc) {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(parent), backgroundWriteWait)
	defer cancel()
	text, callErr := executeWrite(writeCtx, fn)
	s.finishFlight(id, flight, pending, text, callErr)
}

func executeWrite(ctx context.Context, fn writeFunc) (text string, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			text = ""
			err = fmt.Errorf("%v", recovered)
		}
	}()
	return fn(ctx)
}

func (s *writeStore) finishFlight(id string, flight *inFlightWrite, pending writeReceipt, text string, callErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if current, ok := s.inflight[id]; ok && current == flight {
		delete(s.inflight, id)
	}
	if callErr != nil {
		if isPreWrite(callErr) {
			// The remote write never started, so remove the pending receipt in
			// memory and on disk and let the same request id retry cleanly.
			delete(s.entries, id)
			if werr := s.writeLocked(); werr != nil {
				// Keep memory and disk from diverging: restore the pending state
				// that is already on disk and report an unknown outcome.
				s.entries[id] = pending
				flight.err = fmt.Errorf("Jellyfin change outcome is unknown; inspect it before retrying: %w", werr)
			} else {
				flight.err = callErr
			}
			close(flight.done)
			return
		}
		// The pending receipt stays on disk and in memory; a retry must not
		// repeat the external write blindly.
		flight.text = ""
		flight.err = fmt.Errorf("Jellyfin change outcome is unknown; inspect it before retrying: %w", callErr)
		close(flight.done)
		return
	}

	done := writeReceipt{Key: flight.key, Status: "done", StartedAt: pending.StartedAt, Text: text}
	s.entries[id] = done
	if werr := s.writeLocked(); werr != nil {
		// Roll memory back to the pending state that is already on disk so the
		// two cannot diverge into a false done receipt.
		s.entries[id] = pending
		flight.text = ""
		flight.err = fmt.Errorf("the Jellyfin change may have completed; inspect it before retrying: %w", werr)
	} else {
		flight.text = text
		flight.err = nil
	}
	close(flight.done)
}

// write persists entries for direct callers and tests that do not hold the lock.
func (s *writeStore) write() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeLocked()
}

// writeLocked persists entries; the caller must hold s.mu.
func (s *writeStore) writeLocked() error {
	if s.path == "" && s.writeFn == nil {
		return nil
	}
	if s.path != "" {
		if err := ensureSafeDir(filepath.Dir(s.path)); err != nil {
			return err
		}
		if info, err := os.Lstat(s.path); err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
				return errReceiptPath
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	data, err := json.Marshal(s.entries)
	if err != nil {
		return err
	}
	if len(data) > maxReceiptBytes {
		return errors.New("Jellyfin write receipts exceed the size limit")
	}
	if s.writeFn != nil {
		return s.writeFn(s.path, data)
	}
	return pluginkit.WriteFileAtomic(s.path, data, 0o600)
}
