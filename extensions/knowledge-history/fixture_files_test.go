package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	HistoryDirName  = "history"
	HistoryLockName = "run.lock"
	// LeaseStale is how old a lease's heartbeat may be before another process takes the import over: a page
	// takes seconds, a rest is waited in steps that renew it, so ten minutes without one means its process is gone.
	LeaseStale = 10 * time.Minute
)

func Dir(data string) string { return filepath.Join(data, HistoryDirName) }

// writeJSONFile writes v as JSON to path atomically (a temporary file renamed over it), 0600, its directory 0700.
func marshalJSONFile(v any) ([]byte, error) {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

func writeJSONFile(path string, v any) error {
	raw, err := marshalJSONFile(v)
	if err != nil {
		return err
	}
	return writeFileAtomic(path, raw)
}

// writeJSONFileIfChanged writes v only when its canonical encoding differs from raw, the file contents previously
// read. It returns whether it wrote. Status updates that leave every value unchanged therefore avoid an atomic
// replace and its fsync.
func writeJSONFileIfChanged(path string, raw []byte, v any) (bool, error) {
	out, err := marshalJSONFile(v)
	if err != nil {
		return false, err
	}
	if raw != nil && bytes.Equal(raw, out) {
		return false, nil
	}
	if err := writeFileAtomic(path, out); err != nil {
		return false, err
	}
	return true, nil
}

func writeFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(0o600)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

// readJSONFile reads path into v; false when there is no such file.
func readJSONFile(path string, v any) (bool, error) {
	_, ok, err := readJSONFileRaw(path, v)
	return ok, err
}

// readJSONFileRaw also returns the untouched bytes, so a read-modify-write cycle can skip an unchanged write.
func readJSONFileRaw(path string, v any) (raw []byte, ok bool, err error) {
	raw, err = os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return nil, false, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return raw, true, nil
}

// ---- the lock ----
func appendLog(data string, zone *time.Location, l logLine) error {
	if zone == nil {
		zone = time.UTC
	}
	l.At = l.At.UTC()
	l.historyReason = l.historyReason.logged()
	raw, err := json.Marshal(l)
	if err != nil {
		return err
	}
	dir := Dir(data)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, "log-"+l.At.In(zone).Format("2006-01-02")+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(raw, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

var logKeyMu sync.Mutex

// logKey is the key the log hashes chat ids with, made once (32 random bytes, 0600).
func logKey(data string) ([]byte, error) {
	logKeyMu.Lock()
	defer logKeyMu.Unlock()
	path := filepath.Join(Dir(data), "log.key")
	if raw, err := os.ReadFile(path); err == nil && len(raw) >= 32 {
		return raw, nil
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".log.key.*.tmp")
	if err != nil {
		return nil, err
	}
	tmp := f.Name()
	_, werr := f.Write(key)
	if werr == nil {
		werr = f.Chmod(0o600)
	}
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(tmp)
		return nil, werr
	}
	linkErr := os.Link(tmp, path)
	_ = os.Remove(tmp)
	if linkErr == nil {
		return key, nil
	}
	if errors.Is(linkErr, fs.ErrExist) {
		if raw, err := os.ReadFile(path); err == nil && len(raw) >= 32 {
			return raw, nil
		}
	}
	if err := writeFileAtomic(path, key); err != nil {
		return nil, err
	}
	return key, nil
}

// historyHash is the log's name for a chat: the first 12 hex digits of HMAC-SHA256(key, source/chat).
func historyHash(key []byte, source, chat string) string {
	if chat == "" {
		return ""
	}
	m := hmac.New(sha256.New, key)
	m.Write([]byte(source + "/" + chat))
	return hex.EncodeToString(m.Sum(nil))[:12]
}
func historyStatusPath(data string) string { return filepath.Join(Dir(data), "status.json") }

var historyStatusMu sync.Mutex

func readStatusErr(data string) (map[string]sourceStatus, error) {
	out := map[string]sourceStatus{}
	if _, err := readJSONFile(historyStatusPath(data), &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = map[string]sourceStatus{}
	}
	return out, nil
}

func readStatus(data string) map[string]sourceStatus {
	out, err := readStatusErr(data)
	if err != nil {
		return map[string]sourceStatus{}
	}
	return out
}

func changeStatus(data, source string, f func(*sourceStatus)) {
	_ = updateStatus(data, source, f)
}

// Control requests need to know whether their marker reached disk.
func updateStatus(data, source string, f func(*sourceStatus)) error {
	if source == "" || f == nil {
		return nil
	}
	historyStatusMu.Lock()
	defer historyStatusMu.Unlock()
	all := map[string]sourceStatus{}
	raw, _, err := readJSONFileRaw(historyStatusPath(data), &all)
	if err != nil {
		return err
	}
	if all == nil {
		all = map[string]sourceStatus{}
	}
	st := all[source]
	f(&st)
	all[source] = st
	_, err = writeJSONFileIfChanged(historyStatusPath(data), raw, all)
	return err
}
