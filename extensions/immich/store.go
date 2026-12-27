package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/pluginkit"
)

const (
	maxReceipts           = 256
	maxReceiptFile        = 2 << 20
	maxRequestIDBytes     = 128
	favoriteRequestPrefix = "ui-favorite:"
	// The UI builds request ids as favoriteRequestPrefix + draft id; the draft
	// budget leaves room for that prefix so a state can never grow the id past
	// maxRequestIDBytes and lock the store on the next open.
	maxDraftIDLen = maxRequestIDBytes - len(favoriteRequestPrefix)
	// maxDraftIDBytes is the descriptive alias used in the audit checklist.
	maxDraftIDBytes = maxDraftIDLen
)

// uiFavoritePrefix is the UI request-id prefix, kept as an explicit alias.
const uiFavoritePrefix = favoriteRequestPrefix

var (
	errInvalidRequestID = errors.New("actions.do needs a nonempty request_id of at most 128 characters")
	errReceiptMismatch  = errors.New("request_id was already used for different Immich parameters")
	errUnknownOutcome   = errors.New("the previous Immich change has an unknown outcome; inspect it before retrying")
	errReceiptsFull     = errors.New("Immich write receipt history is full; preserve it before more changes")
	errStoreUnavailable = errors.New("Immich write receipt store is unavailable")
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

func validRequestID(id string) error {
	if len(id) == 0 || len(id) > maxRequestIDBytes || strings.TrimSpace(id) == "" || !utf8.ValidString(id) {
		return errInvalidRequestID
	}
	for _, r := range id {
		if unicode.IsControl(r) || isBiDiControl(r) {
			return errors.New("actions.do request_id contains unsupported control characters")
		}
	}
	return nil
}

func validDraftID(id string) error {
	if len(id) == 0 || len(id) > maxDraftIDLen || strings.TrimSpace(id) != id || !utf8.ValidString(id) {
		return errors.New("an asset favorite draft is required")
	}
	for _, r := range id {
		if unicode.IsSpace(r) || unicode.IsControl(r) || isBiDiControl(r) {
			return errors.New("draft ID contains unsupported characters")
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
			return nil, errors.New("Immich data directory must be a real directory")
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
		return nil, errors.New("Immich data directory must be a real directory")
	}
	path, err := pluginkit.JoinUnder(dir, "write-receipts.json")
	if err != nil {
		return nil, errors.New("Immich write receipts path is invalid")
	}
	s := newWriteStore(path)
	linfo, err := os.Lstat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return nil, errors.New("Immich write receipts path must be a regular file")
	}
	if linfo.Size() > maxReceiptFile {
		return nil, errors.New("Immich write receipts are invalid")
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
		return nil, errors.New("Immich write receipts path must be a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxReceiptFile+1))
	if err != nil {
		return nil, err
	}
	// Top-level map keys are case-sensitive request ids; nested receipt fields
	// are duplicate-checked with Unicode simple folding.
	if len(data) > maxReceiptFile || checkStrictJSONObject(data, maxReceiptFile, false, false) != nil ||
		json.Unmarshal(data, &s.entries) != nil || s.entries == nil {
		return nil, errors.New("Immich write receipts are invalid")
	}
	if len(s.entries) > maxReceipts {
		return nil, errors.New("invalid write receipt")
	}
	for id, r := range s.entries {
		if validRequestID(id) != nil || strings.TrimSpace(r.Key) == "" ||
			(r.Status != "pending" && r.Status != "done") {
			return nil, errors.New("invalid write receipt")
		}
	}
	return s, nil
}

// commit is the context-free wrapper retained for callers that do not need cancellation.
func (s *writeStore) commit(id, key string, fn func() (string, error)) (string, error) {
	text, _, err := s.commitCtx(context.Background(), id, key, fn)
	return text, err
}

// commitCtx runs fn at most once per request_id while releasing the global
// lock across network I/O. Same id + same key merges overlapping callers on the
// leader and honors waiter context cancellation; same id + different key fails
// immediately; distinct ids proceed concurrently.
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
	if strings.TrimSpace(key) == "" {
		return "", false, errors.New("write receipt key must be nonempty")
	}
	if len(key) > maxArgsBytes {
		return "", false, errReceiptsFull
	}
	if fn == nil {
		return "", false, errors.New("write operation is missing")
	}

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
		if flight.key != key {
			return "", false, errReceiptMismatch
		}
		text, err := waitFlight(ctx, flight, onWait)
		return text, true, err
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
	if len(s.entries) >= maxReceipts {
		s.mu.Unlock()
		return "", false, errReceiptsFull
	}
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return "", false, err
	}
	pending := writeReceipt{Key: key, Status: "pending", StartedAt: time.Now().UTC()}
	s.entries[id] = pending
	if err := s.write(); err != nil {
		delete(s.entries, id)
		s.mu.Unlock()
		return "", false, err
	}
	flight := &inFlightWrite{key: key, done: make(chan struct{})}
	s.inflight[id] = flight
	s.mu.Unlock()

	resultCh := make(chan callResult, 1)
	go func() {
		text, err, panicked := runWrite(fn)
		resultCh <- callResult{text: text, err: err, panicked: panicked}
	}()
	go s.finish(id, flight, pending, resultCh)

	text, err := waitFlight(ctx, flight, nil)
	// The leader performed the first write, so it reports replayed=false; only
	// overlapping waiters and done-cache hits report true.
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
		} else {
			flight.err = fmt.Errorf("%w: %v", errUnknownOutcome, res.err)
		}
	} else {
		s.entries[id] = writeReceipt{Key: pending.Key, Status: "done", StartedAt: pending.StartedAt, Text: res.text}
		if werr := s.write(); werr != nil {
			// Roll memory back to pending so it stays aligned with the disk state.
			s.entries[id] = pending
			flight.err = fmt.Errorf("the Immich change may have completed; inspect it before retrying: %w", werr)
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
				return errors.New("Immich write receipts path must be a regular file")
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
		return errors.New("Immich write receipts exceed maximum size")
	}
	if s.writeFn != nil {
		return s.writeFn(s.path, data)
	}
	return pluginkit.WriteFileAtomic(s.path, data, 0o600)
}
