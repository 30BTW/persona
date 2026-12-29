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
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/pluginkit"
)

const (
	// maxReceipts bounds the receipt history.
	maxReceipts = 256
	// maxReceiptFile bounds the whole receipt file and, transitively, any one
	// receipt.
	maxReceiptFile = 2 << 20
	// maxRequestIDBytes is the hub-facing request-id budget.
	maxRequestIDBytes = 128
	// uiCreatePrefix is the prefix the UI adds to a draft id.
	uiCreatePrefix = "ui-create:"
	// maxDraftIDLen leaves room for uiCreatePrefix inside maxRequestIDBytes so
	// a state can never grow the request id past the validation budget and
	// brick the receipt store on the next open.
	maxDraftIDLen = maxRequestIDBytes - len(uiCreatePrefix)
)

var (
	errReceiptMismatch  = errors.New("request_id was already used for different Pinboard parameters")
	errUnknownOutcome   = errors.New("the previous Pinboard change has an unknown outcome; inspect it before retrying")
	errReceiptsFull     = errors.New("Pinboard write receipt history is full; preserve it before more changes")
	errStoreUnavailable = errors.New("Pinboard write receipt store is unavailable")
	errInvalidReceipts  = errors.New("Pinboard write receipts are invalid")
)

// preWriteErr marks an error raised before any remote write was sent, so the
// pending receipt can be removed instead of leaving an unknown outcome.
type preWriteErr struct{ err error }

func (e preWriteErr) Error() string { return e.err.Error() }
func (e preWriteErr) Unwrap() error { return e.err }

func asPreWriteErr(err error) error {
	if err == nil {
		return nil
	}
	return preWriteErr{err: err}
}

type writeReceipt struct {
	Key       string    `json:"key"`
	Status    string    `json:"status"`
	StartedAt time.Time `json:"started_at"`
	Text      string    `json:"text,omitempty"`
}

type inFlightWrite struct {
	key      string
	done     chan struct{}
	text     string
	err      error
	panicked bool
}

type callResult struct {
	text     string
	err      error
	panicked bool
}

type writeStore struct {
	mu       sync.Mutex
	path     string
	entries  map[string]writeReceipt
	inflight map[string]*inFlightWrite
	writeFn  func(path string, data []byte) error
	onWait   func()
}

func newWriteStore(path string) *writeStore {
	return &writeStore{
		path:     path,
		entries:  map[string]writeReceipt{},
		inflight: map[string]*inFlightWrite{},
	}
}

// receiptKeyDigest hashes the canonical request parameters so a long URL or
// notes value cannot overflow the receipt file or its JSON escaping.
func receiptKeyDigest(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// keyMatches accepts both a current digest key and a legacy plaintext key
// written before keys were hashed.
func keyMatches(stored, plainKey string) bool {
	return stored == plainKey || stored == receiptKeyDigest(plainKey)
}

func validDraftID(id string) error {
	if id == "" || len(id) > maxDraftIDLen || !utf8.ValidString(id) || hasUnsafeRune(id) {
		return errors.New("a Pinboard draft id of at most 118 characters is required")
	}
	return nil
}

func resolveWriteStorePath(dir string) (string, error) {
	if dir == "" {
		return "", nil
	}
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", errors.New("Pinboard data directory must be a real directory")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if info, err := os.Lstat(dir); err != nil {
		return "", err
	} else if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", errors.New("Pinboard data directory must be a real directory")
	}
	return filepath.Join(dir, "write-receipts.json"), nil
}

func openWriteStore(dir string) (*writeStore, error) {
	path, err := resolveWriteStorePath(dir)
	if err != nil {
		return nil, err
	}
	if path == "" {
		return newWriteStore(""), nil
	}
	s := newWriteStore(path)
	linfo, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return nil, errInvalidReceipts
	}
	if linfo.Size() > maxReceiptFile {
		return nil, errInvalidReceipts
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	finfo, err := f.Stat()
	if err != nil {
		return nil, err
	}
	// Unconditional SameFile closes the Lstat->Open TOCTOU window even when
	// sizes happen to match.
	if !finfo.Mode().IsRegular() || !os.SameFile(linfo, finfo) {
		return nil, errInvalidReceipts
	}
	data, err := io.ReadAll(io.LimitReader(f, maxReceiptFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxReceiptFile {
		return nil, errInvalidReceipts
	}
	entries, err := decodeReceipts(data)
	if err != nil {
		return nil, errInvalidReceipts
	}
	if len(entries) > maxReceipts {
		return nil, errInvalidReceipts
	}
	for id, r := range entries {
		if validRequestID(id) != nil || strings.TrimSpace(r.Key) == "" ||
			len(r.Key) > maxReceiptFile || (r.Status != "pending" && r.Status != "done") {
			return nil, errInvalidReceipts
		}
	}
	s.entries = entries
	return s, nil
}

// decodeReceipts enforces a single case-sensitive root object and exact,
// duplicate-free fields on every nested receipt.
func decodeReceipts(data []byte) (map[string]writeReceipt, error) {
	if err := checkStrictJSONObject(data, maxReceiptFile, true); err != nil {
		return nil, err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil || raw == nil {
		return nil, errStrictJSON
	}
	entries := make(map[string]writeReceipt, len(raw))
	for id, value := range raw {
		var r writeReceipt
		if err := decodeStrictObject(value, maxReceiptFile, &r, true,
			"key", "status", "started_at", "text"); err != nil {
			return nil, err
		}
		entries[id] = r
	}
	return entries, nil
}

// commitCtx runs fn at most once per request_id while releasing the global
// lock across network I/O. Same id + same key merges overlapping callers on
// the leader and honors waiter context cancellation; same id + a different key
// fails immediately; distinct ids proceed concurrently.
func (s *writeStore) commitCtx(ctx context.Context, id, key string, fn func() (string, error)) (string, bool, error) {
	if s == nil {
		return "", false, errStoreUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validRequestID(id); err != nil {
		return "", false, err
	}
	if strings.TrimSpace(key) == "" || len(key) > maxArgsBytes {
		return "", false, errors.New("write receipt key is invalid")
	}
	if fn == nil {
		return "", false, errors.New("write operation is missing")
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
		onWait := s.onWait
		s.mu.Unlock()
		if flight.key != digest {
			return "", false, errReceiptMismatch
		}
		text, err := waitFlight(ctx, flight, onWait)
		return text, true, err
	}
	if old, ok := s.entries[id]; ok {
		s.mu.Unlock()
		if !keyMatches(old.Key, key) {
			return "", false, errReceiptMismatch
		}
		if old.Status == "done" {
			return old.Text, true, nil
		}
		return "", false, errUnknownOutcome
	}
	if len(s.entries) >= maxReceipts {
		s.mu.Unlock()
		return "", false, errReceiptsFull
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

	resultCh := make(chan callResult, 1)
	go func() {
		text, err, panicked := runWrite(fn)
		resultCh <- callResult{text: text, err: err, panicked: panicked}
	}()
	go s.finish(id, flight, pending, resultCh)

	text, err := waitFlight(ctx, flight, nil)
	// The leader performed the first write, so it always reports
	// replayed=false; merged waiters and done-cache hits report true.
	return text, false, err
}

// runWrite executes the remote write outside the store lock and recovers a
// panic so a failing extension call cannot crash the process or leave waiters
// blocked forever.
func runWrite(fn func() (string, error)) (text string, err error, panicked bool) {
	defer func() {
		if r := recover(); r != nil {
			panicked = true
			err = errUnknownOutcome
		}
	}()
	text, err = fn()
	return text, err, false
}

func (s *writeStore) finish(id string, flight *inFlightWrite, pending writeReceipt, resultCh <-chan callResult) {
	res := <-resultCh
	s.mu.Lock()
	defer s.mu.Unlock()
	defer close(flight.done)

	if res.panicked || res.err != nil {
		if res.panicked {
			flight.panicked = true
		}
		var pre preWriteErr
		if res.err != nil && errors.As(res.err, &pre) {
			delete(s.entries, id)
			if werr := s.write(); werr != nil {
				// Keep memory aligned with the on-disk pending receipt if cleanup fails.
				s.entries[id] = pending
			}
			flight.err = pre.err
		} else if res.panicked {
			// runWrite already normalized the panic to errUnknownOutcome; do not
			// wrap it a second time and duplicate the message.
			flight.err = errUnknownOutcome
		} else {
			// Preserve the remote error chain for errors.Is/errors.As callers.
			flight.err = fmt.Errorf("%w: %w", errUnknownOutcome, res.err)
		}
	} else {
		s.entries[id] = writeReceipt{Key: pending.Key, Status: "done", StartedAt: pending.StartedAt, Text: res.text}
		if werr := s.write(); werr != nil {
			// Roll memory back to pending so it stays aligned with the disk state.
			s.entries[id] = pending
			flight.err = fmt.Errorf("the Pinboard change may have completed; inspect it before retrying: %w", werr)
		} else {
			flight.text = res.text
		}
	}
	if s.inflight[id] == flight {
		delete(s.inflight, id)
	}
}

func waitFlight(ctx context.Context, flight *inFlightWrite, onWait func()) (string, error) {
	select {
	case <-flight.done:
		if flight.panicked || flight.err != nil {
			return "", flight.err
		}
		return flight.text, nil
	default:
	}
	if onWait != nil {
		onWait()
	}
	select {
	case <-flight.done:
		if flight.panicked || flight.err != nil {
			return "", flight.err
		}
		return flight.text, nil
	case <-ctx.Done():
		// Cancelling a waiter ends only that waiter's wait; the leader's write
		// and other waiters are untouched.
		return "", ctx.Err()
	}
}

func (s *writeStore) write() error {
	if s.path == "" && s.writeFn == nil {
		return nil
	}
	if s.path != "" {
		if info, err := os.Lstat(s.path); err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
				return errInvalidReceipts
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
		return errors.New("Pinboard write receipts exceed maximum size")
	}
	if s.writeFn != nil {
		return s.writeFn(s.path, data)
	}
	return pluginkit.WriteFileAtomic(s.path, data, 0o600)
}
