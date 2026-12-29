package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/pluginkit"
)

const (
	maxReceiptEntries       = 256
	maxReceiptFileBytes     = 2 << 20
	maxRequestIDBytes       = 128
	maxReceiptTextBytes     = 4096
	maxReceiptTextJSONBytes = 6144
)

type writeReceipt struct {
	Key       string    `json:"key"`
	Status    string    `json:"status"`
	StartedAt time.Time `json:"started_at"`
	Text      string    `json:"text,omitempty"`
}

func (r writeReceipt) matches(key, legacyKey string) bool {
	if r.Key == key {
		return true
	}
	return legacyKey != "" && r.Key == legacyKey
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

func (w *inflightWrite) matches(key, legacyKey string) bool {
	if w.key == key {
		return true
	}
	if legacyKey != "" && (w.key == legacyKey || w.legacyKey == legacyKey) {
		return true
	}
	return w.legacyKey != "" && w.legacyKey == key
}

type writeStore struct {
	mu       sync.Mutex
	path     string
	entries  map[string]writeReceipt
	inflight map[string]*inflightWrite
	persist  func(path string, data []byte) error
}

func newWriteStore(path string) *writeStore {
	return &writeStore{
		path:     path,
		entries:  map[string]writeReceipt{},
		inflight: map[string]*inflightWrite{},
	}
}

func validRequestID(id string) error {
	if len(id) == 0 || len(id) > maxRequestIDBytes || strings.TrimSpace(id) == "" || !utf8.ValidString(id) {
		return errors.New("actions.do needs a nonempty request_id of at most 128 characters")
	}
	for _, r := range id {
		if unicode.IsControl(r) || isBiDiControl(r) {
			return errors.New("request_id contains unsupported control characters")
		}
	}
	return nil
}

func hashReceiptKey(rawKey string) string {
	sum := sha256.Sum256([]byte(rawKey))
	return hex.EncodeToString(sum[:])
}

// redactStoreError removes the host paths from a storage error, so an error shown to people or written to a log never
// names a path on the host. It redacts the given paths, the paths carried by *fs.PathError and *os.LinkError, and
// their non-root ancestors. All path forms are deduplicated and replaced longest first in a single pass, so a shorter
// ancestor cannot hide part of a longer path and replaced text is never scanned again.
func redactStoreError(err error, paths ...string) error {
	if err == nil {
		return nil
	}
	candidates := make([]string, 0, len(paths)+6)
	candidates = append(candidates, paths...)
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		candidates = append(candidates, pathErr.Path)
	}
	var linkErr *os.LinkError
	if errors.As(err, &linkErr) {
		candidates = append(candidates, linkErr.Old, linkErr.New)
	}
	forms := map[string]struct{}{}
	for _, p := range candidates {
		for _, candidate := range storePathWithAncestors(p) {
			addStorePathForms(forms, candidate)
		}
	}
	if len(forms) == 0 {
		return err
	}
	ordered := make([]string, 0, len(forms))
	for form := range forms {
		ordered = append(ordered, form)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if len(ordered[i]) != len(ordered[j]) {
			return len(ordered[i]) > len(ordered[j])
		}
		return ordered[i] < ordered[j]
	})
	pairs := make([]string, 0, 2*len(ordered))
	for _, form := range ordered {
		pairs = append(pairs, form, "[redacted path]")
	}
	msg := strings.NewReplacer(pairs...).Replace(err.Error())
	if msg == err.Error() {
		return err
	}
	return errors.New(msg)
}

// storePathWithAncestors is p and each non-root ancestor of it, walking with filepath.Dir and, off Windows, also over
// backslashes so a Windows style path in an error or test is redacted on every host.
func storePathWithAncestors(p string) []string {
	if p == "" || isRootStorePath(p) {
		return nil
	}
	var out []string
	add := func(candidate string) {
		for _, value := range []string{candidate, filepath.Clean(candidate)} {
			if value != "" && !isRootStorePath(value) {
				out = append(out, value)
			}
		}
	}
	add(p)
	for cur := filepath.Clean(p); !isRootStorePath(cur); {
		next := filepath.Dir(cur)
		if next == cur || isRootStorePath(next) {
			break
		}
		add(next)
		cur = next
	}
	if filepath.Separator != '\\' && strings.Contains(p, `\`) {
		cur := p
		for {
			trimmed := strings.TrimRight(cur, `\/`)
			if trimmed == "" || isRootStorePath(trimmed) {
				break
			}
			idx := strings.LastIndexAny(trimmed, `\/`)
			if idx < 0 {
				break
			}
			parent := trimmed[:idx]
			if parent == "" || isRootStorePath(parent) {
				break
			}
			add(parent)
			cur = parent
		}
	}
	return out
}

func isRootStorePath(p string) bool {
	if p == "" || p == "." || p == "/" || p == `\` || p == string(filepath.Separator) {
		return true
	}
	if len(p) == 2 && p[1] == ':' && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) {
		return true
	}
	if len(p) == 3 && p[1] == ':' && (p[2] == '/' || p[2] == '\\') && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) {
		return true
	}
	vol := filepath.VolumeName(p)
	return vol != "" && (p == vol || p == vol+`\` || p == vol+"/")
}

func addStorePathForms(forms map[string]struct{}, p string) {
	clean := filepath.Clean(p)
	for _, form := range []string{
		p,
		clean,
		filepath.ToSlash(p),
		filepath.ToSlash(clean),
		strings.ReplaceAll(p, `\`, `/`),
		strings.ReplaceAll(clean, `\`, `/`),
		strings.ReplaceAll(p, `\`, `\\`),
		strings.ReplaceAll(clean, `\`, `\\`),
	} {
		if form == "" || len(form) < 2 || isRootStorePath(form) {
			continue
		}
		forms[form] = struct{}{}
	}
}

func openWriteStore(dir string) (*writeStore, error) {
	if dir == "" {
		return newWriteStore(""), nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, redactStoreError(err, dir)
	}
	path, err := pluginkit.JoinUnder(dir, "write-receipts.json")
	if err != nil {
		return nil, errors.New("GitLab write receipts path is invalid")
	}
	s := newWriteStore(path)
	lstatInfo, err := os.Lstat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, redactStoreError(err, s.path, dir)
	}
	if lstatInfo.Mode()&os.ModeSymlink != 0 || !lstatInfo.Mode().IsRegular() {
		return nil, errors.New("GitLab write receipts path must be a regular file")
	}
	if lstatInfo.Size() > maxReceiptFileBytes {
		return nil, errors.New("GitLab write receipts are invalid")
	}
	f, err := os.Open(s.path)
	if err != nil {
		return nil, redactStoreError(err, s.path, dir)
	}
	defer f.Close()
	fstatInfo, err := f.Stat()
	if err != nil {
		return nil, redactStoreError(err, s.path, dir)
	}
	if !fstatInfo.Mode().IsRegular() || !os.SameFile(lstatInfo, fstatInfo) {
		return nil, errors.New("GitLab write receipts path must be a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxReceiptFileBytes+1))
	if err != nil {
		return nil, redactStoreError(err, s.path, dir)
	}
	if len(data) > maxReceiptFileBytes {
		return nil, errors.New("GitLab write receipts are invalid")
	}
	if _, err := validateJSONObject(data, maxReceiptFileBytes, false, false, true); err != nil {
		return nil, errors.New("GitLab write receipts are invalid")
	}
	if err := json.Unmarshal(data, &s.entries); err != nil || s.entries == nil || len(s.entries) > maxReceiptEntries {
		return nil, errors.New("GitLab write receipts are invalid")
	}
	for id, r := range s.entries {
		if validRequestID(id) != nil || strings.TrimSpace(r.Key) == "" || (r.Status != "pending" && r.Status != "done") {
			return nil, errors.New("invalid write receipt")
		}
	}
	return s, nil
}

func (s *writeStore) lookupLocked(id, key, legacyKey string) (text string, replayed bool, err error, found bool) {
	old, ok := s.entries[id]
	if !ok {
		return "", false, nil, false
	}
	if !old.matches(key, legacyKey) {
		return "", false, errors.New("request_id was already used for different GitLab parameters"), true
	}
	if old.Status == "done" {
		return old.Text, true, nil, true
	}
	return "", false, errors.New("the previous GitLab change has an unknown outcome; inspect it before retrying"), true
}

func waitInflight(ctx context.Context, call *inflightWrite) (string, bool, error) {
	if ctx == nil {
		<-call.done
		return call.text, call.err == nil, call.err
	}
	select {
	case <-call.done:
		return call.text, call.err == nil, call.err
	default:
	}
	select {
	case <-call.done:
		return call.text, call.err == nil, call.err
	case <-ctx.Done():
		return "", false, ctx.Err()
	}
}

func waitLeader(ctx context.Context, call *inflightWrite) (string, bool, error) {
	select {
	case <-call.done:
		if call.panicked {
			panic(call.panicVal)
		}
		return call.text, false, call.err
	default:
	}
	if ctx == nil {
		<-call.done
		if call.panicked {
			panic(call.panicVal)
		}
		return call.text, false, call.err
	}
	select {
	case <-call.done:
		if call.panicked {
			panic(call.panicVal)
		}
		return call.text, false, call.err
	case <-ctx.Done():
		return "", false, ctx.Err()
	}
}

func (s *writeStore) runInflight(id string, call *inflightWrite, pending writeReceipt, fn func() (string, error)) {
	settled := false
	defer func() {
		if r := recover(); r != nil {
			s.mu.Lock()
			if s.inflight[id] == call {
				delete(s.inflight, id)
			}
			call.panicked = true
			call.panicVal = r
			call.err = errors.New("GitLab change outcome is unknown; inspect it before retrying")
			close(call.done)
			s.mu.Unlock()
			settled = true
		} else if !settled {
			s.mu.Lock()
			if s.inflight[id] == call {
				delete(s.inflight, id)
			}
			call.err = errors.New("GitLab change outcome is unknown; inspect it before retrying")
			close(call.done)
			s.mu.Unlock()
		}
	}()

	text, fnErr := fn()

	s.mu.Lock()
	var outText string
	var outErr error
	if fnErr != nil {
		outErr = fmt.Errorf("GitLab change outcome is unknown; inspect it before retrying: %w", fnErr)
	} else {
		storedText := clipReceiptText(text)
		s.entries[id] = writeReceipt{Key: pending.Key, Status: "done", StartedAt: time.Now().UTC(), Text: storedText}
		if err := s.writeLocked(); err != nil {
			s.entries[id] = pending
			outErr = fmt.Errorf("the GitLab change may have completed; inspect it before retrying: %w", err)
		} else {
			outText = storedText
		}
	}
	call.text = outText
	call.err = outErr
	if s.inflight[id] == call {
		delete(s.inflight, id)
	}
	settled = true
	close(call.done)
	s.mu.Unlock()
}

// commitWithKeys executes fn at most once per request_id. Distinct request_ids execute outside the mutex so
// remote I/O never blocks unrelated actions, while concurrent duplicates for the same request_id wait in flight
// and reuse the first result per connector protocol v2.
func (s *writeStore) commitWithKeys(ctx context.Context, id, key, legacyKey string, preflight func() error, fn func() (string, error)) (string, bool, error) {
	if err := validRequestID(id); err != nil {
		return "", false, err
	}
	if strings.TrimSpace(key) == "" {
		return "", false, errors.New("write receipt key must be nonempty")
	}
	if fn == nil {
		return "", false, errors.New("write action handler is missing")
	}

	s.mu.Lock()
	if s.entries == nil {
		s.entries = map[string]writeReceipt{}
	}
	if s.inflight == nil {
		s.inflight = map[string]*inflightWrite{}
	}
	if call, ok := s.inflight[id]; ok {
		if !call.matches(key, legacyKey) {
			s.mu.Unlock()
			return "", false, errors.New("request_id was already used for different GitLab parameters")
		}
		s.mu.Unlock()
		return waitInflight(ctx, call)
	}
	if text, replayed, err, found := s.lookupLocked(id, key, legacyKey); found {
		s.mu.Unlock()
		return text, replayed, err
	}
	if len(s.entries) >= maxReceiptEntries {
		s.mu.Unlock()
		return "", false, errors.New("GitLab write receipt history is full; preserve it before more changes")
	}
	s.mu.Unlock()

	if preflight != nil {
		if err := preflight(); err != nil {
			return "", false, err
		}
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return "", false, err
		}
	}

	s.mu.Lock()
	if call, ok := s.inflight[id]; ok {
		if !call.matches(key, legacyKey) {
			s.mu.Unlock()
			return "", false, errors.New("request_id was already used for different GitLab parameters")
		}
		s.mu.Unlock()
		return waitInflight(ctx, call)
	}
	if text, replayed, err, found := s.lookupLocked(id, key, legacyKey); found {
		s.mu.Unlock()
		return text, replayed, err
	}
	if len(s.entries) >= maxReceiptEntries {
		s.mu.Unlock()
		return "", false, errors.New("GitLab write receipt history is full; preserve it before more changes")
	}
	pending := writeReceipt{Key: key, Status: "pending", StartedAt: time.Now().UTC()}
	s.entries[id] = pending
	if err := s.writeLocked(); err != nil {
		delete(s.entries, id)
		s.mu.Unlock()
		return "", false, err
	}
	call := &inflightWrite{key: key, legacyKey: legacyKey, done: make(chan struct{})}
	s.inflight[id] = call
	s.mu.Unlock()

	go s.runInflight(id, call, pending, fn)
	return waitLeader(ctx, call)
}

func (s *writeStore) commit(id, key string, fn func() (string, error)) (string, error) {
	if strings.TrimSpace(key) == "" {
		return "", errors.New("write receipt key must be nonempty")
	}
	text, _, err := s.commitWithKeys(context.Background(), id, hashReceiptKey(key), key, nil, fn)
	return text, err
}

func (s *writeStore) writeLocked() error {
	if s.path == "" {
		return nil
	}
	if info, err := os.Lstat(s.path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return errors.New("GitLab write receipts path must be a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return redactStoreError(err, s.path, filepath.Dir(s.path))
	}
	data, err := json.Marshal(s.entries)
	if err != nil {
		return err
	}
	if len(data) > maxReceiptFileBytes {
		return errors.New("GitLab write receipts exceed maximum size")
	}
	if s.persist != nil {
		return redactStoreError(s.persist(s.path, data), s.path, filepath.Dir(s.path))
	}
	return redactStoreError(pluginkit.WriteFileAtomic(s.path, data, 0o600), s.path, filepath.Dir(s.path))
}

func clipReceiptText(text string) string {
	out := clipBytesUTF8(text, maxReceiptTextBytes)
	raw, err := json.Marshal(out)
	if err != nil || len(raw) <= maxReceiptTextJSONBytes {
		return out
	}
	lo, hi := 0, len(out)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		cand := clipBytesUTF8(out, mid)
		if b, merr := json.Marshal(cand); merr == nil && len(b) <= maxReceiptTextJSONBytes {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return clipBytesUTF8(out, lo)
}

func clipBytesUTF8(text string, maxBytes int) string {
	if len(text) <= maxBytes {
		return text
	}
	const ellipsis = "…"
	limit := max(0, maxBytes-len(ellipsis))
	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + ellipsis
}
