package history

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
)

// RawEntry is one historical raw model answer packed into a monthly archive. The Text is
// the model response body (the same content the flat raw/<key> files hold for live days);
// metadata lets the history executor replay or audit without touching the KB.
type RawEntry struct {
	Key  string `json:"key"`
	Chat string `json:"chat,omitempty"`
	Day  string `json:"day"`
	At   string `json:"at,omitempty"`
	Step string `json:"step,omitempty"`
	// Prompt is the daily contract prompt version that produced this answer
	// (e.g. "daily/21"). Optional and omitempty: archive rows written before
	// this field existed decode with an empty Prompt; old lines are never rewritten.
	Prompt string `json:"prompt,omitempty"`
	Text   string `json:"text"`
	// Provenance (E2, daily/21) carries the same birth-context dimensions as the
	// live extraction input and the evidence stamping: system, space, workspace
	// and session class. Optional and omitempty: archive rows written before E2
	// have no block and decode with a nil pointer; replay only needs Key/Chat/Day/Text.
	Provenance *schema.Provenance `json:"provenance,omitempty"`
	// LineWho stores the privacy-filtered per-line speaker attribution map
	// (line N -> "self" | "person:<id>") verified at extraction time so zero-model
	// replay verifies fact evidence speakers identically without blindly trusting
	// model-returned speaker strings. Optional and omitempty so legacy archive
	// lines decode with nil and round-trip byte-for-byte unchanged.
	LineWho map[int]string `json:"line_who,omitempty"`
	// LineSpeaker stores the privacy-filtered actual input speaker label per line
	// number so zero-model replay restores the verified speaker label rather than
	// falling back to a model-claimed speaker string.
	LineSpeaker map[int]string `json:"line_speaker,omitempty"`
	// InputMeta snapshots the deduplicated chat/owner/known/who metadata tokens
	// actually sent to the model in this extraction so policy-change replays can
	// evaluate newly added privacy keywords or blocked senders against the exact
	// extraction-time metadata even after a chat/person/project is renamed or
	// removed. Optional and omitempty so legacy archive lines stay byte-identical.
	InputMeta []string `json:"input_meta,omitempty"`
	// VerifiedQuotes stores non-sensitive SHA-256 hex digests of (line, normalized
	// quote) pairs verified against LineBody during live extraction so zero-model
	// replay can confirm quote-to-line verification without storing raw line bodies.
	VerifiedQuotes []string `json:"verified_quotes,omitempty"`
	// PipelineVersion records the shared daily pipeline prompt+ruleset version
	// (e.g. "daily/25@rules/5") when this archive row was produced through
	// DailyPipeline (verify.Window + curate). Empty on legacy archives, which
	// continue to replay through ProjectUnitWithOptions (h3- IDs).
	PipelineVersion string `json:"pipeline_version,omitempty"`
	// VerifiedEntries stores the exact verify.Window + curate-verified entries
	// (preserving curate.EntryID, Era=history, Candidate, Count=0, cross-day
	// evidence rows, and Supply-added evidence rows) so zero-model replay
	// (shadow->pilot, crash recovery, and history-replay) restores the exact
	// verified projection without re-admitting rejected raw items or switching IDs.
	VerifiedEntries []*entry.Entry `json:"verified_entries,omitempty"`
	// SourceDays lists every contributing calendar day (YYYY-MM-DD, sorted unique)
	// from the composite pack and cross-day verified evidence rows so privacy policy
	// changes re-evaluate ALL contributing days fail-closed.
	SourceDays []string `json:"source_days,omitempty"`
	// SourceDayFingerprints maps each contributing calendar day (YYYY-MM-DD) in
	// SourceDays to its extraction-time canonical SHA-256 content fingerprint so
	// policy-change replays detect edited/drifted source days fail-closed (P0-2).
	SourceDayFingerprints map[string]string `json:"source_day_fingerprints,omitempty"`
	// SourceLineWho stores verified per-line speaker attribution keyed by
	// "YYYY-MM-DD#N" for cross-day evidence rows whose day differs from RawEntry.Day.
	SourceLineWho map[string]string `json:"source_line_who,omitempty"`
	// NonRealFiltered records how many hypothetical/quote/test/joke/fiction items
	// were filtered for this day so zero-model replays preserve accurate counts (P2-1).
	NonRealFiltered int `json:"non_real_filtered,omitempty"`
}

// ArchiveDigest returns a deterministic 32-hex SHA-256 revision digest covering
// the complete canonical persisted payload of e (Key, Chat, Day, At, Step,
// Prompt, Text, Provenance, LineWho, LineSpeaker, InputMeta, VerifiedQuotes,
// PipelineVersion, VerifiedEntries, SourceDays, SourceDayFingerprints,
// SourceLineWho, and NonRealFiltered) so an older done marker can never match
// an altered or uncommitted RawEntry under the same ArchiveKey (R3-P0-1 & R4-P1-1).
// Round-tripping through JSON normalizes empty vs nil omitempty fields and
// sorts all map keys deterministically, guaranteeing identical digests before
// Append and after StreamMonth.
func ArchiveDigest(e RawEntry) string {
	var raw bytes.Buffer
	enc := json.NewEncoder(&raw)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(e); err != nil {
		// Fallback should never trigger for plain JSON-serializable RawEntry.
		sum := sha256.Sum256([]byte(e.Key + "\x00" + e.At + "\x00" + e.Text))
		return hex.EncodeToString(sum[:])[:32]
	}
	var canonical RawEntry
	if err := json.Unmarshal(raw.Bytes(), &canonical); err == nil {
		var normBuf bytes.Buffer
		enc2 := json.NewEncoder(&normBuf)
		enc2.SetEscapeHTML(false)
		if enc2.Encode(canonical) == nil {
			sum := sha256.Sum256(normBuf.Bytes())
			return hex.EncodeToString(sum[:])[:32]
		}
	}
	sum := sha256.Sum256(raw.Bytes())
	return hex.EncodeToString(sum[:])[:32]
}

// MonthlyRawArchive appends historical raw answers to history/raw/YYYY-MM.jsonl.gz.
// Each Append writes a fresh, fully flushed gzip member at the file tail; gzip readers
// (Go's gzip.Reader with default multistream, and standard gzip tools) read the
// concatenated members transparently. This gives O(1) append without rewriting a whole
// month and avoids tens of thousands of small raw files for the history era.
type MonthlyRawArchive struct {
	dir string
	mu  sync.Mutex
	// verifiedMonths caches months already verified or tail-repaired by this
	// archive handle so per-minute execution rounds never rescan healthy months
	// (R4-P1-3).
	verifiedMonths map[string]bool
	// corruptMonths records months with proven unrepairable corruption (such as
	// mid-archive corruption or intact unreadable members) so Append refuses to
	// write new records into an unreadable stream (R4-P1-3).
	corruptMonths map[string]error
	// writeMemberHook is an optional test seam that overrides writing+syncing
	// the compressed gzip member to f so write/sync failures and Truncate
	// rollback can be tested deterministically.
	writeMemberHook func(f *os.File, data []byte) error
	// openForRepairHook is an optional test seam that overrides opening a month
	// archive during RepairCorruptTailContext so non-gzip underlying I/O errors
	// can be injected deterministically (R5-P0-2).
	openForRepairHook func(path string) (repairFile, int64, error)
}

type repairFile interface {
	io.Reader
	io.ReaderAt
	io.Closer
}

// NewMonthlyRawArchive roots the archive under <historyRoot>/raw.
func NewMonthlyRawArchive(historyRoot string) (*MonthlyRawArchive, error) {
	dir := filepath.Join(historyRoot, "raw")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &MonthlyRawArchive{dir: dir}, nil
}

// NewMonthlyRawArchiveReadOnly roots a read-only archive handle under
// <historyRoot>/raw without creating directories on disk.
func NewMonthlyRawArchiveReadOnly(historyRoot string) *MonthlyRawArchive {
	return &MonthlyRawArchive{dir: filepath.Join(historyRoot, "raw")}
}

// Dir returns the archive directory.
func (a *MonthlyRawArchive) Dir() string { return a.dir }

func (a *MonthlyRawArchive) path(month string) (string, error) {
	if !validMonth(month) {
		return "", ErrBadMonth
	}
	return filepath.Join(a.dir, month+".jsonl.gz"), nil
}

// Append packs one entry into the month's gzip archive as a new member.
// Rejects uncompressed records exceeding maxLogLine (16 MiB) before touching
// disk, and truncates the archive back to its pre-append size on any write or
// sync failure so a partial gzip member can never corrupt the stream (P1-6).
func (a *MonthlyRawArchive) Append(month string, e RawEntry) error {
	p, err := a.path(month)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if cerr := a.corruptMonths[month]; cerr != nil {
		return fmt.Errorf("history: refusing to append to corrupt raw archive %s: %w", month, cerr)
	}
	var line bytes.Buffer
	enc := json.NewEncoder(&line)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(e); err != nil {
		return err
	}
	if line.Len() > maxLogLine {
		return fmt.Errorf("history: raw archive record exceeds %d bytes (%d)", maxLogLine, line.Len())
	}
	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	if _, err := gz.Write(line.Bytes()); err != nil {
		_ = gz.Close()
		return err
	}
	// Closing the member flushes its trailer into gzBuf so the file receives
	// one complete self-contained gzip member in a single write.
	if err := gz.Close(); err != nil {
		return err
	}
	if err := os.MkdirAll(a.dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	origSize := fi.Size()

	writeAndSync := func() error {
		if a.writeMemberHook != nil {
			return a.writeMemberHook(f, gzBuf.Bytes())
		}
		n, werr := f.Write(gzBuf.Bytes())
		if werr != nil {
			return werr
		}
		if n != gzBuf.Len() {
			return io.ErrShortWrite
		}
		return f.Sync()
	}
	if werr := writeAndSync(); werr != nil {
		// R3-P1-4: never silently discard rollback Truncate/Sync/Close errors.
		rollbackErr := errors.Join(f.Truncate(origSize), f.Sync(), f.Close())
		if rollbackErr != nil {
			return fmt.Errorf("%w (archive rollback failed: %v)", werr, rollbackErr)
		}
		return werr
	}
	return f.Close()
}

// countingReader tracks exact bytes read from an underlying reader and records
// any non-EOF underlying I/O error so streaming gzip verification strictly
// separates OS/filesystem I/O errors from physical gzip stream truncation
// (R5-P0-2).
type countingReader struct {
	r       io.Reader
	n       int64
	readErr error
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if err != nil && !errors.Is(err, io.EOF) {
		c.readErr = err
	}
	return n, err
}

// probePhysicalGzipMemberAt checks strictly whether f starting at off contains
// a physically complete, structurally valid gzip member (valid header, DEFLATE
// stream, CRC32 & ISIZE trailer, non-empty decompressed payload) without
// assuming single-line JSONL encoding (R5-P0-2). Any underlying non-EOF ReadAt
// error is returned so callers never misclassify I/O failures as missing members.
func probePhysicalGzipMemberAt(f io.ReaderAt, off, fileSize int64) (bool, error) {
	if off < 0 || off+10 > fileSize {
		return false, nil
	}
	sr := io.NewSectionReader(f, off, fileSize-off)
	cr := &countingReader{r: sr}
	gz, err := gzip.NewReader(cr)
	if err != nil {
		if cr.readErr != nil {
			return false, cr.readErr
		}
		return false, nil
	}
	gz.Multistream(false)
	written, derr := io.Copy(io.Discard, gz)
	if derr != nil {
		_ = gz.Close()
		if cr.readErr != nil {
			return false, cr.readErr
		}
		return false, nil
	}
	if cerr := gz.Close(); cerr != nil {
		if cr.readErr != nil {
			return false, cr.readErr
		}
		return false, nil
	}
	return written > 0, nil
}

// hasValidGzipMemberAfterStreaming scans f[start:fileSize] in bounded 64 KiB
// streaming chunks (with 2-byte overlap so gzip magic spanning chunk boundaries
// is never missed) for any physically complete gzip member (single-line or
// multi-line JSONL), checking ctx.Err() on every chunk and propagating any
// underlying non-EOF ReadAt I/O error without truncating (R3-P1-4, R4-P1-3, R5-P0-2).
func hasValidGzipMemberAfterStreaming(ctx context.Context, f io.ReaderAt, start, fileSize int64) (int64, bool, error) {
	if start < 0 || start+10 > fileSize {
		return 0, false, nil
	}
	const chunkSize = 64 * 1024
	buf := make([]byte, chunkSize+2)
	off := start
	for off+10 <= fileSize {
		if ctx != nil && ctx.Err() != nil {
			return 0, false, ctx.Err()
		}
		readLen := int64(len(buf))
		if off+readLen > fileSize {
			readLen = fileSize - off
		}
		n, err := f.ReadAt(buf[:readLen], off)
		if err != nil && !errors.Is(err, io.EOF) {
			return 0, false, err
		}
		if n < 3 {
			break
		}
		// Only scan candidate magic positions up to n-2 (the last 2 bytes are
		// revisited via chunk overlap on the next iteration).
		limit := n - 2
		for i := 0; i < limit; i++ {
			if buf[i] != 0x1f || buf[i+1] != 0x8b || buf[i+2] != 0x08 {
				continue
			}
			if ctx != nil && ctx.Err() != nil {
				return 0, false, ctx.Err()
			}
			candOff := off + int64(i)
			ok, perr := probePhysicalGzipMemberAt(f, candOff, fileSize)
			if perr != nil {
				return 0, false, perr
			}
			if ok {
				return candOff, true, nil
			}
		}
		if off+int64(n) >= fileSize {
			break
		}
		off += int64(n) - 2
	}
	return 0, false, nil
}

// markCorruptMonthLocked records an unrepairable corruption error for month so
// future Append calls refuse to write into the unreadable stream (R4-P1-3).
func (a *MonthlyRawArchive) markCorruptMonthLocked(month string, err error) {
	if a.corruptMonths == nil {
		a.corruptMonths = make(map[string]error)
	}
	a.corruptMonths[month] = err
	if a.verifiedMonths != nil {
		delete(a.verifiedMonths, month)
	}
}

// EnsureMonthReady runs RepairCorruptTailContext at most once per month for
// this archive handle (cached in verifiedMonths/corruptMonths) so execution
// rounds only inspect target months actually being read or written (R4-P1-3).
func (a *MonthlyRawArchive) EnsureMonthReady(ctx context.Context, month string) (bool, error) {
	if ctx != nil && ctx.Err() != nil {
		return false, ctx.Err()
	}
	if _, err := a.path(month); err != nil {
		return false, err
	}
	a.mu.Lock()
	if cerr := a.corruptMonths[month]; cerr != nil {
		a.mu.Unlock()
		return false, cerr
	}
	if a.verifiedMonths[month] {
		a.mu.Unlock()
		return false, nil
	}
	a.mu.Unlock()
	return a.RepairCorruptTailContext(ctx, month)
}

// RepairCorruptTail inspects a monthly gzip archive streaming member-by-member
// and truncates ONLY a proven physical gzip trailing tear (gzip header,
// DEFLATE stream, or CRC32/ISIZE truncation with no valid gzip member after
// the corrupt offset). Structurally intact gzip members that exceed maxLogLine
// (16 MiB) or contain malformed/incompatible JSON are NEVER truncated: the
// original file is preserved intact and an error is returned (R4-P0-3 & R4-P1-3).
func (a *MonthlyRawArchive) RepairCorruptTail(month string) (bool, error) {
	return a.RepairCorruptTailContext(context.Background(), month)
}

// RepairCorruptTailContext is RepairCorruptTail with context cancellation and
// bounded streaming I/O (never reads the whole month into memory).
func (a *MonthlyRawArchive) RepairCorruptTailContext(ctx context.Context, month string) (bool, error) {
	if ctx != nil && ctx.Err() != nil {
		return false, ctx.Err()
	}
	p, err := a.path(month)
	if err != nil {
		return false, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()

	var (
		f        repairFile
		fileSize int64
	)
	if a.openForRepairHook != nil {
		f, fileSize, err = a.openForRepairHook(p)
		if errors.Is(err, os.ErrNotExist) {
			if a.verifiedMonths == nil {
				a.verifiedMonths = make(map[string]bool)
			}
			a.verifiedMonths[month] = true
			return false, nil
		}
		if err != nil {
			return false, err
		}
	} else {
		osf, oerr := os.Open(p)
		if errors.Is(oerr, os.ErrNotExist) {
			if a.verifiedMonths == nil {
				a.verifiedMonths = make(map[string]bool)
			}
			a.verifiedMonths[month] = true
			return false, nil
		}
		if oerr != nil {
			return false, oerr
		}
		fi, serr := osf.Stat()
		if serr != nil {
			_ = osf.Close()
			return false, serr
		}
		f = osf
		fileSize = fi.Size()
	}
	if fileSize == 0 {
		_ = f.Close()
		if a.verifiedMonths == nil {
			a.verifiedMonths = make(map[string]bool)
		}
		a.verifiedMonths[month] = true
		return false, nil
	}

	var validEnd int64
	cr := &countingReader{r: f}
	br := bufio.NewReaderSize(cr, 64*1024)
	var gz *gzip.Reader
	var physicalGzipErr error
	var intactInvalidErr error

	for {
		if ctx != nil && ctx.Err() != nil {
			_ = f.Close()
			return false, ctx.Err()
		}
		memberStart := cr.n - int64(br.Buffered())
		if memberStart >= fileSize {
			break
		}
		if gz == nil {
			gz, err = gzip.NewReader(br)
		} else {
			err = gz.Reset(br)
		}
		if err != nil {
			if cr.readErr != nil {
				_ = f.Close()
				return false, fmt.Errorf("read raw archive %s at offset %d: %w", month, memberStart, cr.readErr)
			}
			physicalGzipErr = err
			break
		}
		gz.Multistream(false)

		// R5-P0-2: verify physical gzip member integrity (header, DEFLATE,
		// CRC32, ISIZE) completely separately from line-by-line JSONL content
		// validation, supporting multi-line JSONL gzip members cleanly.
		mbr := bufio.NewReaderSize(gz, 64*1024)
		var memberContentErr error
		var memberGzipErr error
		for {
			if ctx != nil && ctx.Err() != nil {
				_ = gz.Close()
				_ = f.Close()
				return false, ctx.Err()
			}
			line, lerr := readLineBounded(mbr)
			if lerr != nil && errors.Is(lerr, ErrLogLineTooLong) {
				if memberContentErr == nil {
					memberContentErr = fmt.Errorf("history: raw archive %s member at offset %d exceeds %d byte record limit (preserved intact): %w",
						month, memberStart, maxLogLine, ErrLogLineTooLong)
				}
				// Drain the rest of this gzip member so we verify physical CRC32/ISIZE
				// and distinguish a physically intact >16 MiB member from a torn tail.
				if _, derr := io.Copy(io.Discard, mbr); derr != nil {
					memberGzipErr = derr
				}
				break
			}
			if len(line) > 0 && memberContentErr == nil {
				trimmed := bytes.TrimSpace(line)
				if len(trimmed) > 0 {
					var probe RawEntry
					if uerr := json.Unmarshal(trimmed, &probe); uerr != nil {
						memberContentErr = fmt.Errorf("history: raw archive %s intact gzip member at offset %d has invalid JSON (preserved intact): %w",
							month, memberStart, uerr)
					}
				}
			}
			if lerr != nil {
				if !errors.Is(lerr, io.EOF) {
					memberGzipErr = lerr
				}
				break
			}
		}
		if memberGzipErr == nil {
			if _, derr := io.Copy(io.Discard, gz); derr != nil {
				memberGzipErr = derr
			}
		}
		if cerr := gz.Close(); cerr != nil && memberGzipErr == nil {
			memberGzipErr = cerr
		}
		// Never treat non-EOF underlying OS/filesystem I/O errors as physical
		// gzip tail tears: preserve the file untouched and return the I/O error!
		if cr.readErr != nil {
			_ = f.Close()
			return false, fmt.Errorf("read raw archive %s at offset %d: %w", month, memberStart, cr.readErr)
		}
		if memberGzipErr != nil {
			physicalGzipErr = memberGzipErr
			break
		}

		// Reached here => gzip member is 100% physically intact (valid header,
		// valid DEFLATE, valid CRC32 & ISIZE trailer). NEVER truncate it!
		if memberContentErr != nil {
			intactInvalidErr = memberContentErr
			break
		}
		validEnd = cr.n - int64(br.Buffered())
	}

	if intactInvalidErr != nil {
		_ = f.Close()
		a.markCorruptMonthLocked(month, intactInvalidErr)
		return false, intactInvalidErr
	}
	if physicalGzipErr == nil && validEnd >= fileSize {
		_ = f.Close()
		if a.verifiedMonths == nil {
			a.verifiedMonths = make(map[string]bool)
		}
		a.verifiedMonths[month] = true
		delete(a.corruptMonths, month)
		return false, nil
	}

	// R3-P1-4 & R4-P1-3: prove this is strictly a physical trailing tear, not
	// mid-file corruption, using bounded streaming chunk scans.
	laterOff, hasLater, serr := hasValidGzipMemberAfterStreaming(ctx, f, validEnd+1, fileSize)
	_ = f.Close()
	if serr != nil {
		return false, serr
	}
	if hasLater {
		midErr := fmt.Errorf("history: mid-archive corruption in %s at offset %d followed by valid member at offset %d; refusing destructive truncation", month, validEnd, laterOff)
		a.markCorruptMonthLocked(month, midErr)
		return false, midErr
	}
	if err := os.Truncate(p, validEnd); err != nil {
		return false, err
	}
	if rf, err := os.OpenFile(p, os.O_RDWR, 0o600); err == nil {
		if serr := rf.Sync(); serr != nil {
			_ = rf.Close()
			return true, serr
		}
		if cerr := rf.Close(); cerr != nil {
			return true, cerr
		}
	}
	if err := syncDir(a.dir); err != nil {
		return true, err
	}
	if a.verifiedMonths == nil {
		a.verifiedMonths = make(map[string]bool)
	}
	a.verifiedMonths[month] = true
	delete(a.corruptMonths, month)
	return true, nil
}

// StreamMonth reads every entry of one month across all concatenated gzip members. A
// missing month is not an error.
func (a *MonthlyRawArchive) StreamMonth(month string, fn func(RawEntry) error) error {
	p, err := a.path(month)
	if err != nil {
		return err
	}
	f, err := os.Open(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("open raw archive %s: %w", month, err)
	}
	defer gz.Close()
	br := bufio.NewReaderSize(gz, 256*1024)
	for {
		line, err := readLineBounded(br)
		// Process a final newline-less record before treating io.EOF as end-of-stream.
		if len(line) > 0 {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				var e RawEntry
				if err := json.Unmarshal(trimmed, &e); err != nil {
					return fmt.Errorf("decode raw archive %s line: %w", month, err)
				}
				if fnErr := fn(e); fnErr != nil {
					if errors.Is(fnErr, ErrStopStream) {
						return nil
					}
					return fnErr
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// Months returns the sorted list of months that have an archive file.
func (a *MonthlyRawArchive) Months() ([]string, error) {
	matches, err := filepath.Glob(filepath.Join(a.dir, "[0-9][0-9][0-9][0-9]-[0-9][0-9].jsonl.gz"))
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		base := filepath.Base(m)
		out = append(out, strings.TrimSuffix(base, ".jsonl.gz"))
	}
	sort.Strings(out)
	return out, nil
}

// CountMonth returns the number of packed entries in one month.
func (a *MonthlyRawArchive) CountMonth(month string) (int, error) {
	n := 0
	err := a.StreamMonth(month, func(RawEntry) error { n++; return nil })
	return n, err
}
