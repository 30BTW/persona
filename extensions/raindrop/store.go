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

	"github.com/nwverse/persona-extensions/pluginkit"
)

const (
	maxSaveReceipts     = 256
	maxSaveReceiptBytes = 2 << 20
	backgroundWriteWait = 30 * time.Second
)

// saveReceipt records the request's lifecycle, not the access token. An uncertain external outcome remains blocked
// until the user inspects Raindrop: it must not turn a process restart into an automatic duplicate write.
type saveReceipt struct {
	Key       string    `json:"key"`
	Status    string    `json:"status"`
	StartedAt time.Time `json:"started_at"`
	Item      raindrop  `json:"item,omitempty"`
}

type inflightCall struct {
	key  string
	done chan struct{}
	item raindrop
	err  error
}

type saveStore struct {
	mu       sync.Mutex
	path     string
	entries  map[string]saveReceipt
	inflight map[string]*inflightCall
	// writeFn is a deterministic test seam for forcing a persist failure.
	writeFn func(path string, data []byte) error
	// onWait is invoked before a caller parks on an in-flight request; test seam.
	onWait func(requestID string)
}

func newSaveStore(path string) *saveStore {
	return &saveStore{
		path:     path,
		entries:  map[string]saveReceipt{},
		inflight: map[string]*inflightCall{},
	}
}

// ensureSafeDir rejects a symlinked or non-directory data path before any
// receipt file is created or replaced.
func ensureSafeDir(dir string) error {
	info, err := os.Lstat(dir)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errors.New("Raindrop data directory must be a real directory")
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
		return errors.New("Raindrop data directory must be a real directory")
	}
	return nil
}

func openSaveStore(dir string) (*saveStore, error) {
	if dir == "" {
		return newSaveStore(""), nil
	}
	cleanDir := filepath.Clean(dir)
	if err := ensureSafeDir(cleanDir); err != nil {
		return nil, err
	}
	s := newSaveStore(filepath.Join(cleanDir, "save-receipts.json"))

	info, err := os.Lstat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, errors.New("Raindrop save receipts must be a regular file")
	}
	if info.Size() > maxSaveReceiptBytes {
		return nil, errors.New("Raindrop save receipt file is oversized")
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
	if !finfo.Mode().IsRegular() || !os.SameFile(info, finfo) {
		return nil, errors.New("Raindrop save receipts must be a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSaveReceiptBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxSaveReceiptBytes {
		return nil, errors.New("Raindrop save receipt file is oversized")
	}

	var entries map[string]saveReceipt
	if err := decodeStrictJSONObject(data, &entries, strictJSONOptions{
		allowUnknown:    false,
		exactStructKeys: true,
		mapTopLevel:     true,
	}); err != nil || entries == nil {
		return nil, errors.New("save receipt file is invalid; preserve it and inspect the extension data")
	}
	if len(entries) > maxSaveReceipts {
		return nil, errors.New("save receipt file has too many entries")
	}
	for id, r := range entries {
		if !validRequestID(id) || strings.TrimSpace(r.Key) == "" || (r.Status != "pending" && r.Status != "saved") {
			return nil, errors.New("save receipt file has an invalid entry")
		}
	}
	s.entries = entries
	return s, nil
}

func (s *saveStore) reservedCountLocked() int {
	count := len(s.entries)
	for id := range s.inflight {
		if _, exists := s.entries[id]; !exists {
			count++
		}
	}
	return count
}

// commit runs fn at most once per request_id and coalesces concurrent callers
// for the same id. The external write is never performed while the store mutex
// is held, so unrelated requests do not block each other.
func (s *saveStore) commit(
	ctx context.Context,
	requestID, key string,
	fn func(context.Context) (raindrop, error),
) (raindrop, error) {
	if s == nil {
		return raindrop{}, errors.New("save receipt store is unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !validRequestID(requestID) {
		return raindrop{}, errors.New("actions.do needs a nonempty request_id of at most 128 characters")
	}
	if strings.TrimSpace(key) == "" {
		return raindrop{}, errors.New("missing save receipt key")
	}
	if fn == nil {
		return raindrop{}, errors.New("missing save operation")
	}

	s.mu.Lock()
	if s.entries == nil {
		s.entries = map[string]saveReceipt{}
	}
	if s.inflight == nil {
		s.inflight = map[string]*inflightCall{}
	}
	if active, ok := s.inflight[requestID]; ok {
		matches := active.key == key
		s.mu.Unlock()
		if !matches {
			return raindrop{}, errors.New("request_id was already used for different save parameters")
		}
		if s.onWait != nil {
			s.onWait(requestID)
		}
		select {
		case <-active.done:
			return active.item, active.err
		case <-ctx.Done():
			return raindrop{}, ctx.Err()
		}
	}
	if previous, ok := s.entries[requestID]; ok {
		s.mu.Unlock()
		if previous.Key != key {
			return raindrop{}, errors.New("request_id was already used for different save parameters")
		}
		if previous.Status == "saved" {
			return previous.Item, nil
		}
		return raindrop{}, errors.New("the previous save's outcome is unknown; check Raindrop before retrying")
	}
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return raindrop{}, err
	}
	if s.reservedCountLocked() >= maxSaveReceipts {
		s.mu.Unlock()
		return raindrop{}, errors.New("the save receipt history is full; preserve it before starting new writes")
	}
	call := &inflightCall{key: key, done: make(chan struct{})}
	s.inflight[requestID] = call
	s.mu.Unlock()

	// The single-flight execution outlives the leader's own wait. Cancelling the
	// leader request only releases that caller; coalescing waiters must still get
	// the shared result. Detach the request deadline and bound the background
	// write with an independent timeout so a hung call cannot leak a goroutine.
	bgCtx, cancelBg := context.WithTimeout(context.WithoutCancel(ctx), backgroundWriteWait)
	go func() {
		defer cancelBg()
		s.run(bgCtx, requestID, key, call, fn)
	}()

	select {
	case <-call.done:
		return call.item, call.err
	case <-ctx.Done():
		return raindrop{}, ctx.Err()
	}
}

func (s *saveStore) run(
	ctx context.Context,
	requestID, key string,
	call *inflightCall,
	fn func(context.Context) (raindrop, error),
) {
	finished := false
	finish := func(item raindrop, err error) {
		call.item, call.err = item, err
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
				finish(raindrop{}, errors.New("Raindrop save aborted unexpectedly; check the library before retrying"))
			}
			return
		}
		if !finished {
			finish(raindrop{}, errors.New("Raindrop save aborted unexpectedly; check the library before retrying"))
		}
	}()

	if err := ctx.Err(); err != nil {
		finish(raindrop{}, err)
		return
	}

	startedAt := time.Now().UTC()
	if err := s.persistPending(requestID, key, startedAt, call); err != nil {
		finish(raindrop{}, err)
		return
	}

	item, err := fn(ctx)
	if err != nil {
		finish(raindrop{}, fmt.Errorf("Raindrop save outcome is unknown; check the library before retrying: %w", err))
		return
	}
	if item.ID <= 0 || item.Link == "" {
		finish(raindrop{}, errors.New("Raindrop did not return the saved bookmark; check the library before retrying"))
		return
	}

	if err := s.persistSaved(requestID, key, startedAt, item, call); err != nil {
		finish(raindrop{}, fmt.Errorf("the bookmark may have been saved, but its receipt could not be stored; check Raindrop before retrying: %w", err))
		return
	}
	finish(item, nil)
}

func (s *saveStore) persistPending(requestID, key string, startedAt time.Time, call *inflightCall) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.entries) >= maxSaveReceipts {
		if s.inflight[requestID] == call {
			delete(s.inflight, requestID)
		}
		return errors.New("the save receipt history is full; preserve it before starting new writes")
	}
	s.entries[requestID] = saveReceipt{Key: key, Status: "pending", StartedAt: startedAt}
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

func (s *saveStore) persistSaved(requestID, key string, startedAt time.Time, item raindrop, call *inflightCall) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.entries[requestID]
	s.entries[requestID] = saveReceipt{Key: key, Status: "saved", StartedAt: startedAt, Item: item}
	wrote := false
	defer func() {
		if !wrote {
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
func (s *saveStore) writeLocked() error {
	if s.path == "" {
		return nil
	}
	dir := filepath.Dir(s.path)
	if err := ensureSafeDir(dir); err != nil {
		return err
	}
	if info, err := os.Lstat(s.path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return errors.New("Raindrop save receipts must be a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	data, err := json.Marshal(s.entries)
	if err != nil {
		return err
	}
	if len(data) > maxSaveReceiptBytes {
		return errors.New("Raindrop save receipts exceed the size limit")
	}
	if s.writeFn != nil {
		return s.writeFn(s.path, data)
	}
	return pluginkit.WriteFileAtomic(s.path, data, 0o600)
}

// write persists entries for direct callers and tests that do not hold the lock.
func (s *saveStore) write() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeLocked()
}
