package cursor

import (
	"context"
	"maps"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// PaneStore holds per-pane Cursor hook reports, launches, open-file probes, transcript path caches,
// and linked conversation IDs. Owned by agentexec/cursor so internal/node keeps thin wiring only.
type PaneStore struct {
	mu       sync.Mutex
	reports  map[string]cursorPaneReport
	launches map[string]cursorLaunch
	guesses  map[string]cursorGuess
	procs    map[string]cursorProcProbe
	paths    map[string]string
	missing  map[string]time.Time
	tails    map[string]cursorTail
	words    map[string]cursorWords
	linked   map[string]string
}

func (c *PaneStore) NoteLaunch(pane, cwd string, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.launches == nil {
		c.launches = map[string]cursorLaunch{}
	}
	c.launches[pane] = cursorLaunch{cwd: cwd, at: at}
	delete(c.reports, pane)
	delete(c.guesses, pane)
	delete(c.procs, pane)
}

func (c *PaneStore) LaunchOf(pane string) (Launch, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	l, ok := c.launches[pane]
	return l, ok
}

func (c *PaneStore) HasLaunch(pane string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.launches[pane]
	return ok
}

func (c *PaneStore) LinkedIDs() map[string]bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]bool, len(c.linked))
	for id := range c.linked {
		out[id] = true
	}
	return out
}

func (c *PaneStore) SetLinked(linked map[string]string) {
	c.mu.Lock()
	c.linked = linked
	c.mu.Unlock()
}

func (c *PaneStore) Report(pane string) (PaneReport, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.reports[pane]
	if !ok || r.conversation == "" {
		return PaneReport{}, false
	}
	if l, ok := c.launches[pane]; ok && r.at.Before(l.at) {
		return PaneReport{}, false
	}
	return r, true
}

func (c *PaneStore) ApplyHook(pane string, h HookInput, transcriptPath string, now time.Time) (changed, ignore bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reports == nil {
		c.reports = map[string]cursorPaneReport{}
	}
	prev, had := c.reports[pane]
	next, ignore := applyPaneHookEvent(prev, had, h, transcriptPath, now)
	if ignore {
		return false, true
	}
	c.reports[pane] = next
	delete(c.guesses, pane)
	delete(c.procs, pane)
	changed = prev.conversation != next.conversation || prev.turnAt.IsZero() != next.turnAt.IsZero() || prev.command != next.command
	return changed, false
}

func (c *PaneStore) ClaimedElsewhere(pane string) map[string]bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[string]bool{}
	for p, r := range c.reports {
		if p != pane && r.conversation != "" {
			out[r.conversation] = true
		}
	}
	for p, pr := range c.procs {
		if p != pane && pr.native != "" {
			out[pr.native] = true
		}
	}
	for p, g := range c.guesses {
		if p != pane && g.native != "" {
			out[g.native] = true
		}
	}
	return out
}

func (c *PaneStore) TranscriptOf(home, native string) string {
	c.mu.Lock()
	if p, ok := c.paths[native]; ok {
		c.mu.Unlock()
		if st, err := os.Lstat(p); err == nil && st.Mode().IsRegular() {
			return p
		}
		c.mu.Lock()
		delete(c.paths, native)
	}
	if at, ok := c.missing[native]; ok && time.Since(at) < cursorGuessEvery {
		c.mu.Unlock()
		return ""
	}
	c.mu.Unlock()
	found := findTranscript(home, native)
	c.mu.Lock()
	defer c.mu.Unlock()
	if found == "" {
		if c.missing == nil {
			c.missing = map[string]time.Time{}
		}
		c.missing[native] = time.Now()
		return ""
	}
	if c.paths == nil {
		c.paths = map[string]string{}
	}
	c.paths[native] = found
	delete(c.missing, native)
	return found
}

func (c *PaneStore) ProcessConversation(home, paneID string, fgPID int) string {
	if fgPID <= 0 || paneID == "" {
		return ""
	}
	c.mu.Lock()
	p, ok := c.procs[paneID]
	c.mu.Unlock()
	if ok && p.pid == fgPID && time.Since(p.checked) < cursorGuessEvery {
		return p.native
	}
	ctx, cancel := context.WithTimeout(context.Background(), cursorOpenFilesTimeout)
	files, readable := cursorOpenFiles(ctx, fgPID)
	cancel()
	native := ""
	if readable {
		native = cursorOpenConversation(cursorRoot(home), files)
	}
	c.mu.Lock()
	if c.procs == nil {
		c.procs = map[string]cursorProcProbe{}
	}
	c.procs[paneID] = cursorProcProbe{pid: fgPID, native: native, checked: time.Now()}
	c.mu.Unlock()
	return native
}

func (c *PaneStore) Guess(home, paneID, title, agentCwd string, startOf func() (Launch, bool)) string {
	c.mu.Lock()
	g, tried := c.guesses[paneID]
	c.mu.Unlock()
	if tried && time.Since(g.checked) < cursorGuessEvery {
		return g.native
	}
	guess := ""
	if launch, ok := startOf(); ok {
		guess = guessConversation(home, title, launch.at, []string{launch.cwd, agentCwd}, c.ClaimedElsewhere(paneID), func(native string) string {
			return c.TranscriptOf(home, native)
		})
	}
	c.mu.Lock()
	if c.guesses == nil {
		c.guesses = map[string]cursorGuess{}
	}
	c.guesses[paneID] = cursorGuess{native: guess, checked: time.Now()}
	c.mu.Unlock()
	return guess
}

// clearGuess removes any cached pane conversation guess so the next Guess rescans disk.
func (c *PaneStore) clearGuess(paneID string) {
	c.mu.Lock()
	delete(c.guesses, paneID)
	c.mu.Unlock()
}

func (c *PaneStore) TranscriptEnded(path string) (ended bool, mtime time.Time, ok bool) {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return false, time.Time{}, false
	}
	c.mu.Lock()
	t, had := c.tails[path]
	c.mu.Unlock()
	if had && t.size == st.Size() && t.mtime.Equal(st.ModTime()) {
		return t.ended, t.mtime, true
	}
	ended, ok = readTranscriptEnded(path, st.Size())
	if !ok {
		return false, time.Time{}, false
	}
	c.mu.Lock()
	if c.tails == nil {
		c.tails = map[string]cursorTail{}
	}
	if len(c.tails) > 64 {
		clear(c.tails)
	}
	c.tails[path] = cursorTail{size: st.Size(), mtime: st.ModTime(), ended: ended}
	c.mu.Unlock()
	return ended, st.ModTime(), true
}

// cursorWords is an agent's last words in a transcript as it was at size and mtime.
type cursorWords struct {
	size  int64
	mtime time.Time
	text  string
}

const (
	cursorWordsTail = 64 << 10 // how much of a transcript's end is read for the last words
	cursorWordsMax  = 512      // transcripts whose last words are kept
)

// DecorateRow is DecoratePaneSession for a list with many panes: rev and updated_at from the file, last_text (when the
// host gave none) from its end, without parsing the transcript.
func (c *PaneStore) DecorateRow(s *proto.Session, path string, makeSnippet func(string) string) {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return
	}
	s.Rev = max(s.Rev, st.Size())
	if s.UpdatedAt.IsZero() || st.ModTime().After(s.UpdatedAt) {
		s.UpdatedAt = st.ModTime().UTC()
	}
	if s.LastText != "" {
		return
	}
	if words := c.lastWords(path, st.Size(), st.ModTime()); words != "" {
		s.LastText = makeSnippet(words)
	}
}

func (c *PaneStore) lastWords(path string, size int64, mtime time.Time) string {
	c.mu.Lock()
	w, had := c.words[path]
	c.mu.Unlock()
	if had && w.size == size && w.mtime.Equal(mtime) {
		return w.text
	}
	w = cursorWords{size: size, mtime: mtime, text: readLastWords(path, size)}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.words == nil || len(c.words) >= cursorWordsMax {
		c.words = map[string]cursorWords{}
	}
	c.words[path] = w
	return w.text
}

func (c *PaneStore) PaneCommand(pane string, now time.Time) string {
	r, ok := c.Report(pane)
	if !ok || r.command == "" || now.Sub(r.commandAt) > cursorCommandFresh {
		return ""
	}
	return r.command
}

// AskTracker remembers when each open Cursor terminal approval card was first seen.
type AskTracker struct {
	mu    sync.Mutex
	first map[string]time.Time
}

func (c *AskTracker) CreatedAt(id string, now time.Time) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.first == nil {
		c.first = map[string]time.Time{}
	}
	if at, ok := c.first[id]; ok {
		return at
	}
	c.first[id] = now
	return now
}

func (c *AskTracker) Keep(open map[string]bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	maps.DeleteFunc(c.first, func(id string, _ time.Time) bool { return !open[id] })
}

func (c *AskTracker) Seen(id string) (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	at, ok := c.first[id]
	return at, ok
}

// HistoryStore caches scanned Cursor + Grok CLI conversations and bounded transcript snapshots.
type HistoryStore struct {
	mu           sync.Mutex
	root         string
	grokRoot     string
	at           time.Time
	titles       map[string]cursorTitleEntry
	order        []Chat
	byID         map[string]Chat
	errs         map[string]error
	cursorDirErr error
	grokDirErr   error

	smu   sync.Mutex
	snaps map[string]*Snapshot
	lru   []string
}

func (c *HistoryStore) Clear() {
	c.mu.Lock()
	c.root, c.grokRoot, c.at, c.titles, c.order, c.byID, c.errs = "", "", time.Time{}, nil, nil, nil, nil
	c.cursorDirErr, c.grokDirErr = nil, nil
	c.mu.Unlock()
	c.smu.Lock()
	c.snaps, c.lru = nil, nil
	c.smu.Unlock()
}

// resetScanTime invalidates the scan throttle timestamp so the next Chats call rescans disk.
func (c *HistoryStore) resetScanTime() {
	c.mu.Lock()
	c.at = time.Time{}
	c.mu.Unlock()
}

func (c *HistoryStore) Chats(home string) []Chat {
	root := cursorRoot(home)
	gRoot := grokRoot(home)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.root == root && c.grokRoot == gRoot && time.Since(c.at) < cursorScanEvery {
		return c.order
	}
	if c.root != root || c.grokRoot != gRoot {
		c.titles = nil
	}
	c.order, c.titles, c.errs, c.cursorDirErr, c.grokDirErr = scanCursorWithErrors(root, gRoot, c.titles)
	c.byID = make(map[string]Chat, len(c.order))
	for _, ch := range c.order {
		c.byID[ch.ID] = ch
	}
	c.root, c.grokRoot, c.at = root, gRoot, time.Now()
	return c.order
}

func (c *HistoryStore) Chat(home, id string) (Chat, bool) {
	ch, ok, _ := c.Lookup(home, id)
	return ch, ok
}

// Lookup resolves an exact Cursor or Grok history session, preserving scan-time errors
// (oversized, non-regular, or unreadable paths) so exact reads never report them as not_found.
func (c *HistoryStore) Lookup(home, id string) (Chat, bool, error) {
	normID, ok := normalizeCursorHistoryID(id)
	if !ok || normID != id {
		return Chat{}, false, nil
	}
	c.Chats(home)
	c.mu.Lock()
	defer c.mu.Unlock()
	if ch, ok := c.byID[normID]; ok {
		return ch, true, nil
	}
	if err, ok := c.errs[normID]; ok {
		return Chat{}, false, err
	}
	if strings.HasPrefix(normID, cursorIDPrefix) && c.cursorDirErr != nil {
		return Chat{}, false, c.cursorDirErr
	}
	if strings.HasPrefix(normID, grokIDPrefix) && c.grokDirErr != nil {
		return Chat{}, false, c.grokDirErr
	}
	return Chat{}, false, nil
}

func (c *HistoryStore) Handles(home, id string) bool {
	_, ok, err := c.Lookup(home, id)
	return ok || err != nil
}

func (c *HistoryStore) SnapshotLookup(home, id string, enabled bool) (*Snapshot, error) {
	if !enabled {
		return c.Snapshot(Chat{}, false)
	}
	ch, ok, err := c.Lookup(home, id)
	if err != nil {
		return nil, err
	}
	return c.Snapshot(ch, ok)
}

func (c *HistoryStore) InfoLookup(home, id string, enabled bool) (*storedInfo, error) {
	if !enabled {
		return c.Info(Chat{}, false)
	}
	ch, ok, err := c.Lookup(home, id)
	if err != nil {
		return nil, err
	}
	return c.Info(ch, ok)
}

func (c *HistoryStore) SnapshotAt(key, native, path string) (*Snapshot, error) {
	c.smu.Lock()
	prev := c.snaps[key]
	c.smu.Unlock()
	s, err := readCursorSnapshot(native, path, prev)
	if err != nil {
		return nil, err
	}
	c.smu.Lock()
	defer c.smu.Unlock()
	if c.snaps == nil {
		c.snaps = map[string]*Snapshot{}
	}
	if _, had := c.snaps[key]; had {
		for i, k := range c.lru {
			if k == key {
				c.lru = append(c.lru[:i], c.lru[i+1:]...)
				break
			}
		}
	}
	c.snaps[key] = s
	c.lru = append(c.lru, key)
	for len(c.lru) > cursorSnapshotsMax {
		delete(c.snaps, c.lru[0])
		c.lru = c.lru[1:]
	}
	return s, nil
}
