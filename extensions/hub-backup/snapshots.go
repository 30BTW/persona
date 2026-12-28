//persona:layer library
package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	maxSnapshotScanEntries = 500 // hard cap on directory entries inspected per scan
	maxSnapshotSizeEntries = 64  // bounded entries inspected inside one snapshot for size/markers
	maxSnapshotSubdirDepth = 1   // inspect the snapshot root plus one nested directory level
	snapshotScanBatch      = 32
	snapshotSizeBatch      = 16
)

// SnapshotKind identifies where a snapshot entry lives in the backup layout.
type SnapshotKind string

const (
	SnapshotKindDBDaily    SnapshotKind = "db_daily"
	SnapshotKindDBWeekly   SnapshotKind = "db_weekly"
	SnapshotKindFilesDaily SnapshotKind = "files_daily"
	SnapshotKindRoot       SnapshotKind = "snapshot"
)

// SnapshotListState describes whether the local snapshot list could be read.
type SnapshotListState string

const (
	SnapshotStateOK             SnapshotListState = "ok"
	SnapshotStateExternal       SnapshotListState = "external"
	SnapshotStateNotConfigured  SnapshotListState = "not_configured"
	SnapshotStateSandboxBlocked SnapshotListState = "sandbox_blocked"
	SnapshotStateUnreadable     SnapshotListState = "unreadable"
)

// SnapshotEntry is one real snapshot directory, identified by its basename only.
type SnapshotEntry struct {
	ID          string
	Kind        SnapshotKind
	CreatedAt   time.Time
	SizeBytes   int64
	SizePartial bool
	Latest      bool
	Verified    bool
}

// SnapshotList is the bounded, read-only result of scanning the local backup root.
type SnapshotList struct {
	State         SnapshotListState
	Entries       []SnapshotEntry
	Total         int
	Inspected     int
	Truncated     bool
	ScanTruncated bool
}

type snapshotCandidate struct {
	id        string
	kind      SnapshotKind
	dir       string
	createdAt time.Time
}

// scanSnapshots lists real local snapshot directories under the configured backup root. It never
// follows symlinks, rejects non-directory entries, inspects at most maxSnapshotScanEntries
// directory entries in total, and computes sizes with a bounded depth and entry budget.
func scanSnapshots(cfg Config, limit int) SnapshotList {
	if limit <= 0 {
		limit = defaultSnapshotLimit
	}
	if limit > maxSnapshotLimit {
		limit = maxSnapshotLimit
	}
	if cfg.Mode != ModeBuiltin {
		return SnapshotList{State: SnapshotStateExternal}
	}
	root := strings.TrimSpace(cfg.Builtin.BackupDir)
	if root == "" {
		return SnapshotList{State: SnapshotStateNotConfigured}
	}
	info, err := os.Lstat(root)
	if err != nil {
		switch {
		case errors.Is(err, os.ErrNotExist):
			return SnapshotList{State: SnapshotStateOK}
		case errors.Is(err, os.ErrPermission):
			return SnapshotList{State: SnapshotStateSandboxBlocked}
		default:
			return SnapshotList{State: SnapshotStateUnreadable}
		}
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return SnapshotList{State: SnapshotStateUnreadable}
	}

	targets := []struct {
		rel  string
		kind SnapshotKind
		pat  *regexp.Regexp
	}{
		{"", SnapshotKindRoot, snapDirPattern},
		{"db/daily", SnapshotKindDBDaily, snapDirPattern},
		{"db/weekly", SnapshotKindDBWeekly, weekDirPattern},
		{"files/daily", SnapshotKindFilesDaily, snapDirPattern},
	}

	budget := maxSnapshotScanEntries
	inspected := 0
	scanTruncated := false
	restricted := false
	unreadable := false
	var candidates []snapshotCandidate
	for _, t := range targets {
		dir := root
		if t.rel != "" {
			ok, perm := realSubdir(root, t.rel)
			if !ok {
				if perm {
					restricted = true
				}
				continue
			}
			dir = filepath.Join(root, filepath.FromSlash(t.rel))
		}
		names, truncated, n, rerr := readDirNamesBounded(dir, &budget)
		inspected += n
		if truncated {
			scanTruncated = true
		}
		if rerr != nil {
			if t.rel == "" {
				if errors.Is(rerr, os.ErrPermission) {
					return SnapshotList{State: SnapshotStateSandboxBlocked}
				}
				return SnapshotList{State: SnapshotStateUnreadable}
			}
			if errors.Is(rerr, os.ErrPermission) {
				restricted = true
			} else {
				unreadable = true
			}
			continue
		}
		for _, name := range names {
			if !t.pat.MatchString(name) {
				continue
			}
			full := filepath.Join(dir, name)
			li, lerr := os.Lstat(full)
			if lerr != nil {
				continue
			}
			if li.Mode()&os.ModeSymlink != 0 || !li.IsDir() {
				continue
			}
			at, ok := snapshotNameTime(name, t.kind)
			if !ok {
				continue
			}
			candidates = append(candidates, snapshotCandidate{
				id:        name,
				kind:      t.kind,
				dir:       full,
				createdAt: at.UTC(),
			})
		}
	}

	if len(candidates) == 0 {
		switch {
		case restricted:
			return SnapshotList{State: SnapshotStateSandboxBlocked, Inspected: inspected, ScanTruncated: scanTruncated}
		case unreadable:
			return SnapshotList{State: SnapshotStateUnreadable, Inspected: inspected, ScanTruncated: scanTruncated}
		}
	}

	slices.SortFunc(candidates, func(a, b snapshotCandidate) int {
		if c := b.createdAt.Compare(a.createdAt); c != 0 {
			return c
		}
		if c := strings.Compare(string(a.kind), string(b.kind)); c != 0 {
			return c
		}
		return strings.Compare(b.id, a.id)
	})

	latestIdx := make(map[int]bool)
	seenKind := make(map[SnapshotKind]bool)
	for i, c := range candidates {
		if !seenKind[c.kind] {
			seenKind[c.kind] = true
			latestIdx[i] = true
		}
	}

	total := len(candidates)
	truncated := total > limit
	if truncated {
		candidates = candidates[:limit]
	}
	entries := make([]SnapshotEntry, 0, len(candidates))
	for i, c := range candidates {
		ins := inspectSnapshotDir(c.dir)
		verified := false
		switch c.kind {
		case SnapshotKindDBDaily, SnapshotKindDBWeekly:
			verified = ins.hasSHA256SUMS && ins.hasDump
		case SnapshotKindFilesDaily:
			verified = ins.hasHubJSON
		default:
			verified = (ins.hasSHA256SUMS && ins.hasDump) || ins.hasHubJSON
		}
		entries = append(entries, SnapshotEntry{
			ID:          c.id,
			Kind:        c.kind,
			CreatedAt:   c.createdAt.UTC(),
			SizeBytes:   ins.sizeBytes,
			SizePartial: ins.partial,
			Latest:      latestIdx[i],
			Verified:    verified,
		})
	}
	return SnapshotList{
		State:         SnapshotStateOK,
		Entries:       entries,
		Total:         total,
		Inspected:     inspected,
		Truncated:     truncated,
		ScanTruncated: scanTruncated,
	}
}

// realSubdir verifies every path segment under root is a real directory and never a symlink.
// The second result reports whether a missing permission blocked the check.
func realSubdir(root, rel string) (bool, bool) {
	cur := root
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false, false
		}
		cur = filepath.Join(cur, seg)
		info, err := os.Lstat(cur)
		if err != nil {
			return false, errors.Is(err, os.ErrPermission)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return false, false
		}
	}
	return true, false
}

// readDirNamesBounded reads at most *budget entry names from dir in small batches, decrementing
// *budget for every inspected entry and reporting whether more entries exist past the cap.
func readDirNamesBounded(dir string, budget *int) (names []string, truncated bool, inspected int, err error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, false, 0, err
	}
	defer f.Close()
	for {
		if *budget <= 0 {
			more, _ := f.ReadDir(1)
			return names, len(more) > 0, inspected, nil
		}
		want := snapshotScanBatch
		if want > *budget {
			want = *budget
		}
		batch, rerr := f.ReadDir(want)
		for _, ent := range batch {
			names = append(names, ent.Name())
			inspected++
			*budget--
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return names, false, inspected, nil
			}
			if len(batch) == 0 {
				return names, false, inspected, rerr
			}
			return names, false, inspected, nil
		}
		if len(batch) < want {
			return names, false, inspected, nil
		}
	}
}

func snapshotNameTime(name string, kind SnapshotKind) (time.Time, bool) {
	if kind == SnapshotKindDBWeekly {
		return parseISOWeekStart(name)
	}
	ts, err := time.Parse(snapshotTimeLayout, name)
	if err != nil {
		return time.Time{}, false
	}
	return ts.UTC(), true
}

func parseISOWeekStart(name string) (time.Time, bool) {
	if len(name) != 8 || name[4] != '-' || name[5] != 'W' {
		return time.Time{}, false
	}
	year, err1 := strconv.Atoi(name[:4])
	week, err2 := strconv.Atoi(name[6:])
	if err1 != nil || err2 != nil || year < 1970 || year > 9999 || week < 1 || week > 53 {
		return time.Time{}, false
	}
	jan4 := time.Date(year, time.January, 4, 0, 0, 0, 0, time.UTC)
	wd := int(jan4.Weekday())
	if wd == 0 {
		wd = 7
	}
	monday := jan4.AddDate(0, 0, -(wd-1)).AddDate(0, 0, (week-1)*7)
	y, w := monday.ISOWeek()
	if y != year || w != week {
		return time.Time{}, false
	}
	return monday, true
}

type snapshotInspect struct {
	sizeBytes     int64
	partial       bool
	hasSHA256SUMS bool
	hasDump       bool
	hasHubJSON    bool
}

func isRegularFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular()
}

// inspectSnapshotDir sums regular-file sizes up to maxSnapshotSizeEntries entries and one
// nested directory level, never following symlinks, and detects verification marker files.
func inspectSnapshotDir(dir string) snapshotInspect {
	var out snapshotInspect
	if isRegularFile(filepath.Join(dir, "SHA256SUMS")) {
		out.hasSHA256SUMS = true
	}
	if isRegularFile(filepath.Join(dir, "hub.json")) {
		out.hasHubJSON = true
	}
	budget := maxSnapshotSizeEntries
	type item struct {
		path  string
		depth int
	}
	stack := []item{{path: dir, depth: 0}}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		f, err := os.Open(cur.path)
		if err != nil {
			out.partial = true
			continue
		}
		for {
			if budget <= 0 {
				more, rerr := f.ReadDir(1)
				if len(more) > 0 || len(stack) > 0 || (rerr != nil && !errors.Is(rerr, io.EOF)) {
					out.partial = true
				}
				_ = f.Close()
				return out
			}
			want := snapshotSizeBatch
			if want > budget {
				want = budget
			}
			batch, rerr := f.ReadDir(want)
			for _, ent := range batch {
				budget--
				full := filepath.Join(cur.path, ent.Name())
				li, lerr := os.Lstat(full)
				if lerr != nil {
					out.partial = true
					continue
				}
				mode := li.Mode()
				if mode&os.ModeSymlink != 0 {
					continue
				}
				switch {
				case mode.IsDir():
					if cur.depth < maxSnapshotSubdirDepth {
						stack = append(stack, item{path: full, depth: cur.depth + 1})
					} else {
						out.partial = true
					}
				case mode.IsRegular():
					if size := li.Size(); size > 0 {
						out.sizeBytes += size
					}
					if cur.depth == 0 && strings.HasSuffix(ent.Name(), ".dump") {
						out.hasDump = true
					}
				default:
					// Sockets, devices and FIFOs are not snapshot payload files.
				}
			}
			if rerr != nil {
				if !errors.Is(rerr, io.EOF) {
					out.partial = true
				}
				break
			}
			if len(batch) < want {
				break
			}
		}
		_ = f.Close()
	}
	return out
}
