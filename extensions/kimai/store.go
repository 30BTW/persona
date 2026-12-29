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
	maxRequestIDBytes = 128
	uiCreatePrefix    = "ui-create:"
	uiStopPrefix      = "ui-stop:"
	// maxDraftIDLen leaves room for the longest UI request-id prefix so a page
	// state can never grow the persisted request id past maxRequestIDBytes and
	// make the next store open fail.
	maxDraftIDLen       = maxRequestIDBytes - len(uiCreatePrefix)
	maxReceiptEntries   = 256
	maxReceiptBytes     = 2 << 20
	backgroundWriteWait = 30 * time.Second
)

var (
	errInvalidRequestID = errors.New("actions.do needs a nonempty request_id of at most 128 characters")
	errReceiptMismatch  = errors.New("request_id was already used for different Kimai parameters")
	errOutcomeUnknown   = errors.New("the previous Kimai change has an unknown outcome; inspect it before retrying")
	errHistoryFull      = errors.New("Kimai write receipt history is full; preserve it before more changes")
	errStoreUnavailable = errors.New("Kimai write receipt store is unavailable")
	errReceiptInvalid   = errors.New("Kimai write receipts are invalid; preserve and inspect the extension data")
	errReceiptPath      = errors.New("Kimai write receipt path is unsafe")
)

func validRequestID(id string) error {
	if id == "" || len(id) > maxRequestIDBytes || strings.TrimSpace(id) != id ||
		!utf8.ValidString(id) || hasUnsafeRune(id) {
		return errInvalidRequestID
	}
	return nil
}

// validDraftID reports whether a page draft id is safe to prefix into a
// request id. An empty id is allowed for states that are not write actions.
func validDraftID(id string) bool {
	if id == "" {
		return true
	}
	return utf8.ValidString(id) && len(id) <= maxDraftIDLen && !hasUnsafeRune(id)
}

// receiptKeyDigest bounds the persisted key: argument JSON can contain a long
// description or repeated whitespace.
func receiptKeyDigest(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// receiptKeyMatches accepts the current digest and plaintext keys written by
// older versions, so existing receipts keep replaying.
func receiptKeyMatches(stored, digest, legacyKey string) bool {
	return stored == digest || (legacyKey != "" && stored == legacyKey)
}

type writeReceipt struct {
	Key       string    `json:"key"`
	Status    string    `json:"status"`
	StartedAt time.Time `json:"started_at"`
	Text      string    `json:"text,omitempty"`
}

// preWriteErr marks a failure raised before any remote write was sent. The
// pending receipt is removed so the request id stays reusable.
type preWriteErr struct{ err error }

func (e preWriteErr) Error() string { return e.err.Error() }
func (e preWriteErr) Unwrap() error { return e.err }

func asPreWriteErr(err error) error {
	if err == nil {
		return nil
	}
	return preWriteErr{err: err}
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
	// writeFn is a deterministic test seam for forcing a persist failure.
	writeFn func(path string, data []byte) error
	// onWait is copied under the lock and invoked outside it before parking;
	// it is a test synchronization hook.
	onWait func()
}

func newWriteStore(path string) *writeStore {
	return &writeStore{
		path:     path,
		entries:  map[string]writeReceipt{},
		inflight: map[string]*inFlightWrite{},
	}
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
	s := newWriteStore(path)

	info, err := os.Lstat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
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
		return nil, errReceiptInvalid
	}
	if finfo.Size() > maxReceiptBytes {
		return nil, errReceiptInvalid
	}
	data, err := io.ReadAll(io.LimitReader(f, maxReceiptBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxReceiptBytes {
		return nil, errReceiptInvalid
	}
	// Root map keys are request ids and stay case-sensitive; duplicate keys and
	// folded nested fields are rejected.
	if err := checkStrictJSONObject(data, maxReceiptBytes, true); err != nil {
		return nil, errReceiptInvalid
	}
	var rawEntries map[string]json.RawMessage
	if err := json.Unmarshal(data, &rawEntries); err != nil || rawEntries == nil {
		return nil, errReceiptInvalid
	}
	if len(rawEntries) > maxReceiptEntries {
		return nil, errReceiptInvalid
	}
	entries := make(map[string]writeReceipt, len(rawEntries))
	for id, raw := range rawEntries {
		if err := validRequestID(id); err != nil {
			return nil, errReceiptInvalid
		}
		if err := decodeStrictObject(raw, maxReceiptBytes, &writeReceipt{}, true,
			"key", "status", "started_at", "text"); err != nil {
			return nil, errReceiptInvalid
		}
		var receipt writeReceipt
		if err := json.Unmarshal(raw, &receipt); err != nil {
			return nil, errReceiptInvalid
		}
		if strings.TrimSpace(receipt.Key) == "" ||
			(receipt.Status != "pending" && receipt.Status != "done") {
			return nil, errReceiptInvalid
		}
		entries[id] = receipt
	}
	s.entries = entries
	return s, nil
}

// commitCtx runs fn at most once per request id. The global lock is released
// across network I/O: distinct ids proceed concurrently, same id + same key
// coalesces overlapping callers onto one leader, and same id + different key
// conflicts immediately. Waiter cancellation stops only that wait.
func (s *writeStore) commitCtx(
	ctx context.Context,
	id, key string,
	fn func(context.Context) (string, error),
) (text string, replayed bool, err error) {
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
		return "", false, errors.New("write receipt key is required")
	}
	if len(key) > maxArgsBytes {
		return "", false, errHistoryFull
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
		text, err = waitFlight(ctx, flight, onWait)
		return text, true, err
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
	if err := s.writeLocked(); err != nil {
		delete(s.entries, id)
		s.mu.Unlock()
		return "", false, err
	}
	flight := &inFlightWrite{key: digest, done: make(chan struct{})}
	s.inflight[id] = flight
	s.mu.Unlock()

	go s.run(ctx, id, flight, fn)

	text, err = waitFlight(ctx, flight, nil)
	return text, false, err
}

// run executes the external write outside the store lock on a detached,
// bounded context so cancelling the leader request cannot abort the shared
// write. A panic is recovered and always wakes waiters.
func (s *writeStore) run(parent context.Context, id string, flight *inFlightWrite, fn func(context.Context) (string, error)) {
	bgCtx, cancel := context.WithTimeout(context.WithoutCancel(parent), backgroundWriteWait)
	defer cancel()

	text, err, panicked := func() (text string, err error, panicked bool) {
		defer func() {
			if recovered := recover(); recovered != nil {
				panicked = true
				err = errOutcomeUnknown
			}
		}()
		text, callErr := fn(bgCtx)
		return text, callErr, false
	}()

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inflight[id] == flight {
		delete(s.inflight, id)
	}
	switch {
	case panicked:
		flight.err = errOutcomeUnknown
	case err != nil:
		var pre preWriteErr
		if errors.As(err, &pre) {
			// No remote write was sent: remove the pending receipt so the
			// request id remains reusable after the transient read failure.
			pending := s.entries[id]
			delete(s.entries, id)
			if werr := s.writeLocked(); werr != nil {
				// Keep memory aligned with the still-present on-disk pending.
				s.entries[id] = pending
				flight.err = fmt.Errorf("%w: %w", errOutcomeUnknown, werr)
			} else {
				flight.err = pre.err
			}
			break
		}
		// The write may have reached Kimai: preserve the chain and keep the
		// pending receipt so a retry cannot duplicate it blindly.
		flight.err = fmt.Errorf("%w: %w", errOutcomeUnknown, err)
	default:
		previous := s.entries[id]
		s.entries[id] = writeReceipt{
			Key:       flight.key,
			Status:    "done",
			StartedAt: previous.StartedAt,
			Text:      text,
		}
		if werr := s.writeLocked(); werr != nil {
			// Roll memory back to the pending receipt already on disk so the two
			// never diverge into a false done state.
			s.entries[id] = previous
			flight.err = fmt.Errorf("the Kimai change may have completed; inspect it before retrying: %w", werr)
		} else {
			flight.text = text
		}
	}
	close(flight.done)
}

func waitFlight(ctx context.Context, flight *inFlightWrite, onWait func()) (string, error) {
	select {
	case <-flight.done:
		return flight.text, flight.err
	default:
	}
	if onWait != nil {
		onWait()
	}
	select {
	case <-flight.done:
		return flight.text, flight.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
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
		return errReceiptInvalid
	}
	if s.writeFn != nil {
		return s.writeFn(s.path, data)
	}
	return pluginkit.WriteFileAtomic(s.path, data, 0o600)
}
