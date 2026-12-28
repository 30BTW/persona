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
	maxReceiptEntries   = 256
	maxReceiptFileBytes = 2 << 20
	maxRequestIDBytes   = 128
)

type writeReceipt struct {
	Key       string    `json:"key"`
	Status    string    `json:"status"`
	StartedAt time.Time `json:"started_at"`
	Text      string    `json:"text,omitempty"`
}

type inflightWrite struct {
	key       string
	legacyKey string
	done      chan struct{}
	text      string
	err       error
	panicked  bool
	panicVal  any
}

type writeStore struct {
	mu       sync.Mutex
	path     string
	entries  map[string]writeReceipt
	inflight map[string]*inflightWrite
	onWait   func(id string)
}

func newWriteStore(path string) *writeStore {
	return &writeStore{
		path:     path,
		entries:  map[string]writeReceipt{},
		inflight: map[string]*inflightWrite{},
	}
}

func openWriteStore(dir string) (*writeStore, error) {
	if dir == "" {
		return newWriteStore(""), nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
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
	if !linfo.Mode().IsRegular() {
		return nil, errors.New("Outline write receipts must be a regular file")
	}
	if linfo.Size() > maxReceiptFileBytes {
		return nil, errors.New("Outline write receipts are invalid")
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
		return nil, errors.New("Outline write receipts must be a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxReceiptFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxReceiptFileBytes {
		return nil, errors.New("Outline write receipts are invalid")
	}
	var rawEntries map[string]json.RawMessage
	if err := decodeStrictJSONObject(data, &rawEntries, strictJSONOptions{
		topLevelExactMap: true,
		allowUnknown:     true,
	}); err != nil || rawEntries == nil {
		return nil, errors.New("Outline write receipts are invalid")
	}
	if len(rawEntries) > maxReceiptEntries {
		return nil, errors.New("Outline write receipts are invalid")
	}
	for id, raw := range rawEntries {
		var r writeReceipt
		if err := decodeStrictJSONObject(raw, &r, strictJSONOptions{}); err != nil {
			return nil, errors.New("invalid write receipt")
		}
		if !validRequestID(id) || strings.TrimSpace(r.Key) == "" || (r.Status != "pending" && r.Status != "done") {
			return nil, errors.New("invalid write receipt")
		}
		s.entries[id] = r
	}
	return s, nil
}

func receiptKeyMatches(stored, canonical, legacy string) bool {
	return stored == canonical || (legacy != "" && stored == legacy)
}

func (s *writeStore) commit(ctx context.Context, id, key, legacyKey string, fn func() (string, error)) (string, error) {
	if s == nil {
		return "", errors.New("Outline write receipt store is unavailable")
	}
	if !validRequestID(id) {
		return "", errors.New("actions.do needs a nonempty request_id of at most 128 characters")
	}
	if strings.TrimSpace(key) == "" {
		return "", errors.New("Outline write receipt key is required")
	}
	if fn == nil {
		return "", errors.New("Outline write operation is missing")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	s.mu.Lock()
	if s.entries == nil {
		s.entries = map[string]writeReceipt{}
	}
	if s.inflight == nil {
		s.inflight = map[string]*inflightWrite{}
	}
	if call, ok := s.inflight[id]; ok {
		if !receiptKeyMatches(call.key, key, legacyKey) && (call.legacyKey == "" || !receiptKeyMatches(call.legacyKey, key, legacyKey)) {
			s.mu.Unlock()
			return "", errors.New("request_id was already used for different Outline parameters")
		}
		hook := s.onWait
		s.mu.Unlock()
		return waitInFlight(ctx, call, id, hook, false)
	}
	if old, ok := s.entries[id]; ok {
		s.mu.Unlock()
		if !receiptKeyMatches(old.Key, key, legacyKey) {
			return "", errors.New("request_id was already used for different Outline parameters")
		}
		if old.Status == "done" {
			return old.Text, nil
		}
		return "", errors.New("the previous Outline change has an unknown outcome; inspect it before retrying")
	}
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return "", err
	}
	if len(s.entries) >= maxReceiptEntries {
		s.mu.Unlock()
		return "", errors.New("Outline write receipt history is full; preserve it before more changes")
	}
	pending := writeReceipt{Key: key, Status: "pending", StartedAt: time.Now().UTC()}
	s.entries[id] = pending
	if err := s.writeLocked(); err != nil {
		delete(s.entries, id)
		s.mu.Unlock()
		return "", err
	}
	call := &inflightWrite{key: key, legacyKey: legacyKey, done: make(chan struct{})}
	s.inflight[id] = call
	s.mu.Unlock()

	go s.runInFlight(id, pending, call, fn)
	return waitInFlight(ctx, call, id, nil, true)
}

func (s *writeStore) runInFlight(id string, pending writeReceipt, call *inflightWrite, fn func() (string, error)) {
	completed := false
	defer func() {
		if r := recover(); r != nil || !completed {
			s.mu.Lock()
			s.entries[id] = pending
			if s.inflight[id] == call {
				call.panicked = true
				call.panicVal = r
				call.err = errors.New("Outline change outcome is unknown; inspect it before retrying")
				delete(s.inflight, id)
				close(call.done)
			}
			s.mu.Unlock()
		}
	}()

	text, err := fn()
	if err != nil {
		wrapped := fmt.Errorf("Outline change outcome is unknown; inspect it before retrying: %w", err)
		s.mu.Lock()
		if s.inflight[id] == call {
			call.err = wrapped
			delete(s.inflight, id)
			close(call.done)
		}
		completed = true
		s.mu.Unlock()
		return
	}

	s.mu.Lock()
	prev := s.entries[id]
	s.entries[id] = writeReceipt{Key: pending.Key, Status: "done", StartedAt: prev.StartedAt, Text: text}
	if err := s.writeLocked(); err != nil {
		s.entries[id] = prev
		wrapped := fmt.Errorf("the Outline change may have completed; inspect it before retrying: %w", err)
		if s.inflight[id] == call {
			call.err = wrapped
			delete(s.inflight, id)
			close(call.done)
		}
		completed = true
		s.mu.Unlock()
		return
	}
	if s.inflight[id] == call {
		call.text = text
		delete(s.inflight, id)
		close(call.done)
	}
	completed = true
	s.mu.Unlock()
}

func waitInFlight(ctx context.Context, call *inflightWrite, id string, onWait func(string), isLeader bool) (string, error) {
	finish := func() (string, error) {
		if call.panicked {
			if isLeader && call.panicVal != nil {
				panic(call.panicVal)
			}
			return "", call.err
		}
		return call.text, call.err
	}
	select {
	case <-call.done:
		return finish()
	default:
	}
	if onWait != nil {
		onWait(id)
	}
	select {
	case <-call.done:
		return finish()
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (s *writeStore) write() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeLocked()
}

func (s *writeStore) writeLocked() error {
	if s.path == "" {
		return nil
	}
	if info, err := os.Lstat(s.path); err == nil && !info.Mode().IsRegular() {
		return errors.New("Outline write receipts must be a regular file")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	data, err := json.Marshal(s.entries)
	if err != nil {
		return err
	}
	if len(data) > maxReceiptFileBytes {
		return errors.New("Outline write receipts exceed maximum size")
	}
	return pluginkit.WriteFileAtomic(s.path, data, 0o600)
}
