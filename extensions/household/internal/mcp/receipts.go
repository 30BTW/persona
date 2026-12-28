package mcp

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/extensions/household/internal/safefile"
)

const (
	receiptFileVersion = 1
	// receiptHashVersion 2 keeps exact JSON number spellings in ArgsHash.
	// Receipts without a version used float64 canonicalization and are
	// verified with the legacy hash during lookup.
	receiptHashVersion = 2
	receiptFileName    = "mcp_receipts.json"
	maxReceipts        = 256
	// maxReceiptFileBytes bounds the receipt file read and written.
	maxReceiptFileBytes = 16 << 20
)

// toolReceipt records one mcp_tools.do execution so replays with the same request_id return the exact original result
// without re-running the write, conflicting reuse of a request_id is refused, and a pending receipt blocks silent
// re-execution if a process crashes or fails to persist the committed result after the write ran.
type toolReceipt struct {
	RequestID    string    `json:"request_id"`
	Contribution string    `json:"contribution"`
	ArgsHash     string    `json:"args_hash"`
	HashVersion  int       `json:"hash_version,omitempty"`
	ResultText   string    `json:"result_text"`
	At           time.Time `json:"at"`
	Pending      bool      `json:"pending,omitempty"`
}

type receiptFile struct {
	Version int           `json:"version"`
	Entries []toolReceipt `json:"entries"`
}

// receiptStore keeps bounded, atomically persisted receipts in the data directory (or in memory when dir is empty).
// Every mutation persists atomically to disk before updating in-memory state, keeping memory and disk in sync.
// Callers serialize access with ExtHandler.doMu.
type receiptStore struct {
	dir       string
	entries   []toolReceipt
	byID      map[string]int
	loadErr   error
	maxBytes  int64
	writeFile func(path string, data []byte) error // defaults to writeFileAtomic; overridable in tests
}

func openReceiptStore(dir string) *receiptStore {
	rs := &receiptStore{
		dir:      dir,
		byID:     map[string]int{},
		maxBytes: maxReceiptFileBytes,
	}
	if dir == "" {
		return rs
	}
	raw, err := safefile.ReadFile(rs.path(), rs.limit())
	if errors.Is(err, fs.ErrNotExist) {
		return rs
	}
	if err != nil {
		rs.loadErr = fmt.Errorf("无法读取执行回执：%w", err)
		return rs
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return rs
	}
	var f receiptFile
	if err := json.Unmarshal(raw, &f); err != nil {
		rs.loadErr = fmt.Errorf("执行回执文件损坏，未覆盖：%w", err)
		return rs
	}
	if f.Version > receiptFileVersion {
		rs.loadErr = fmt.Errorf("执行回执文件来自更新版本的家庭管家（格式 %d），未覆盖", f.Version)
		return rs
	}
	if len(f.Entries) > maxReceipts {
		f.Entries, _ = trimReceipts(f.Entries, maxReceipts, 0, "")
	}
	rs.entries = append([]toolReceipt(nil), f.Entries...)
	rs.reindex()
	return rs
}

func (rs *receiptStore) limit() int64 {
	if rs.maxBytes > 0 {
		return rs.maxBytes
	}
	return maxReceiptFileBytes
}

func (rs *receiptStore) path() string { return filepath.Join(rs.dir, receiptFileName) }

func (rs *receiptStore) reindex() {
	rs.byID = make(map[string]int, len(rs.entries))
	for i, e := range rs.entries {
		rs.byID[e.RequestID] = i
	}
}

func (rs *receiptStore) lookup(requestID string) (toolReceipt, bool, error) {
	if rs.loadErr != nil {
		return toolReceipt{}, false, rs.loadErr
	}
	idx, ok := rs.byID[requestID]
	if !ok {
		return toolReceipt{}, false, nil
	}
	return rs.entries[idx], true, nil
}

// persist writes next atomically to disk (when dir is set) and updates in-memory state only after the disk write
// succeeds, preventing memory/disk divergence on write failures.
func (rs *receiptStore) persist(next []toolReceipt) error {
	if rs.dir != "" {
		raw, err := encodeReceipts(next)
		if err != nil {
			return err
		}
		if int64(len(raw)) > rs.limit() {
			return safefile.ErrTooLarge
		}
		write := rs.writeFile
		if write == nil {
			write = writeFileAtomic
		}
		if err := write(rs.path(), raw); err != nil {
			return err
		}
	}
	rs.entries = next
	rs.reindex()
	return nil
}

func encodeReceipts(entries []toolReceipt) ([]byte, error) {
	raw, err := json.MarshalIndent(receiptFile{Version: receiptFileVersion, Entries: entries}, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

func firstEvictable(entries []toolReceipt, keepRequestID string) int {
	for i := range entries {
		if entries[i].Pending || (keepRequestID != "" && entries[i].RequestID == keepRequestID) {
			continue
		}
		return i
	}
	return -1
}

// trimReceipts drops the oldest committed entries until the count and byte bounds hold. Pending reservations and
// keepRequestID are never evicted; when they alone cannot fit the byte bound, ErrTooLarge is returned.
func trimReceipts(entries []toolReceipt, maxCount int, maxBytes int64, keepRequestID string) ([]toolReceipt, error) {
	next := slices.Clone(entries)
	for {
		if maxCount > 0 && len(next) > maxCount {
			idx := firstEvictable(next, keepRequestID)
			if idx < 0 {
				return next, nil
			}
			next = slices.Delete(next, idx, idx+1)
			continue
		}
		if maxBytes > 0 {
			raw, err := encodeReceipts(next)
			if err != nil {
				return nil, err
			}
			if int64(len(raw)) > maxBytes {
				idx := firstEvictable(next, keepRequestID)
				if idx < 0 {
					return nil, safefile.ErrTooLarge
				}
				next = slices.Delete(next, idx, idx+1)
				continue
			}
		}
		return next, nil
	}
}

// begin durably records a pending reservation for entry before a write runs. It only evicts the oldest committed
// entries when the byte bound requires room for the reservation, so aborting a failed write keeps the previous
// window intact and pending reservations are never discarded.
func (rs *receiptStore) begin(entry toolReceipt) error {
	if rs.loadErr != nil {
		return rs.loadErr
	}
	entry.Pending = true
	next := slices.Clone(rs.entries)
	if idx, ok := rs.byID[entry.RequestID]; ok {
		next[idx] = entry
	} else {
		next = append(next, entry)
	}
	next, err := trimReceipts(next, 0, rs.limit(), "")
	if err != nil {
		return err
	}
	return rs.persist(next)
}

// abort removes a pending reservation after a write failed without mutating household storage.
func (rs *receiptStore) abort(requestID string) error {
	if rs.loadErr != nil {
		return rs.loadErr
	}
	idx, ok := rs.byID[requestID]
	if !ok || !rs.entries[idx].Pending {
		return nil
	}
	next := slices.Delete(slices.Clone(rs.entries), idx, idx+1)
	return rs.persist(next)
}

// commit finalizes a receipt as committed, enforces the maxReceipts bound, and persists atomically before updating memory.
func (rs *receiptStore) commit(entry toolReceipt) error {
	entry.Pending = false
	return rs.record(entry)
}

func (rs *receiptStore) record(entry toolReceipt) error {
	if rs.loadErr != nil {
		return rs.loadErr
	}
	next := slices.Clone(rs.entries)
	if idx, ok := rs.byID[entry.RequestID]; ok {
		next[idx] = entry
	} else {
		next = append(next, entry)
	}
	next, err := trimReceipts(next, maxReceipts, rs.limit(), entry.RequestID)
	if err != nil {
		return err
	}
	return rs.persist(next)
}

// writeFileAtomic writes data to a temporary sibling file, syncs it, renames it into place, and syncs the directory.
func writeFileAtomic(path string, data []byte) error {
	return safefile.WriteAtomic(path, data)
}

// canonicalArgsHash validates raw as a single JSON value (treating empty or null as "{}"), re-encodes it with sorted
// object keys and no extraneous whitespace, and returns the hex-encoded SHA-256 digest. Numbers keep their exact
// spelling so distinct large integers never share a digest.
func canonicalArgsHash(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		sum := sha256.Sum256([]byte("{}"))
		return hex.EncodeToString(sum[:]), nil
	}
	if err := validateJSONShape(trimmed, maxArgsBytes, maxJSONNestDepth); err != nil {
		return "", invalidJSONParams(err)
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "", invalidParams(fmt.Sprintf("参数不对：%v", err))
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return "", invalidParams("参数不对：有多余的 JSON 内容")
	}
	canonical, err := json.Marshal(v)
	if err != nil {
		return "", invalidParams(fmt.Sprintf("参数不对：%v", err))
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

// canonicalArgsHashLegacy reproduces the float64-based digest stored by earlier versions without a hash_version.
func canonicalArgsHashLegacy(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		sum := sha256.Sum256([]byte("{}"))
		return hex.EncodeToString(sum[:]), nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	var v any
	if err := dec.Decode(&v); err != nil {
		return "", err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return "", errors.New("多余内容")
	}
	canonical, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

// receiptArgsMatch accepts the current hash and, for receipts stored before hash_version 2, the legacy float64 hash.
func receiptArgsMatch(rec toolReceipt, raw json.RawMessage, current string) bool {
	if rec.ArgsHash == current {
		return true
	}
	if rec.HashVersion >= receiptHashVersion {
		return false
	}
	legacy, err := canonicalArgsHashLegacy(raw)
	return err == nil && rec.ArgsHash == legacy
}
