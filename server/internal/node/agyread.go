package node

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	agySnapshotsKept        = 8
	agySnapshotBudget       = 192 << 20
	agyAppendAnchor         = 4 << 10
	agyPartialLineLimit     = 64 << 10
	agyExportSettle         = time.Second
	agyAppendVerifyInterval = 5 * time.Second
)

var errAgyExportChanged = errors.New("Antigravity export changed during read")

type agyParsed struct {
	file             os.FileInfo
	length           int // complete lines only
	digest           hash.Hash
	digestSum        [32]byte
	fold             agyFold
	head, tail       [32]byte
	hasData          bool
	verifiedAt       time.Time
	unverifiedAppend bool
}

type agyPaneSnapshot struct {
	files         *agyPaneFiles
	primary, full *agyParsed
	history       agyHistory
	weight        int64
}

// Include change time where it is available, since an in-place write can keep
// both the size and an explicitly restored modification time.
func sameAgyExport(a, b os.FileInfo) bool {
	return sameAgyFile(a, b) && (a == nil || fileChangeTime(a) == fileChangeTime(b))
}

func agyExportReusable(info os.FileInfo, now time.Time) bool {
	// Rapid rewrites can share a timestamp. Change time also keeps a file
	// unsettled when the writer explicitly restores an older mtime.
	return info == nil || (now.Sub(info.ModTime()) > agyExportSettle && now.Sub(fileChangeTime(info)) > agyExportSettle)
}

func (f *agyPaneFiles) reusable(current *agyPaneFiles, now time.Time) bool {
	return f != nil && !f.unverifiedAppend && f.source == current.source && f.screen == current.screen &&
		sameAgyExport(f.primary, current.primary) && sameAgyExport(f.full, current.full) && sameAgyExport(f.receipts, current.receipts) &&
		agyExportReusable(current.primary, now) && agyExportReusable(current.full, now) && agyExportReusable(current.receipts, now)
}

// Share the unadorned projection across the pane, watch and local RPC fallback.
// Echo tags, tool views and external tool output are applied per call.
func (n *Node) agyRead(root *os.Root, key, conversation string, previous *agyPaneFiles) (agyHistory, *agyPaneFiles, error) {
	mu := n.agyReadLock(conversation)
	mu.Lock()
	defer mu.Unlock()
	h, files, err := n.agyReadSnapshot(root, key, conversation, previous, true)
	if errors.Is(err, errAgyExportChanged) {
		return n.agyReadSnapshot(root, key, conversation, previous, false)
	}
	return h, files, err
}

func (n *Node) agyReadSnapshot(root *os.Root, key, conversation string, previous *agyPaneFiles, allowAppend bool) (agyHistory, *agyPaneFiles, error) {
	empty := agyStepsHistory(conversation)
	source := agyTranscriptPath
	info, err := root.Stat(source)
	fullFile, fullErr := root.Lstat(agyFullTranscriptPath)
	if errors.Is(err, os.ErrNotExist) {
		source = agyFullTranscriptPath
		info, err = fullFile, fullErr
		fullFile = nil
		empty.token += ":full-export"
	}
	if err != nil {
		n.agyForgetSnapshot(key)
		return empty, nil, err
	}
	if !info.Mode().IsRegular() {
		n.agyForgetSnapshot(key)
		return empty, nil, fmt.Errorf("%s is not a regular file", filepath.Base(source))
	}
	receiptsFile, _ := root.Lstat(agyWakeReceipts)
	if receiptsFile != nil && !receiptsFile.Mode().IsRegular() {
		receiptsFile = nil
	}
	if fullFile != nil && !fullFile.Mode().IsRegular() {
		fullFile = nil
	}
	screenErrs, screenVersion := n.agyScreenErrorSteps(conversation)
	files := &agyPaneFiles{source: source, primary: info, full: fullFile, receipts: receiptsFile, screen: screenVersion}
	now := time.Now()
	if previous.reusable(files, now) {
		return agyHistory{}, previous, nil
	}

	revisionKey := key
	if source == agyFullTranscriptPath {
		revisionKey = filepath.Join(key, source)
	}
	n.mu.Lock()
	var cached *agyPaneSnapshot
	if n.agySnapshots != nil {
		cached, _ = n.agySnapshots.get(key)
	}
	if n.agyRevisions == nil {
		n.agyRevisions = newLRU[string, agyRevision](256)
	}
	old, hasOld := n.agyRevisions.get(revisionKey)
	n.mu.Unlock()

	var lastPrimary, lastFull *agyParsed
	if cached != nil && cached.files.source == source {
		if cached.files.reusable(files, now) {
			return cached.history, cached.files, nil
		}
		lastPrimary, lastFull = cached.primary, cached.full
	} else if cached != nil {
		n.agyForgetSnapshot(key)
	}
	primary, prefixChanged, primaryUnchanged, err := readAgyExport(root, source, info, conversation, lastPrimary, old, now, allowAppend)
	if err != nil {
		return empty, nil, err
	}
	var full *agyParsed
	var fullChecked, fullUnchanged bool
	if cached != nil && cached.files.source == source && primaryUnchanged && cached.files.screen == screenVersion &&
		sameAgyExport(cached.files.primary, files.primary) &&
		sameAgyExport(cached.files.receipts, files.receipts) && agyExportReusable(files.receipts, now) &&
		sameAgyExport(cached.files.full, files.full) {
		switch {
		case fullFile == nil && cached.full == nil:
			fullChecked, fullUnchanged = true, true
		case fullFile != nil && cached.full == nil && !slices.ContainsFunc(primary.fold.steps, agyNeedsFullText):
			fullChecked, fullUnchanged = true, true
		case fullFile != nil && cached.full != nil:
			var fullErr error
			full, _, fullUnchanged, fullErr = readAgyExport(root, agyFullTranscriptPath, fullFile, conversation, lastFull, agyRevision{}, now, allowAppend)
			if fullErr == nil {
				fullChecked = true
			} else {
				full = nil
			}
		}
		if fullChecked && fullUnchanged {
			files.unverifiedAppend = primary.unverifiedAppend || (full != nil && full.unverifiedAppend)
			n.mu.Lock()
			n.agyRememberSnapshot(key, files, primary, full, cached.history)
			n.mu.Unlock()
			return cached.history, files, nil
		}
	}
	steps := agyOwnSteps(primary.fold.steps)
	if !slices.ContainsFunc(steps, func(step agyStep) bool { return step.Type != "" }) && primary.hasData {
		n.agyForgetSnapshot(key)
		return empty, nil, errors.New("unrecognized Antigravity transcript format")
	}
	rev := primary.fold.revision(primary.length, primary.digestSum)
	if fullFile != nil && slices.ContainsFunc(steps, agyNeedsFullText) {
		if !fullChecked {
			full, _, _, err = readAgyExport(root, agyFullTranscriptPath, fullFile, conversation, lastFull, agyRevision{}, now, allowAppend)
		}
		if err != nil {
			files.full = nil // Retry the optional source on the next poll.
		} else if full != nil && restoreAgyFullText(steps, full.fold.steps, rev.steps) {
			rev.full = full.file
		}
	}
	files.unverifiedAppend = primary.unverifiedAppend || (full != nil && full.unverifiedAppend)
	// errors Antigravity showed only on its screen, at the indexes its export skipped (agyscreenerror.go)
	steps = withAgyScreenErrors(steps, screenErrs)

	if hasOld && old.branch == rev.branch {
		rev.rewrite = old.rewrite
		fullChanged := !sameAgyExport(old.full, rev.full) || (rev.full != nil && full != lastFull)
		if (prefixChanged || fullChanged) && agyStepsRewritten(old.steps, rev.steps) {
			rev.rewrite = agyDigest(fmt.Sprintf("%s:%x", old.rewrite, rev.hash))
		}
	}
	var receipts map[string]bool
	if receiptsFile != nil {
		data, readErr := root.ReadFile(agyWakeReceipts)
		latest, statErr := root.Lstat(agyWakeReceipts)
		if readErr != nil || statErr != nil || !sameAgyExport(receiptsFile, latest) {
			files.receipts = nil
		}
		if readErr == nil {
			receipts = make(map[string]bool)
			for row := range strings.SplitSeq(string(data), "\n") {
				if row = strings.TrimRight(row, "\r"); row != "" {
					receipts[row] = true
				}
			}
		}
	}
	h := mapAgySteps(steps, info.ModTime(), receipts)
	markTextLang(h.items)
	h.token = empty.token
	if rev.branch != "" || rev.native != "" || rev.rewrite != "" {
		h.token += ":" + rev.branch + ":" + rev.native + ":" + rev.rewrite
	}
	if h.observedWakeRevision != "" {
		h.token += ":wake:" + h.observedWakeRevision
	}

	n.mu.Lock()
	n.agyRevisions.put(revisionKey, rev)
	n.agyRememberSnapshot(key, files, primary, full, h)
	n.mu.Unlock()
	return h, files, nil
}

// The LRU belongs to the node. A watch retains only file evidence, never a
// projection. Charge export bytes and a per-row allowance for decoded objects.
func (n *Node) agyRememberSnapshot(key string, files *agyPaneFiles, primary, full *agyParsed, h agyHistory) {
	if n.agySnapshots == nil {
		n.agySnapshots = newLRU[string, *agyPaneSnapshot](agySnapshotsKept)
	}
	if old, ok := n.agySnapshots.get(key); ok {
		n.agySnapshotBytes -= old.weight
		n.agySnapshots.delete(key)
	}
	weight := 2*primary.file.Size() + 1024*int64(cap(primary.fold.steps)+cap(h.items))
	if full != nil {
		weight += 2*full.file.Size() + 1024*int64(cap(full.fold.steps))
	}
	if weight > agySnapshotBudget {
		return
	}
	for n.agySnapshots.len() == agySnapshotsKept || n.agySnapshotBytes+weight > agySnapshotBudget {
		old := n.agySnapshots.removeOldest()
		n.agySnapshotBytes -= old.weight
	}
	n.agySnapshotBytes += weight
	n.agySnapshots.put(key, &agyPaneSnapshot{files: files, primary: primary, full: full, history: h, weight: weight})
}

func (n *Node) agyForgetSnapshot(key string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.agySnapshots != nil {
		if old, ok := n.agySnapshots.get(key); ok {
			n.agySnapshotBytes -= old.weight
			n.agySnapshots.delete(key)
		}
	}
}

func readAgyExport(root *os.Root, source string, info os.FileInfo, conversation string, last *agyParsed, old agyRevision, now time.Time, allowAppend bool) (*agyParsed, bool, bool, error) {
	if last != nil && sameAgyExport(info, last.file) && agyExportReusable(info, now) && !last.unverifiedAppend {
		return last, false, true, nil
	}
	f, err := root.Open(source)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, false, errAgyExportChanged
	}
	if err != nil {
		return nil, false, false, err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || !before.Mode().IsRegular() || !sameAgyExport(info, before) {
		return nil, false, false, errAgyExportChanged
	}

	parsed := &agyParsed{file: info, fold: agyFold{conversation: conversation}, digest: sha256.New(), verifiedAt: now}
	var raw []byte
	if allowAppend && last.appendable(info, now) {
		// An append has a growing inode and an unchanged bounded prefix
		// witness. Recheck all bytes after the writer settles and periodically
		// during continuous writes, which also catches edits between witnesses.
		raw = parsed.readAppend(f, info.Size(), last)
	}
	if raw == nil {
		raw, err = agyReadAt(f, 0, info.Size())
		if errors.Is(err, io.EOF) {
			return nil, false, false, errAgyExportChanged
		}
		if err != nil {
			return nil, false, false, err
		}
	}
	after, err := f.Stat()
	if err != nil || !sameAgyExport(info, after) {
		return nil, false, false, errAgyExportChanged
	}
	stat := root.Stat
	if source == agyFullTranscriptPath {
		stat = root.Lstat
	}
	current, err := stat(source)
	if err != nil || !sameAgyExport(info, current) {
		return nil, false, false, errAgyExportChanged
	}

	raw = raw[:bytes.LastIndexByte(raw, '\n')+1]
	prefixChanged := false
	unchanged := false
	if parsed.length == 0 {
		fullRaw := raw
		parsed.head = sha256.Sum256(fullRaw[:min(len(fullRaw), agyAppendAnchor)])
		parsed.tail = sha256.Sum256(fullRaw[max(0, len(fullRaw)-agyAppendAnchor):])
		// A full read can still prove the old fold is valid. In particular,
		// polling a recent unchanged file should not decode its records again.
		var lastHash []byte
		if last != nil && last.length <= len(fullRaw) && os.SameFile(info, last.file) {
			parsed.digest.Write(fullRaw[:last.length])
			lastHash = parsed.digest.Sum(nil)
			if bytes.Equal(lastHash, last.digestSum[:]) {
				parsed.length, parsed.fold, parsed.hasData = last.length, last.fold, last.hasData
				raw = fullRaw[last.length:]
				if len(raw) == 0 {
					unchanged = true
				} else {
					parsed.fold.steps = slices.Clone(last.fold.steps)
				}
			} else {
				parsed.digest.Reset()
			}
		}
		if old.length > len(fullRaw) {
			prefixChanged = true
		} else if old.length > 0 {
			if lastHash != nil && old.length == last.length {
				prefixChanged = !bytes.Equal(lastHash, old.hash[:])
			} else {
				prefixChanged = sha256.Sum256(fullRaw[:old.length]) != old.hash
			}
		}
	}
	if len(raw) > 0 {
		parsed.fold.add(raw)
		parsed.digest.Write(raw)
		parsed.hasData = parsed.hasData || len(bytes.TrimSpace(raw)) > 0
		parsed.length += len(raw)
	}
	parsed.digest.Sum(parsed.digestSum[:0])
	return parsed, prefixChanged, unchanged, nil
}

func (p *agyParsed) appendable(info os.FileInfo, now time.Time) bool {
	age := now.Sub(info.ModTime())
	return p != nil && p.length > 0 && os.SameFile(info, p.file) && info.Size() > p.file.Size() &&
		!info.ModTime().Before(p.file.ModTime()) && age >= 0 && age <= agyExportSettle &&
		now.Sub(p.verifiedAt) < agyAppendVerifyInterval && p.file.Size()-int64(p.length) <= agyPartialLineLimit
}

// readAppend returns the bytes after the last complete record. Read the tail
// witness and the suffix together so completing a partial record needs no buffer.
func (p *agyParsed) readAppend(f *os.File, size int64, last *agyParsed) []byte {
	digest, ok := last.digest.(hash.Cloner)
	if !ok {
		return nil
	}
	next, err := digest.Clone()
	if err != nil {
		return nil
	}
	anchor := min(last.length, agyAppendAnchor)
	head, err := agyReadAt(f, 0, int64(anchor))
	if err != nil || sha256.Sum256(head) != last.head {
		return nil
	}
	raw, err := agyReadAt(f, int64(last.length-anchor), size)
	if err != nil || sha256.Sum256(raw[:anchor]) != last.tail {
		return nil
	}
	p.length, p.digest, p.fold, p.hasData, p.head = last.length, next, last.fold, last.hasData, last.head
	p.fold.steps = slices.Clone(last.fold.steps)
	p.verifiedAt = last.verifiedAt
	p.unverifiedAppend = true
	lastLine := bytes.LastIndexByte(raw[anchor:], '\n') + 1 + anchor
	p.tail = sha256.Sum256(raw[max(0, lastLine-agyAppendAnchor):lastLine])
	if last.length < agyAppendAnchor {
		p.head = sha256.Sum256(raw[:min(lastLine, agyAppendAnchor)])
	}
	return raw[anchor:]
}

func agyReadAt(f *os.File, start, end int64) ([]byte, error) {
	size := end - start
	if size < 0 || int64(int(size)) != size {
		return nil, errors.New("invalid Antigravity export size")
	}
	raw := make([]byte, int(size))
	_, err := f.ReadAt(raw, start)
	return raw, err
}
