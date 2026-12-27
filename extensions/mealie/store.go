package main

import (
	"bytes"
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
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/pluginkit"
)

const (
	maxRequestIDLen   = 128
	uiImportPrefix    = "ui-import:"
	maxDraftIDLen     = maxRequestIDLen - len(uiImportPrefix)
	maxReceiptEntries = 256
	maxReceiptBytes   = 2 << 20
)

var (
	errReceiptMismatch = errors.New("request_id was already used for different Mealie parameters")
	errOutcomeUnknown  = errors.New("the previous Mealie change has an unknown outcome; inspect it before retrying")
	errHistoryFull     = errors.New("Mealie write receipt history is full; preserve it before more changes")
	errReceiptInvalid  = errors.New("Mealie write receipts are invalid; preserve and inspect the extension data")
	errReceiptPath     = errors.New("Mealie write receipt path is unsafe")
)

func validRequestID(id string) error {
	if id == "" || len(id) > maxRequestIDLen || strings.TrimSpace(id) != id || !utf8.ValidString(id) ||
		strings.ContainsFunc(id, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r) || isBiDiControl(r)
		}) ||
		strings.ContainsAny(id, `/\`) || strings.Contains(id, "..") {
		return errors.New("actions.do needs a nonempty request_id of at most 128 bytes")
	}
	return nil
}

// receiptKeyDigest bounds the persisted parameter key. Import URLs are short,
// but hashing keeps the stored receipt fixed-size and independent of encoding.
func receiptKeyDigest(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// receiptKeyMatches accepts both the digested key and legacy plaintext keys.
func receiptKeyMatches(stored, digest, legacyKey string) bool {
	return stored == digest || (legacyKey != "" && stored == legacyKey)
}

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

type writeStore struct {
	mu       sync.Mutex
	path     string
	entries  map[string]writeReceipt
	inflight map[string]*inFlightWrite
	writeFn  func(path string, data []byte) error
	onWait   func(id string)
}

func newWriteStore(path string) *writeStore {
	return &writeStore{
		path:     path,
		entries:  map[string]writeReceipt{},
		inflight: map[string]*inFlightWrite{},
	}
}

func openWriteStore(dir string) (*writeStore, error) {
	if dir == "" {
		return newWriteStore(""), nil
	}
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return nil, errReceiptPath
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, errReceiptPath
	}

	path := filepath.Join(dir, "write-receipts.json")
	lstat, lstatErr := os.Lstat(path)
	if errors.Is(lstatErr, os.ErrNotExist) {
		return newWriteStore(path), nil
	}
	if lstatErr != nil {
		return nil, lstatErr
	}
	if lstat.Mode()&os.ModeSymlink != 0 || !lstat.Mode().IsRegular() {
		return nil, errReceiptPath
	}
	if lstat.Size() > maxReceiptBytes {
		return nil, errReceiptInvalid
	}

	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	sameFile := os.SameFile(lstat, opened)
	if !opened.Mode().IsRegular() || opened.Size() > maxReceiptBytes || !sameFile {
		return nil, errReceiptInvalid
	}

	data, err := io.ReadAll(io.LimitReader(f, maxReceiptBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxReceiptBytes || checkStrictJSONObject(data, maxReceiptBytes, false) != nil {
		return nil, errReceiptInvalid
	}

	var rawEntries map[string]json.RawMessage
	if err := json.Unmarshal(data, &rawEntries); err != nil || rawEntries == nil {
		return nil, errReceiptInvalid
	}
	if len(rawEntries) > maxReceiptEntries {
		return nil, errReceiptInvalid
	}

	s := newWriteStore(path)
	for id, raw := range rawEntries {
		if err := validRequestID(id); err != nil {
			return nil, errReceiptInvalid
		}
		var receipt writeReceipt
		if err := decodeStoredReceipt(raw, &receipt); err != nil {
			return nil, errReceiptInvalid
		}
		if strings.TrimSpace(receipt.Key) == "" ||
			(receipt.Status != "pending" && receipt.Status != "done") {
			return nil, errReceiptInvalid
		}
		s.entries[id] = receipt
	}
	return s, nil
}

func decodeStoredReceipt(raw json.RawMessage, out *writeReceipt) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return errStrictJSON
	}
	if err := checkStrictJSONObject(trimmed, maxReceiptBytes, true); err != nil {
		return err
	}
	if err := checkExactTopLevelKeys(trimmed, out); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errStrictJSON
	}
	return nil
}

func (s *writeStore) commit(id, key string, fn func() (string, error)) (string, error) {
	text, _, err := s.commitCtx(context.Background(), id, key, fn)
	return text, err
}

// commitCtx runs the external write once per request id. Distinct ids proceed
// concurrently. Callers sharing an in-flight id+key wait for the leader; a
// different key conflicts immediately. Waiter cancellation stops only that
// caller's wait and never aborts the leader.
func (s *writeStore) commitCtx(ctx context.Context, id, key string, fn func() (string, error)) (string, bool, error) {
	if s == nil {
		return "", false, errors.New("Mealie write store is unavailable")
	}
	if s.entries == nil {
		s.entries = map[string]writeReceipt{}
	}
	if s.inflight == nil {
		s.inflight = map[string]*inFlightWrite{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if fn == nil {
		return "", false, errors.New("Mealie write operation is missing")
	}
	if err := validRequestID(id); err != nil {
		return "", false, err
	}
	if strings.TrimSpace(key) == "" {
		return "", false, errors.New("write receipt key is required")
	}
	digest := receiptKeyDigest(key)

	s.mu.Lock()
	if flight, ok := s.inflight[id]; ok {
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
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return "", false, err
	}

	pending := writeReceipt{Key: digest, Status: "pending", StartedAt: time.Now().UTC()}
	s.entries[id] = pending
	if err := s.write(); err != nil {
		delete(s.entries, id)
		s.mu.Unlock()
		return "", false, err
	}

	flight := &inFlightWrite{key: digest, done: make(chan struct{})}
	s.inflight[id] = flight
	s.mu.Unlock()

	go func() {
		text, callErr := runWrite(fn)
		s.finishFlight(id, flight, pending, text, callErr)
	}()

	text, _, err := waitForFlight(ctx, flight)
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

func runWrite(fn func() (string, error)) (text string, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			text = ""
			err = fmt.Errorf("%v", recovered)
		}
	}()
	return fn()
}

func (s *writeStore) finishFlight(id string, flight *inFlightWrite, pending writeReceipt, text string, callErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if callErr != nil {
		flight.text = ""
		flight.err = fmt.Errorf("Mealie change outcome is unknown; inspect it before retrying: %w", callErr)
	} else {
		done := writeReceipt{Key: pending.Key, Status: "done", StartedAt: pending.StartedAt, Text: text}
		s.entries[id] = done
		if err := s.write(); err != nil {
			s.entries[id] = pending
			flight.text = ""
			flight.err = fmt.Errorf("the Mealie change may have completed; inspect it before retrying: %w", err)
		} else {
			flight.text = text
			flight.err = nil
		}
	}
	// Signal completion before removing the in-flight marker: once the marker
	// is gone every terminal write has finished and no waiter can observe a
	// half-completed flight.
	close(flight.done)
	if current, ok := s.inflight[id]; ok && current == flight {
		delete(s.inflight, id)
	}
}

func (s *writeStore) write() error {
	if s.path == "" && s.writeFn == nil {
		return nil
	}
	if s.path != "" {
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
		return errors.New("Mealie write receipts exceed the size limit")
	}
	if s.writeFn != nil {
		return s.writeFn(s.path, data)
	}
	return pluginkit.WriteFileAtomic(s.path, data, 0o600)
}
