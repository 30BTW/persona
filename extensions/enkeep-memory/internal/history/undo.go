package history

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// UndoDirName is the subdirectory under <state>/history/ holding undo journal
// metadata and sealed rollback snapshots for reversible replay and withdraw ops.
const UndoDirName = "undo"

// UndoJournalVersion is the schema version required on all undo journals.
const UndoJournalVersion = 2

// Undo operation discriminators stored in UndoJournal.Op.
const (
	UndoOpReplay   = "history-replay"
	UndoOpWithdraw = "history-audit-withdraw"
)

// Cross-file phase state machine values for UndoJournal.Phase.
const (
	UndoPhasePrepared  = "prepared"
	UndoPhaseCommitted = "committed"
	UndoPhaseUndoing   = "undoing"
	UndoPhaseConsumed  = "consumed"
)

const undoKeyFileName = ".journal-key"

var (
	// ErrUndoJournalNotFound is returned when no pending undo journal matches.
	ErrUndoJournalNotFound = errors.New("history: no pending undo journal found")
	// ErrUndoJournalConsumed is returned when attempting to apply an already-undone journal.
	ErrUndoJournalConsumed = errors.New("history: undo journal already consumed")
	// ErrUndoJournalOpMismatch is returned when a journal does not match the requested undo command.
	ErrUndoJournalOpMismatch = errors.New("history: undo journal op mismatch")
	// ErrUndoJournalCorrupt is returned when a journal fails integrity or schema checks.
	ErrUndoJournalCorrupt = errors.New("history: undo journal integrity check failed")
	// ErrUndoJournalPathUnsafe is returned when a journal path escapes <state>/history/undo/.
	ErrUndoJournalPathUnsafe = errors.New("history: undo journal path must stay inside history/undo/")
	// ErrUndoJournalNotCommitted is returned when undoing a journal that never reached committed phase.
	ErrUndoJournalNotCommitted = errors.New("history: undo journal is not in committed phase")
)

var (
	undoTagSanitizeRe = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)
	undoJournalNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,120}\.json$`)
	undoSealedNameRe  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,120}\.sealed$`)
	undoSHA256HexRe   = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// EntryDigest records the exact post-apply state fingerprint of one entry ID
// so undo can verify zero subsequent drift or conflicting edits before mutating.
type EntryDigest struct {
	ID      string `json:"id"`
	Existed bool   `json:"existed"`
	Digest  string `json:"digest,omitempty"`
}

// SidecarDigest records the post-apply SHA-256 fingerprint of a modified
// periodic sidecar file so undo can refuse restore if the file drifted.
type SidecarDigest struct {
	File    string `json:"file"`
	Existed bool   `json:"existed"`
	Digest  string `json:"digest,omitempty"`
}

// EntrySnapshot captures the exact pre-change state of a single entry ID inside
// the sealed payload file (never written in plaintext JSON).
type EntrySnapshot struct {
	ID      string       `json:"id"`
	Existed bool         `json:"existed"`
	Entry   *entry.Entry `json:"entry,omitempty"`
}

// SidecarSnapshot captures the pre-change raw content of a single periodic
// sidecar file modified by a withdraw operation (stored only inside the sealed
// payload file and removed once undo completes).
type SidecarSnapshot struct {
	File    string `json:"file"`
	Existed bool   `json:"existed"`
	Content []byte `json:"content,omitempty"`
}

// PeriodicCitationRef identifies one history citation reference persisted
// inside a sealed undo payload so replay-undo can clean periodic sidecars even
// after a crash following state.json save (P1-03).
type PeriodicCitationRef struct {
	EntryID string `json:"entry_id"`
	Ref     string `json:"ref"`
	Day     string `json:"day"`
	Era     string `json:"era,omitempty"`
}

// UndoPayload is the AES-256-GCM sealed rollback payload stored separately from
// content-free UndoJournal metadata. It is deleted immediately after metadata
// transitions to consumed.
type UndoPayload struct {
	OpID                 string                `json:"op_id"`
	Op                   string                `json:"op"`
	StoreID              string                `json:"store_id"`
	Snapshots            []EntrySnapshot       `json:"snapshots"`
	SidecarSnapshots     []SidecarSnapshot     `json:"sidecar_snapshots,omitempty"`
	ReplayAddedCitations []PeriodicCitationRef `json:"replay_added_citations,omitempty"`
}

// UndoJournal is the content-free metadata sidecar (<name>.json) for one-step
// reversible replay or withdrawal operations. It never stores entry text,
// quotes, or raw model answers.
type UndoJournal struct {
	Version                int             `json:"version"`
	OpID                   string          `json:"op_id"`
	Op                     string          `json:"op"`
	Phase                  string          `json:"phase"`
	StoreID                string          `json:"store_id"`
	Month                  string          `json:"month,omitempty"`
	CustomName             bool            `json:"custom_name,omitempty"`
	CreatedAt              string          `json:"created_at"`
	CommittedAt            string          `json:"committed_at,omitempty"`
	UndoneAt               string          `json:"undone_at,omitempty"`
	AppliedIDs             []string        `json:"applied_ids"`
	ExpectedPostDigests    []EntryDigest   `json:"expected_post_digests,omitempty"`
	ExpectedSidecarDigests []SidecarDigest `json:"expected_sidecar_digests,omitempty"`
	PostDigests            []EntryDigest   `json:"post_digests,omitempty"`
	SidecarDigests         []SidecarDigest `json:"sidecar_digests,omitempty"`
	EventsBaseRecorded     bool            `json:"events_base_recorded,omitempty"`
	EventsBaseOffset       int64           `json:"events_base_offset,omitempty"`
	EventsBaseDigest       string          `json:"events_base_digest,omitempty"`
	EventsFileMonth        string          `json:"events_file_month,omitempty"`
	UndoEventsBaseRecorded bool            `json:"undo_events_base_recorded,omitempty"`
	UndoEventsBaseOffset   int64           `json:"undo_events_base_offset,omitempty"`
	UndoEventsBaseDigest   string          `json:"undo_events_base_digest,omitempty"`
	UndoEventsFileMonth    string          `json:"undo_events_file_month,omitempty"`
	EventsAppendedIDs      []string        `json:"events_appended_ids,omitempty"`
	SealedFile             string          `json:"sealed_file,omitempty"`
	CleanupPending         bool            `json:"cleanup_pending,omitempty"`
	CleanupSealedFile      string          `json:"cleanup_sealed_file,omitempty"`
	MetadataMAC            string          `json:"metadata_mac,omitempty"`
}

// UndoDir returns <history>/undo.
func (s *Store) UndoDir() string {
	return s.Path(UndoDirName)
}

func (s *Store) stateDir() string {
	return filepath.Dir(s.root)
}

// ComputeEntryDigest returns the deterministic SHA-256 hex digest of an entry's
// canonical JSON representation (caller must ensure Evidence is hydrated).
// Empty non-nil and nil Evidence slices are normalized identically so JSON
// round-trips never cause spurious drift.
func ComputeEntryDigest(e *entry.Entry) (string, error) {
	if e == nil {
		return "", nil
	}
	cp := e.Clone()
	if len(cp.Evidence) == 0 {
		cp.Evidence = nil
	}
	b, err := json.Marshal(cp)
	if err != nil {
		return "", err
	}
	var canonical any
	if err := json.Unmarshal(b, &canonical); err != nil {
		return "", err
	}
	cb, err := json.Marshal(canonical)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(cb)
	return hex.EncodeToString(sum[:]), nil
}

// ComputeEntryDigestWithEvidence clones e with the hydrated ev slice attached
// and computes its deterministic SHA-256 digest without mutating e.
func ComputeEntryDigestWithEvidence(e *entry.Entry, ev []entry.Evidence) (*entry.Entry, string, error) {
	if e == nil {
		return nil, "", nil
	}
	cp := e.Clone()
	if len(ev) > 0 {
		cp.Evidence = append([]entry.Evidence(nil), ev...)
	} else {
		cp.Evidence = nil
	}
	dig, err := ComputeEntryDigest(cp)
	if err != nil {
		return nil, "", err
	}
	return cp, dig, nil
}

// ComputeBytesDigest returns the SHA-256 hex digest of raw bytes.
func ComputeBytesDigest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ComputeStoreID binds an undo journal to its canonical absolute target state
// directory and installation timestamp so a journal cannot be replayed against
// another store or break under relative -state paths.
func ComputeStoreID(installed, stateDir string) string {
	trimmed := strings.TrimSpace(stateDir)
	clean := filepath.Clean(trimmed)
	if abs, err := filepath.Abs(clean); err == nil {
		clean = abs
		if realPath, rerr := filepath.EvalSymlinks(abs); rerr == nil {
			clean = realPath
		}
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(installed) + "\x00" + clean))
	return hex.EncodeToString(sum[:])
}

// NewUndoOpID generates an opaque unique operation identifier.
func NewUndoOpID(prefix string, now time.Time) string {
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	cleanPrefix := strings.Trim(undoTagSanitizeRe.ReplaceAllString(strings.TrimSpace(prefix), "-"), "-")
	if cleanPrefix == "" {
		cleanPrefix = "op"
	}
	return fmt.Sprintf("%s-%s-%s", cleanPrefix, now.UTC().Format("20060102T150405Z"), hex.EncodeToString(rnd[:]))
}

// DefaultUndoJournalName returns a deterministic, collision-resistant basename
// (no directory separators, no "..") for a new pre-write undo journal file.
func DefaultUndoJournalName(prefix, tag string, now time.Time) string {
	var rnd [3]byte
	_, _ = rand.Read(rnd[:])
	ts := now.UTC().Format("20060102T150405.000000000Z")
	cleanPrefix := strings.Trim(undoTagSanitizeRe.ReplaceAllString(strings.TrimSpace(prefix), "-"), "-")
	cleanPrefix = strings.ReplaceAll(cleanPrefix, "..", "-")
	if cleanPrefix == "" {
		cleanPrefix = "op"
	}
	cleanTag := strings.Trim(undoTagSanitizeRe.ReplaceAllString(strings.TrimSpace(tag), "-"), "-")
	cleanTag = strings.ReplaceAll(cleanTag, "..", "-")
	name := cleanPrefix + "-" + ts
	if cleanTag != "" {
		name += "-" + cleanTag
	}
	name += "-" + hex.EncodeToString(rnd[:])
	return name + ".json"
}

// DefaultUndoJournalPath returns an absolute path under <state>/history/undo/
// for a new pre-write undo journal metadata file.
func DefaultUndoJournalPath(hs *Store, prefix, tag string, now time.Time) string {
	undoDir := hs.UndoDir()
	if abs, err := filepath.Abs(undoDir); err == nil {
		undoDir = abs
	}
	return filepath.Join(undoDir, DefaultUndoJournalName(prefix, tag, now))
}

func validateJournalBasename(name string) error {
	if !undoJournalNameRe.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("%w: invalid journal filename", ErrUndoJournalPathUnsafe)
	}
	return nil
}

func validateSealedBasename(name string) error {
	if !undoSealedNameRe.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("%w: invalid sealed payload filename", ErrUndoJournalPathUnsafe)
	}
	return nil
}

// resolveConfinedUndoDir verifies that <state>/history/undo stays strictly
// inside the canonical stateDir root without escaping through symlinks.
// When create is false, it NEVER calls os.MkdirAll and returns os.ErrNotExist
// if the undo directory does not exist.
func resolveConfinedUndoDir(hs *Store, create bool) (string, error) {
	if hs == nil {
		return "", ErrStoreMissing
	}
	absState, err := filepath.Abs(hs.stateDir())
	if err != nil {
		return "", err
	}
	absHist := filepath.Join(absState, DirName)
	absUndo := filepath.Join(absHist, UndoDirName)

	// Reject symlinks on history or undo directory components before creating/reading.
	for _, p := range []string{absHist, absUndo} {
		if fi, lerr := os.Lstat(p); lerr == nil {
			if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
				return "", fmt.Errorf("%w: undo directory component is not a real directory", ErrUndoJournalPathUnsafe)
			}
		} else if !errors.Is(lerr, os.ErrNotExist) {
			return "", lerr
		}
	}
	if create {
		if err := os.MkdirAll(absUndo, 0o700); err != nil {
			return "", err
		}
	} else {
		fi, serr := os.Lstat(absUndo)
		if serr != nil {
			return "", serr
		}
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return "", fmt.Errorf("%w: undo directory is not a real directory", ErrUndoJournalPathUnsafe)
		}
	}
	realState, err := filepath.EvalSymlinks(absState)
	if err != nil {
		return "", err
	}
	realUndo, err := filepath.EvalSymlinks(absUndo)
	if err != nil {
		return "", err
	}
	wantRel := filepath.Join(DirName, UndoDirName)
	rel, err := filepath.Rel(realState, realUndo)
	if err != nil || rel != wantRel {
		return "", fmt.Errorf("%w: undo directory escapes state root", ErrUndoJournalPathUnsafe)
	}
	return realUndo, nil
}

func checkRegularNoSymlink(path string, mustExist bool) error {
	fi, err := os.Lstat(path)
	if err != nil {
		if !mustExist && errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return fmt.Errorf("%w: target must be a regular file", ErrUndoJournalPathUnsafe)
	}
	return nil
}

func resolveUndoJournalPathInternal(hs *Store, rawPath string, createDir bool) (string, error) {
	p := strings.TrimSpace(rawPath)
	if p == "" {
		return "", ErrUndoJournalPathUnsafe
	}
	realUndo, err := resolveConfinedUndoDir(hs, createDir)
	if err != nil {
		return "", err
	}
	var base string
	if filepath.IsAbs(p) {
		clean := filepath.Clean(p)
		parent := filepath.Dir(clean)
		realParent, perr := filepath.EvalSymlinks(parent)
		if perr != nil || realParent != realUndo {
			return "", fmt.Errorf("%w: path escapes undo directory", ErrUndoJournalPathUnsafe)
		}
		base = filepath.Base(clean)
	} else {
		if strings.Contains(p, string(filepath.Separator)) || strings.Contains(p, "/") {
			return "", fmt.Errorf("%w: journal name must be a plain filename inside history/undo/", ErrUndoJournalPathUnsafe)
		}
		base = p
	}
	if err := validateJournalBasename(base); err != nil {
		return "", err
	}
	candidate := filepath.Join(realUndo, base)
	if err := checkRegularNoSymlink(candidate, false); err != nil {
		return "", err
	}
	return candidate, nil
}

// ResolveUndoJournalPath restricts journal paths strictly to regular files
// inside <state>/history/undo/ (creating the confined undo dir if needed for
// write operations), rejecting traversal, "..", escaping symlinks, and non-.json names.
func ResolveUndoJournalPath(hs *Store, rawPath string) (string, error) {
	return resolveUndoJournalPathInternal(hs, rawPath, true)
}

// ResolveUndoJournalPathReadOnly resolves a journal path strictly inside
// <state>/history/undo/ WITHOUT creating directories on disk.
func ResolveUndoJournalPathReadOnly(hs *Store, rawPath string) (string, error) {
	return resolveUndoJournalPathInternal(hs, rawPath, false)
}

func journalAAD(j *UndoJournal) []byte {
	// Bind integrity-critical metadata fields as AES-GCM AAD so tampering with
	// journal identity/scope invalidates sealed payload decryption.
	var b strings.Builder
	b.WriteString(fmt.Sprintf("v=%d\x00op_id=%s\x00op=%s\x00store=%s\x00month=%s\x00ids=",
		j.Version, j.OpID, j.Op, j.StoreID, j.Month))
	ids := append([]string(nil), j.AppliedIDs...)
	sort.Strings(ids)
	b.WriteString(strings.Join(ids, ","))
	return []byte(b.String())
}

func computeJournalMAC(key []byte, j *UndoJournal) (string, error) {
	if j == nil {
		return "", errors.New("history: nil journal")
	}
	cp := *j
	cp.MetadataMAC = ""
	b, err := json.Marshal(&cp)
	if err != nil {
		return "", err
	}
	var canonical any
	if err := json.Unmarshal(b, &canonical); err != nil {
		return "", err
	}
	cb, err := json.Marshal(canonical)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(cb)
	return hex.EncodeToString(mac.Sum(nil)), nil
}

// loadOrCreateUndoKey returns the 32-byte AES-256 key stored at
// <state>/history/undo/.journal-key (0600), creating it exclusively on first use.
func loadOrCreateUndoKey(hs *Store) ([]byte, error) {
	realUndo, err := resolveConfinedUndoDir(hs, true)
	if err != nil {
		return nil, err
	}
	keyPath := filepath.Join(realUndo, undoKeyFileName)
	if err := checkRegularNoSymlink(keyPath, false); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(keyPath)
	if err == nil {
		if len(b) != 32 {
			return nil, fmt.Errorf("%w: invalid journal key length", ErrUndoJournalCorrupt)
		}
		return b, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	key := make([]byte, 32)
	if _, rerr := io.ReadFull(rand.Reader, key); rerr != nil {
		return nil, rerr
	}
	f, oerr := os.OpenFile(keyPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(oerr, os.ErrExist) {
		if err := checkRegularNoSymlink(keyPath, true); err != nil {
			return nil, err
		}
		b2, rerr := os.ReadFile(keyPath)
		if rerr != nil {
			return nil, rerr
		}
		if len(b2) != 32 {
			return nil, fmt.Errorf("%w: invalid journal key length", ErrUndoJournalCorrupt)
		}
		return b2, nil
	}
	if oerr != nil {
		return nil, oerr
	}
	_, werr := f.Write(key)
	serr := f.Sync()
	cerr := f.Close()
	if werr != nil {
		return nil, werr
	}
	if serr != nil {
		return nil, serr
	}
	if cerr != nil {
		return nil, cerr
	}
	_ = syncDir(realUndo)
	return key, nil
}

func sealPayload(hs *Store, realUndo, sealedName string, j *UndoJournal, payload *UndoPayload) error {
	if payload == nil {
		return errors.New("history: nil undo payload")
	}
	if err := validateSealedBasename(sealedName); err != nil {
		return err
	}
	key, err := loadOrCreateUndoKey(hs)
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	plain, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return err
	}
	sealed := gcm.Seal(nonce, nonce, plain, journalAAD(j))
	target := filepath.Join(realUndo, sealedName)
	if err := checkRegularNoSymlink(target, false); err != nil {
		return err
	}
	f, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(sealed)
	serr := f.Sync()
	cerr := f.Close()
	if werr != nil {
		_ = os.Remove(target)
		return werr
	}
	if serr != nil {
		_ = os.Remove(target)
		return serr
	}
	if cerr != nil {
		_ = os.Remove(target)
		return cerr
	}
	return syncDir(realUndo)
}

// ReadUndoPayload decrypts and validates the sealed rollback payload referenced by j.
func ReadUndoPayload(hs *Store, j *UndoJournal) (*UndoPayload, error) {
	if hs == nil {
		return nil, ErrStoreMissing
	}
	if j == nil || strings.TrimSpace(j.SealedFile) == "" {
		return nil, fmt.Errorf("%w: missing sealed payload reference", ErrUndoJournalCorrupt)
	}
	if err := validateSealedBasename(j.SealedFile); err != nil {
		return nil, err
	}
	realUndo, err := resolveConfinedUndoDir(hs, false)
	if err != nil {
		return nil, err
	}
	target := filepath.Join(realUndo, j.SealedFile)
	if err := checkRegularNoSymlink(target, true); err != nil {
		return nil, err
	}
	sealed, err := os.ReadFile(target)
	if err != nil {
		return nil, fmt.Errorf("read sealed undo payload: %w", err)
	}
	keyPath := filepath.Join(realUndo, undoKeyFileName)
	if err := checkRegularNoSymlink(keyPath, true); err != nil {
		return nil, err
	}
	key, err := os.ReadFile(keyPath)
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("%w: unable to read journal key", ErrUndoJournalCorrupt)
	}
	wantMAC, merr := computeJournalMAC(key, j)
	if merr != nil || !undoSHA256HexRe.MatchString(j.MetadataMAC) || !hmac.Equal([]byte(j.MetadataMAC), []byte(wantMAC)) {
		return nil, fmt.Errorf("%w: metadata integrity MAC mismatch", ErrUndoJournalCorrupt)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	ns := gcm.NonceSize()
	if len(sealed) < ns {
		return nil, fmt.Errorf("%w: sealed payload truncated", ErrUndoJournalCorrupt)
	}
	plain, err := gcm.Open(nil, sealed[:ns], sealed[ns:], journalAAD(j))
	if err != nil {
		return nil, fmt.Errorf("%w: decrypt sealed payload: %v", ErrUndoJournalCorrupt, err)
	}
	var payload UndoPayload
	if err := json.Unmarshal(plain, &payload); err != nil {
		return nil, fmt.Errorf("%w: decode sealed payload: %v", ErrUndoJournalCorrupt, err)
	}
	if err := ValidateUndoPayload(j, &payload); err != nil {
		return nil, err
	}
	return &payload, nil
}

// ValidateUndoJournal checks schema version, phase, timestamps, duplicate IDs,
// digest formats, and AppliedIDs <-> PostDigests 1:1 consistency.
func ValidateUndoJournal(j *UndoJournal) error {
	if j == nil {
		return fmt.Errorf("%w: nil journal", ErrUndoJournalCorrupt)
	}
	if j.Version != UndoJournalVersion {
		return fmt.Errorf("%w: unsupported version %d (want %d)", ErrUndoJournalCorrupt, j.Version, UndoJournalVersion)
	}
	if strings.TrimSpace(j.OpID) == "" {
		return fmt.Errorf("%w: missing op_id", ErrUndoJournalCorrupt)
	}
	if j.Op != UndoOpReplay && j.Op != UndoOpWithdraw {
		return fmt.Errorf("%w: unknown op %q", ErrUndoJournalCorrupt, j.Op)
	}
	if strings.TrimSpace(j.StoreID) == "" || !undoSHA256HexRe.MatchString(j.StoreID) {
		return fmt.Errorf("%w: invalid store_id", ErrUndoJournalCorrupt)
	}
	switch j.Phase {
	case UndoPhasePrepared, UndoPhaseCommitted, UndoPhaseUndoing, UndoPhaseConsumed:
	default:
		return fmt.Errorf("%w: unknown phase %q", ErrUndoJournalCorrupt, j.Phase)
	}
	if _, err := time.Parse(time.RFC3339Nano, j.CreatedAt); err != nil {
		return fmt.Errorf("%w: invalid created_at timestamp", ErrUndoJournalCorrupt)
	}
	if j.Phase == UndoPhaseCommitted || j.Phase == UndoPhaseUndoing || j.Phase == UndoPhaseConsumed {
		if len(j.AppliedIDs) == 0 {
			return fmt.Errorf("%w: empty applied_ids", ErrUndoJournalCorrupt)
		}
		if j.CommittedAt != "" {
			if _, err := time.Parse(time.RFC3339Nano, j.CommittedAt); err != nil {
				return fmt.Errorf("%w: invalid committed_at timestamp", ErrUndoJournalCorrupt)
			}
		}
	}
	if j.Phase == UndoPhaseConsumed {
		if _, err := time.Parse(time.RFC3339Nano, j.UndoneAt); err != nil {
			return fmt.Errorf("%w: invalid undone_at timestamp", ErrUndoJournalCorrupt)
		}
		if j.CleanupPending {
			if err := validateSealedBasename(j.CleanupSealedFile); err != nil {
				return fmt.Errorf("%w: missing or invalid cleanup_sealed_file", ErrUndoJournalCorrupt)
			}
		}
	} else {
		if err := validateSealedBasename(j.SealedFile); err != nil {
			return fmt.Errorf("%w: missing or invalid sealed_file", ErrUndoJournalCorrupt)
		}
	}
	appliedSet := make(map[string]bool, len(j.AppliedIDs))
	for _, id := range j.AppliedIDs {
		if strings.TrimSpace(id) == "" {
			return fmt.Errorf("%w: blank entry id in applied_ids", ErrUndoJournalCorrupt)
		}
		if appliedSet[id] {
			return fmt.Errorf("%w: duplicate entry id %q in applied_ids", ErrUndoJournalCorrupt, id)
		}
		appliedSet[id] = true
	}
	if j.Phase == UndoPhasePrepared && len(j.ExpectedPostDigests) > 0 {
		if err := validateEntryDigestSlice(j.ExpectedPostDigests, appliedSet, "expected_post_digests"); err != nil {
			return err
		}
	}
	if j.Phase == UndoPhaseCommitted || j.Phase == UndoPhaseUndoing {
		if len(j.PostDigests) != len(appliedSet) {
			return fmt.Errorf("%w: post_digests count %d != applied_ids count %d", ErrUndoJournalCorrupt, len(j.PostDigests), len(appliedSet))
		}
	}
	if len(j.PostDigests) > 0 {
		if err := validateEntryDigestSlice(j.PostDigests, appliedSet, "post_digests"); err != nil {
			return err
		}
	}
	seenEvents := make(map[string]bool, len(j.EventsAppendedIDs))
	for _, id := range j.EventsAppendedIDs {
		if !appliedSet[id] || seenEvents[id] {
			return fmt.Errorf("%w: events_appended_ids mismatch for id %q", ErrUndoJournalCorrupt, id)
		}
		seenEvents[id] = true
	}
	if err := validateSidecarDigestSlice(j.SidecarDigests, "sidecar_digest"); err != nil {
		return err
	}
	if err := validateSidecarDigestSlice(j.ExpectedSidecarDigests, "expected_sidecar_digest"); err != nil {
		return err
	}
	return nil
}

func validateEntryDigestSlice(digests []EntryDigest, appliedSet map[string]bool, label string) error {
	if len(digests) != len(appliedSet) {
		return fmt.Errorf("%w: %s count %d != applied_ids count %d", ErrUndoJournalCorrupt, label, len(digests), len(appliedSet))
	}
	seen := make(map[string]bool, len(digests))
	for _, pd := range digests {
		if !appliedSet[pd.ID] || seen[pd.ID] {
			return fmt.Errorf("%w: %s mismatch for id %q", ErrUndoJournalCorrupt, label, pd.ID)
		}
		if pd.Existed && !undoSHA256HexRe.MatchString(pd.Digest) {
			return fmt.Errorf("%w: invalid %s for id %q", ErrUndoJournalCorrupt, label, pd.ID)
		}
		seen[pd.ID] = true
	}
	return nil
}

func validateSidecarDigestSlice(digests []SidecarDigest, label string) error {
	seenSidecars := make(map[string]bool, len(digests))
	for _, sd := range digests {
		if strings.TrimSpace(sd.File) == "" || seenSidecars[sd.File] {
			return fmt.Errorf("%w: invalid or duplicate %s file %q", ErrUndoJournalCorrupt, label, sd.File)
		}
		if sd.Existed && !undoSHA256HexRe.MatchString(sd.Digest) {
			return fmt.Errorf("%w: invalid %s for %q", ErrUndoJournalCorrupt, label, sd.File)
		}
		seenSidecars[sd.File] = true
	}
	return nil
}

// ValidateUndoPayload checks 1:1 consistency between journal AppliedIDs and
// decrypted snapshots, inner/outer ID equality, non-nil Entry when Existed=true,
// and 1:1 correspondence between SidecarDigests and SidecarSnapshots when committed.
func ValidateUndoPayload(j *UndoJournal, p *UndoPayload) error {
	if p == nil {
		return fmt.Errorf("%w: nil payload", ErrUndoJournalCorrupt)
	}
	if p.OpID != j.OpID {
		return fmt.Errorf("%w: payload op_id mismatch", ErrUndoJournalCorrupt)
	}
	if p.Op != j.Op {
		return fmt.Errorf("%w: payload op mismatch", ErrUndoJournalCorrupt)
	}
	if p.StoreID != j.StoreID {
		return fmt.Errorf("%w: payload store_id mismatch", ErrUndoJournalCorrupt)
	}
	appliedSet := make(map[string]bool, len(j.AppliedIDs))
	for _, id := range j.AppliedIDs {
		appliedSet[id] = true
	}
	if len(p.Snapshots) != len(appliedSet) {
		return fmt.Errorf("%w: snapshots count %d != applied_ids count %d", ErrUndoJournalCorrupt, len(p.Snapshots), len(appliedSet))
	}
	seen := make(map[string]bool, len(p.Snapshots))
	for _, snap := range p.Snapshots {
		if !appliedSet[snap.ID] || seen[snap.ID] {
			return fmt.Errorf("%w: snapshot id %q does not match applied_ids", ErrUndoJournalCorrupt, snap.ID)
		}
		seen[snap.ID] = true
		if snap.Existed {
			if snap.Entry == nil {
				return fmt.Errorf("%w: snapshot %q marked existed=true with nil entry", ErrUndoJournalCorrupt, snap.ID)
			}
			if snap.Entry.ID != snap.ID {
				return fmt.Errorf("%w: snapshot outer id %q != inner entry id %q", ErrUndoJournalCorrupt, snap.ID, snap.Entry.ID)
			}
		}
	}
	sidecarSnapFiles := make(map[string]bool, len(p.SidecarSnapshots))
	for _, ss := range p.SidecarSnapshots {
		if strings.TrimSpace(ss.File) == "" || sidecarSnapFiles[ss.File] {
			return fmt.Errorf("%w: invalid or duplicate sidecar snapshot %q", ErrUndoJournalCorrupt, ss.File)
		}
		sidecarSnapFiles[ss.File] = true
	}
	if j.Phase == UndoPhaseCommitted || j.Phase == UndoPhaseUndoing {
		if len(j.SidecarDigests) != len(sidecarSnapFiles) {
			return fmt.Errorf("%w: sidecar_digests count %d != sidecar_snapshots count %d", ErrUndoJournalCorrupt, len(j.SidecarDigests), len(sidecarSnapFiles))
		}
		for _, sd := range j.SidecarDigests {
			if !sidecarSnapFiles[sd.File] {
				return fmt.Errorf("%w: sidecar_digest %q missing from sealed snapshots", ErrUndoJournalCorrupt, sd.File)
			}
		}
	}
	return nil
}

// CreatePreparedUndoJournal exclusively creates (temp file + fsync + hardlink
// without overwrite) the sealed snapshot file and the content-free prepared
// metadata journal inside <state>/history/undo/. It refuses to overwrite
// existing files and never leaves a half-written .json file on crash (P1-30).
func CreatePreparedUndoJournal(hs *Store, rawPath string, j *UndoJournal, payload *UndoPayload) (string, error) {
	if hs == nil {
		return "", ErrStoreMissing
	}
	if j == nil || payload == nil {
		return "", errors.New("history: journal and payload are required")
	}
	path, err := ResolveUndoJournalPath(hs, rawPath)
	if err != nil {
		return "", err
	}
	realUndo := filepath.Dir(path)
	j.Version = UndoJournalVersion
	j.Phase = UndoPhasePrepared
	if j.OpID == "" {
		j.OpID = NewUndoOpID(j.Op, time.Now().UTC())
	}
	payload.OpID = j.OpID
	payload.Op = j.Op
	payload.StoreID = j.StoreID
	// P1-01: derive sealed payload filename solely from the opaque OpID, never
	// from any caller-supplied custom journal filename.
	sealedName := j.OpID + ".sealed"
	j.SealedFile = sealedName
	if err := ValidateUndoJournal(j); err != nil {
		return "", err
	}
	if err := ValidateUndoPayload(j, payload); err != nil {
		return "", err
	}
	if err := sealPayload(hs, realUndo, sealedName, j, payload); err != nil {
		return "", err
	}
	key, kerr := loadOrCreateUndoKey(hs)
	if kerr != nil {
		_ = os.Remove(filepath.Join(realUndo, sealedName))
		return "", kerr
	}
	macHex, merr := computeJournalMAC(key, j)
	if merr != nil {
		_ = os.Remove(filepath.Join(realUndo, sealedName))
		return "", merr
	}
	j.MetadataMAC = macHex
	b, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		_ = os.Remove(filepath.Join(realUndo, sealedName))
		return "", err
	}
	b = append(b, '\n')
	// P1-30: write complete payload to a non-.json temp file, fsync, then publish
	// atomically without overwrite via os.Link.
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	tmpPath := filepath.Join(realUndo, fmt.Sprintf(".tmp-%s-%s", j.OpID, hex.EncodeToString(rnd[:])))
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		_ = os.Remove(filepath.Join(realUndo, sealedName))
		return "", err
	}
	_, werr := f.Write(b)
	serr := f.Sync()
	cerr := f.Close()
	if werr != nil || serr != nil || cerr != nil {
		_ = os.Remove(tmpPath)
		_ = os.Remove(filepath.Join(realUndo, sealedName))
		if werr != nil {
			return "", werr
		}
		if serr != nil {
			return "", serr
		}
		return "", cerr
	}
	if lerr := os.Link(tmpPath, path); lerr != nil {
		_ = os.Remove(tmpPath)
		_ = os.Remove(filepath.Join(realUndo, sealedName))
		return "", lerr
	}
	_ = os.Remove(tmpPath)
	if err := syncDir(realUndo); err != nil {
		return "", err
	}
	return path, nil
}

// UpdateUndoJournal atomically replaces the metadata file at path (must already
// reside inside <state>/history/undo/).
func UpdateUndoJournal(hs *Store, path string, j *UndoJournal) error {
	resolved, err := ResolveUndoJournalPath(hs, path)
	if err != nil {
		return err
	}
	if err := ValidateUndoJournal(j); err != nil {
		return err
	}
	key, err := loadOrCreateUndoKey(hs)
	if err != nil {
		return err
	}
	macHex, err := computeJournalMAC(key, j)
	if err != nil {
		return err
	}
	j.MetadataMAC = macHex
	return writeJSONAtomic(resolved, j)
}

// CommitUndoJournal transitions a prepared journal to committed with its
// post-apply digests.
func CommitUndoJournal(hs *Store, path string, j *UndoJournal, at time.Time, postDigests []EntryDigest, sidecarDigests []SidecarDigest) error {
	j.Phase = UndoPhaseCommitted
	j.CommittedAt = at.UTC().Format(time.RFC3339Nano)
	j.PostDigests = postDigests
	j.SidecarDigests = sidecarDigests
	return UpdateUndoJournal(hs, path, j)
}

// MarkUndoJournalUndoing transitions a committed or verified prepared journal
// to undoing before mutating state.json or periodic sidecars. When recovering
// from prepared, ExpectedPostDigests (and ExpectedSidecarDigests) are promoted
// to PostDigests (and SidecarDigests) so ValidateUndoJournal remains strict.
func MarkUndoJournalUndoing(hs *Store, path string, j *UndoJournal) error {
	if j.Phase == UndoPhasePrepared && len(j.PostDigests) == 0 {
		if len(j.ExpectedPostDigests) == 0 {
			return fmt.Errorf("%w: prepared journal missing expected_post_digests for recovery", ErrUndoJournalCorrupt)
		}
		j.PostDigests = append([]EntryDigest(nil), j.ExpectedPostDigests...)
		if len(j.SidecarDigests) == 0 && len(j.ExpectedSidecarDigests) > 0 {
			j.SidecarDigests = append([]SidecarDigest(nil), j.ExpectedSidecarDigests...)
		}
	}
	j.Phase = UndoPhaseUndoing
	return UpdateUndoJournal(hs, path, j)
}

// VerifyUndoJournalMAC verifies j.MetadataMAC against <state>/history/undo/.journal-key.
func VerifyUndoJournalMAC(hs *Store, j *UndoJournal) error {
	if hs == nil {
		return ErrStoreMissing
	}
	if j == nil {
		return fmt.Errorf("%w: nil journal", ErrUndoJournalCorrupt)
	}
	dir, err := resolveConfinedUndoDir(hs, false)
	if err != nil {
		return err
	}
	keyPath := filepath.Join(dir, undoKeyFileName)
	if err := checkRegularNoSymlink(keyPath, true); err != nil {
		return fmt.Errorf("%w: unable to read journal key", ErrUndoJournalCorrupt)
	}
	key, err := os.ReadFile(keyPath)
	if err != nil || len(key) != 32 {
		return fmt.Errorf("%w: unable to read journal key", ErrUndoJournalCorrupt)
	}
	wantMAC, merr := computeJournalMAC(key, j)
	if merr != nil || !undoSHA256HexRe.MatchString(j.MetadataMAC) || !hmac.Equal([]byte(j.MetadataMAC), []byte(wantMAC)) {
		return fmt.Errorf("%w: metadata integrity MAC mismatch", ErrUndoJournalCorrupt)
	}
	return nil
}

// CleanupOrphanSealedPayloads removes any unpublished *.sealed file under
// <state>/history/undo/ that is not referenced by any existing journal's
// SealedFile, CleanupSealedFile, or OpID+".sealed". It verifies full
// MetadataMAC integrity on EVERY *.json journal FIRST; if ANY journal fails
// parsing, validation, or MAC check, it aborts immediately without deleting
// any .sealed file (R5-P0-30-orphan). Must only be called under exclusive lock.
func CleanupOrphanSealedPayloads(hs *Store) error {
	if hs == nil {
		return ErrStoreMissing
	}
	dir, err := resolveConfinedUndoDir(hs, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var key []byte
	keyRead := false
	loadKeyOnce := func() ([]byte, error) {
		if keyRead {
			return key, nil
		}
		keyRead = true
		keyPath := filepath.Join(dir, undoKeyFileName)
		if err := checkRegularNoSymlink(keyPath, true); err != nil {
			return nil, fmt.Errorf("%w: unable to read journal key", ErrUndoJournalCorrupt)
		}
		b, err := os.ReadFile(keyPath)
		if err != nil || len(b) != 32 {
			return nil, fmt.Errorf("%w: unable to read journal key", ErrUndoJournalCorrupt)
		}
		key = b
		return key, nil
	}

	referenced := make(map[string]bool)
	var sealedFiles []string
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if strings.HasSuffix(name, ".json") {
			if validateJournalBasename(name) != nil {
				return fmt.Errorf("%w: invalid journal metadata entry", ErrUndoJournalCorrupt)
			}
			j, rerr := ReadUndoJournal(filepath.Join(dir, name))
			if rerr != nil {
				return rerr
			}
			k, kerr := loadKeyOnce()
			if kerr != nil {
				return kerr
			}
			wantMAC, merr := computeJournalMAC(k, j)
			if merr != nil || !undoSHA256HexRe.MatchString(j.MetadataMAC) || !hmac.Equal([]byte(j.MetadataMAC), []byte(wantMAC)) {
				return fmt.Errorf("%w: metadata integrity MAC mismatch", ErrUndoJournalCorrupt)
			}
			if j.SealedFile != "" {
				referenced[j.SealedFile] = true
			}
			if j.CleanupSealedFile != "" {
				referenced[j.CleanupSealedFile] = true
			}
			if j.OpID != "" {
				referenced[j.OpID+".sealed"] = true
			}
			continue
		}
		if strings.HasSuffix(name, ".sealed") {
			sealedFiles = append(sealedFiles, name)
		}
	}
	removed := false
	for _, sf := range sealedFiles {
		if referenced[sf] || validateSealedBasename(sf) != nil {
			continue
		}
		target := filepath.Join(dir, sf)
		if checkRegularNoSymlink(target, false) != nil {
			continue
		}
		if err := os.Remove(target); err == nil {
			removed = true
		}
	}
	if removed {
		_ = syncDir(dir)
	}
	return nil
}

// RecordUndoEventsBaseOffset persists the pre-append events.jsonl byte boundary
// (with EventsBaseRecorded=true to distinguish legal 0-byte offsets from unset)
// and active file month/digest so retries handle empty files and rotation cleanly.
func RecordUndoEventsBaseOffset(hs *Store, path string, j *UndoJournal, offset int64, fileMonth ...string) error {
	if offset < 0 {
		offset = 0
	}
	j.EventsBaseRecorded = true
	j.EventsBaseOffset = offset
	if len(fileMonth) > 0 {
		j.EventsFileMonth = strings.TrimSpace(fileMonth[0])
	}
	if len(fileMonth) > 1 {
		j.EventsBaseDigest = strings.TrimSpace(fileMonth[1])
	}
	return UpdateUndoJournal(hs, path, j)
}

// RecordUndoPhaseEventsBase persists the independent Undo-phase events.jsonl
// boundary (separate from Apply's EventsBaseOffset) so same-month size rotation
// between Apply and Undo can never reuse Apply's stale offset (R6 R4-P0-27-tail).
func RecordUndoPhaseEventsBase(hs *Store, path string, j *UndoJournal, offset int64, fileMonth, digest string) error {
	if offset < 0 {
		offset = 0
	}
	j.UndoEventsBaseRecorded = true
	j.UndoEventsBaseOffset = offset
	j.UndoEventsFileMonth = strings.TrimSpace(fileMonth)
	j.UndoEventsBaseDigest = strings.TrimSpace(digest)
	return UpdateUndoJournal(hs, path, j)
}

// RecordUndoEventsAppended records entry IDs whose undo events have already been
// durably appended to the event log so retries after partial failure never
// duplicate or skip undo events (P1-27).
func RecordUndoEventsAppended(hs *Store, path string, j *UndoJournal, ids []string) error {
	seen := make(map[string]bool, len(j.EventsAppendedIDs)+len(ids))
	for _, id := range j.EventsAppendedIDs {
		seen[id] = true
	}
	for _, id := range ids {
		if strings.TrimSpace(id) != "" {
			seen[id] = true
		}
	}
	merged := make([]string, 0, len(seen))
	for id := range seen {
		merged = append(merged, id)
	}
	sort.Strings(merged)
	j.EventsAppendedIDs = merged
	return UpdateUndoJournal(hs, path, j)
}

// ConsumeUndoJournal atomically marks the journal metadata consumed FIRST
// (preventing double-undo on crash) while retaining CleanupPending /
// CleanupSealedFile until the sealed rollback payload is durably removed (P1-31).
func ConsumeUndoJournal(hs *Store, path string, j *UndoJournal, at time.Time) error {
	oldSealed := j.SealedFile
	j.SealedFile = ""
	j.Phase = UndoPhaseConsumed
	j.UndoneAt = at.UTC().Format(time.RFC3339Nano)
	j.CleanupPending = oldSealed != ""
	j.CleanupSealedFile = oldSealed
	if err := UpdateUndoJournal(hs, path, j); err != nil {
		return err
	}
	if !j.CleanupPending {
		return nil
	}
	return RetryUndoPayloadCleanup(hs, path, j)
}

// RetryUndoPayloadCleanup finishes deleting a consumed journal's sealed payload
// file and clears CleanupPending without ever re-executing entry undo (P1-31).
func RetryUndoPayloadCleanup(hs *Store, path string, j *UndoJournal) error {
	if j == nil || j.Phase != UndoPhaseConsumed || !j.CleanupPending {
		return nil
	}
	targetName := j.CleanupSealedFile
	if err := validateSealedBasename(targetName); err != nil {
		return fmt.Errorf("%w: invalid cleanup_sealed_file", ErrUndoJournalCorrupt)
	}
	if targetName != j.OpID+".sealed" {
		return fmt.Errorf("%w: cleanup_sealed_file does not match op_id", ErrUndoJournalCorrupt)
	}
	realUndo, err := resolveConfinedUndoDir(hs, false)
	if err != nil {
		return err
	}
	target := filepath.Join(realUndo, targetName)
	if err := checkRegularNoSymlink(target, false); err != nil {
		return err
	}
	if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_ = syncDir(realUndo)
	j.CleanupPending = false
	j.CleanupSealedFile = ""
	return UpdateUndoJournal(hs, path, j)
}

// ReadUndoJournal loads and validates an undo journal metadata file.
func ReadUndoJournal(path string) (*UndoJournal, error) {
	if err := checkRegularNoSymlink(path, true); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var j UndoJournal
	if err := json.Unmarshal(b, &j); err != nil {
		return nil, fmt.Errorf("%w: parse undo journal metadata: %v", ErrUndoJournalCorrupt, err)
	}
	if err := ValidateUndoJournal(&j); err != nil {
		return nil, err
	}
	return &j, nil
}

// LatestPendingUndoJournal returns the most recent non-consumed undo journal
// matching op under <state>/history/undo/. It validates directory confinement
// and regular files, compares parsed time.Time values, and fails immediately on
// any corrupt journal file instead of silently falling back to an older journal.
func LatestPendingUndoJournal(hs *Store, op string) (string, *UndoJournal, error) {
	if hs == nil {
		return "", nil, ErrStoreMissing
	}
	dir, err := resolveConfinedUndoDir(hs, false)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil, ErrUndoJournalNotFound
	}
	if err != nil {
		return "", nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil, ErrUndoJournalNotFound
	}
	if err != nil {
		return "", nil, err
	}
	// P1-07: verify MetadataMAC integrity of EVERY candidate journal BEFORE
	// filtering by op/phase or sorting by CreatedAt, so a tampered timestamp,
	// op, or phase cannot hide behind or displace a newer valid journal.
	var key []byte
	keyPath := filepath.Join(dir, undoKeyFileName)
	keyRead := false
	loadKeyOnce := func() ([]byte, error) {
		if keyRead {
			return key, nil
		}
		keyRead = true
		if err := checkRegularNoSymlink(keyPath, true); err != nil {
			return nil, fmt.Errorf("%w: unable to read journal key", ErrUndoJournalCorrupt)
		}
		b, err := os.ReadFile(keyPath)
		if err != nil || len(b) != 32 {
			return nil, fmt.Errorf("%w: unable to read journal key", ErrUndoJournalCorrupt)
		}
		key = b
		return key, nil
	}

	type candidate struct {
		path string
		name string
		at   time.Time
		j    *UndoJournal
	}
	var cands []candidate
	var cleanupCands []candidate
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".json") {
			continue
		}
		if err := validateJournalBasename(de.Name()); err != nil {
			return "", nil, fmt.Errorf("unsafe undo journal entry: %w", err)
		}
		p := filepath.Join(dir, de.Name())
		j, rerr := ReadUndoJournal(p)
		if rerr != nil {
			// Fail closed on corrupt journals so a damaged newer journal can
			// never be silently skipped in favor of an older one.
			return "", nil, fmt.Errorf("corrupt undo journal entry: %w", rerr)
		}
		k, kerr := loadKeyOnce()
		if kerr != nil {
			return "", nil, fmt.Errorf("verify undo journal entry: %w", kerr)
		}
		wantMAC, merr := computeJournalMAC(k, j)
		if merr != nil || !undoSHA256HexRe.MatchString(j.MetadataMAC) || !hmac.Equal([]byte(j.MetadataMAC), []byte(wantMAC)) {
			return "", nil, fmt.Errorf("corrupt undo journal entry: %w: metadata integrity MAC mismatch", ErrUndoJournalCorrupt)
		}
		if j.Op != op {
			continue
		}
		if j.Phase == UndoPhaseConsumed {
			if j.CleanupPending {
				parsedAt, perr := time.Parse(time.RFC3339Nano, j.UndoneAt)
				if perr != nil {
					parsedAt, _ = time.Parse(time.RFC3339Nano, j.CreatedAt)
				}
				cleanupCands = append(cleanupCands, candidate{path: p, name: de.Name(), at: parsedAt, j: j})
			}
			continue
		}
		parsedAt, _ := time.Parse(time.RFC3339Nano, j.CreatedAt)
		cands = append(cands, candidate{path: p, name: de.Name(), at: parsedAt, j: j})
	}
	// R4-P0-31-auto: prioritize any consumed journal with pending payload
	// cleanup so retrying default undo finishes THIS batch's cleanup instead
	// of falling through and accidentally undoing an earlier batch.
	if len(cleanupCands) > 0 {
		sort.Slice(cleanupCands, func(i, j int) bool {
			if !cleanupCands[i].at.Equal(cleanupCands[j].at) {
				return cleanupCands[i].at.After(cleanupCands[j].at)
			}
			return cleanupCands[i].name > cleanupCands[j].name
		})
		return cleanupCands[0].path, cleanupCands[0].j, nil
	}
	if len(cands) == 0 {
		return "", nil, ErrUndoJournalNotFound
	}
	sort.Slice(cands, func(i, j int) bool {
		if !cands[i].at.Equal(cands[j].at) {
			return cands[i].at.After(cands[j].at)
		}
		return cands[i].name > cands[j].name
	})
	return cands[0].path, cands[0].j, nil
}
