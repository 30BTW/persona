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
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/pluginkit"
)

const (
	maxReceipts         = 256
	maxReceiptFile      = 2 << 20
	maxRequestIDBytes   = 128
	maxDraftIDBytes     = maxRequestIDBytes - len("ui-create:")
	maxReceiptTextRunes = 2000
)

var (
	errInvalidReceiptID = errors.New("actions.do needs a nonempty request_id of at most 128 characters")
	errReceiptMismatch  = errors.New("request_id was already used for different ClickUp parameters")
	errUnknownOutcome   = errors.New("the previous ClickUp change has an unknown outcome; inspect it before retrying")
	errInflightAborted  = errors.New("the in-flight ClickUp change aborted unexpectedly; inspect it before retrying")
	errReceiptsFull     = errors.New("ClickUp write receipt history is full; preserve it before more changes")
)

type writeReceipt struct {
	Key       string    `json:"key"`
	Status    string    `json:"status"`
	StartedAt time.Time `json:"started_at"`
	Text      string    `json:"text,omitempty"`
}

type inflightWrite struct {
	key       string
	done      chan struct{}
	text      string
	err       error
	retryable bool
}

type writeStore struct {
	mu       sync.Mutex
	path     string
	entries  map[string]writeReceipt
	inflight map[string]*inflightWrite
	writeFn  func(path string, data []byte) error
	onWait   func(id string) // optional test hook before waiting for another caller
}

func newWriteStore(path string) *writeStore {
	return &writeStore{
		path:     path,
		entries:  map[string]writeReceipt{},
		inflight: map[string]*inflightWrite{},
	}
}

func validRequestID(id string) bool {
	if len(id) == 0 || len(id) > maxRequestIDBytes || strings.TrimSpace(id) != id || !utf8.ValidString(id) {
		return false
	}
	return strings.IndexFunc(id, func(r rune) bool {
		return unicode.IsControl(r) || isUnsafeDisplayRune(r)
	}) < 0
}

func validDraftID(id string) bool {
	if len(id) == 0 || len(id) > maxDraftIDBytes || strings.TrimSpace(id) != id || !utf8.ValidString(id) {
		return false
	}
	return strings.IndexFunc(id, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || isUnsafeDisplayRune(r)
	}) < 0
}

func openWriteStore(dir string) (*writeStore, error) {
	if dir == "" {
		return newWriteStore(""), nil
	}
	cleanDir := filepath.Clean(dir)
	if info, err := os.Lstat(cleanDir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return nil, errors.New("ClickUp data directory must be a real directory")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(cleanDir, 0o700); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(cleanDir); err != nil {
		return nil, err
	} else if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, errors.New("ClickUp data directory must be a real directory")
	}

	s := newWriteStore(filepath.Join(cleanDir, "write-receipts.json"))
	linfo, err := os.Lstat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return nil, errors.New("ClickUp write receipts must be a regular file")
	}
	if linfo.Size() > maxReceiptFile {
		return nil, errors.New("ClickUp write receipts are invalid")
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
		return nil, errors.New("ClickUp write receipts must be a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxReceiptFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxReceiptFile || checkStrictJSONObject(data, maxReceiptFile, false) != nil {
		return nil, errors.New("ClickUp write receipts are invalid")
	}
	var entries map[string]writeReceipt
	if json.Unmarshal(data, &entries) != nil || entries == nil || len(entries) > maxReceipts {
		return nil, errors.New("ClickUp write receipts are invalid")
	}
	for id, r := range entries {
		if !validRequestID(id) || strings.TrimSpace(r.Key) == "" || (r.Status != "pending" && r.Status != "done") {
			return nil, errors.New("invalid write receipt")
		}
	}
	s.entries = entries
	return s, nil
}

// commit preserves the original in-process API for tests and non-context callers.
func (s *writeStore) commit(id, key string, fn func() (string, error)) (string, error) {
	return s.commitContext(context.Background(), id, key, fn)
}

// commitContext reserves and finalizes receipts under the store lock, but runs
// remote writes in their own recovered goroutines. Duplicate request IDs wait
// for the first result; unrelated request IDs never wait on network I/O.
func (s *writeStore) commitContext(ctx context.Context, id, key string, fn func() (string, error)) (string, error) {
	text, _, err := s.commitWithPreflight(ctx, id, key, nil, fn)
	return text, err
}

// commitWithPreflight checks persisted receipts and coalesces concurrent
// callers before running optional read-only preflight checks or persisting a
// pending receipt. It reports replayed=true when an existing completed receipt
// or coalesced in-flight result is returned without starting a new write.
func (s *writeStore) commitWithPreflight(ctx context.Context, id, key string, preflight func(context.Context) error, fn func() (string, error)) (string, bool, error) {
	if s == nil {
		return "", false, errors.New("ClickUp write receipt store is unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !validRequestID(id) {
		return "", false, errInvalidReceiptID
	}
	if strings.TrimSpace(key) == "" || fn == nil {
		return "", false, errors.New("missing ClickUp write operation")
	}

	for {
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
				return "", false, errReceiptMismatch
			}
			text, err := waitInflight(ctx, flight, func() {
				if hook != nil {
					hook(id)
				}
			})
			if err != nil && ctx.Err() == nil && flight.retryable {
				continue
			}
			return text, err == nil, err
		}
		if old, ok := s.entries[id]; ok {
			s.mu.Unlock()
			if old.Key != key {
				return "", false, errReceiptMismatch
			}
			if old.Status == "done" {
				return old.Text, true, nil
			}
			return "", false, errUnknownOutcome
		}
		if err := ctx.Err(); err != nil {
			s.mu.Unlock()
			return "", false, err
		}
		if len(s.entries) >= maxReceipts {
			s.mu.Unlock()
			return "", false, errReceiptsFull
		}
		flight := &inflightWrite{key: key, done: make(chan struct{})}
		s.inflight[id] = flight
		if preflight == nil {
			pending := writeReceipt{Key: key, Status: "pending", StartedAt: time.Now().UTC()}
			s.entries[id] = pending
			if err := s.write(); err != nil {
				delete(s.entries, id)
				s.finishLocked(id, flight, "", err, false)
				s.mu.Unlock()
				return "", false, err
			}
			s.mu.Unlock()

			go s.execute(id, pending, flight, fn)
			text, err := waitInflight(ctx, flight, nil)
			return text, false, err
		}
		s.mu.Unlock()

		if err := s.runPreflight(ctx, id, flight, preflight); err != nil {
			return "", false, err
		}

		s.mu.Lock()
		if err := ctx.Err(); err != nil {
			s.finishLocked(id, flight, "", err, true)
			s.mu.Unlock()
			return "", false, err
		}
		if len(s.entries) >= maxReceipts {
			s.finishLocked(id, flight, "", errReceiptsFull, false)
			s.mu.Unlock()
			return "", false, errReceiptsFull
		}
		pending := writeReceipt{Key: key, Status: "pending", StartedAt: time.Now().UTC()}
		s.entries[id] = pending
		if err := s.write(); err != nil {
			delete(s.entries, id)
			s.finishLocked(id, flight, "", err, false)
			s.mu.Unlock()
			return "", false, err
		}
		s.mu.Unlock()

		go s.execute(id, pending, flight, fn)
		text, err := waitInflight(ctx, flight, nil)
		return text, false, err
	}
}

func (s *writeStore) runPreflight(ctx context.Context, id string, flight *inflightWrite, preflight func(context.Context) error) (err error) {
	completed := false
	defer func() {
		if r := recover(); r != nil || !completed {
			s.mu.Lock()
			s.finishLocked(id, flight, "", errInflightAborted, false)
			s.mu.Unlock()
			err = errInflightAborted
		}
	}()
	err = preflight(ctx)
	completed = true
	if err != nil {
		retryable := ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded))
		s.mu.Lock()
		s.finishLocked(id, flight, "", err, retryable)
		s.mu.Unlock()
		return err
	}
	return nil
}

func waitInflight(ctx context.Context, flight *inflightWrite, beforeWait func()) (string, error) {
	select {
	case <-flight.done:
		return flight.text, flight.err
	default:
	}
	if beforeWait != nil {
		beforeWait()
	}
	if ctx == nil {
		ctx = context.Background()
	}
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
			s.fail(id, flight, errInflightAborted)
		}
	}()
	text, err := fn()
	if err != nil {
		outErr := fmt.Errorf("ClickUp change outcome is unknown; inspect it before retrying: %w", err)
		s.fail(id, flight, outErr)
		completed = true
		return
	}
	s.complete(id, pending, flight, text)
	completed = true
}

func (s *writeStore) fail(id string, flight *inflightWrite, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finishLocked(id, flight, "", err, false)
}

func (s *writeStore) complete(id string, pending writeReceipt, flight *inflightWrite, text string) {
	text = clipText(text, maxReceiptTextRunes)
	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := s.entries[id]
	if !ok || current.Status != "pending" || current.Key != pending.Key {
		s.finishLocked(id, flight, "", errUnknownOutcome, false)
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
		// Roll back before waking waiters so no caller can observe the intermediate done state.
		s.entries[id] = pending
		settled = true
		outErr := fmt.Errorf("the ClickUp change may have completed; inspect it before retrying: %w", err)
		s.finishLocked(id, flight, "", outErr, false)
		return
	}
	settled = true
	s.finishLocked(id, flight, text, nil, false)
}

func (s *writeStore) finishLocked(id string, flight *inflightWrite, text string, err error, retryable bool) {
	if s.inflight[id] != flight {
		return
	}
	flight.text, flight.err, flight.retryable = text, err, retryable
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
				return errors.New("ClickUp write receipts path must be a regular file")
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
		return errors.New("ClickUp write receipts exceed maximum size")
	}
	if s.writeFn != nil {
		return s.writeFn(s.path, data)
	}
	return pluginkit.WriteFileAtomic(s.path, data, 0o600)
}
