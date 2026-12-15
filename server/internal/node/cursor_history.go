package node

// Cursor CLI's own conversations on disk (docs/integrations/runtimes.md "Cursor CLI history"), read by the node itself
// once Cursor is switched on for this computer under Settings › discovered tools: the manager says so with
// node.configure cursor_history, and nothing here reads ~/.cursor before it does. The format is the one the opt-in
// companion reads (integrations/cursor-cli/store.mjs): chats/<workspace>/<uuid>/{meta.json,store.db} names a CLI
// conversation and its working directory, and projects/<cwd slug>/agent-transcripts/<uuid>/<uuid>.jsonl (or
// <uuid>.jsonl) holds its committed records. A transcript without CLI metadata is an editor chat and is skipped.
//
// Rows use the companion's ids (cursor-cli-<uuid>), so while the companion runs its runtime rows win: the live list
// skips ids already seen, sessions.history skips ids a runtime answered, and calls go to the runtime that lists the
// session before they reach this reader. The rows are read-only: no send, no terminal, no modes. A conversation a live
// Cursor pane runs is read through the pane's row instead (cursor_pane.go), switch or no switch, and its row here is
// left out. Rows updated in the last cursorIdleWindow read as idle, as Codex desktop threads do; older ones offline.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionhistory"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	cursorIDPrefix      = "cursor-cli-"
	cursorLabel         = "Cursor CLI"
	cursorScanEvery     = 15 * time.Second // a list this soon after the last scan reuses it
	cursorRecentDays    = 7                // the live list's window, as the companion's rt.recent
	cursorRecentMax     = 80               // and its most rows
	cursorMetaMax       = 8 << 10          // meta.json is a few hundred bytes; a larger one is not Cursor's
	cursorTitleHead     = 32 << 10         // the head read for a title when meta.json has none
	cursorTranscriptMax = 16 << 20         // a larger transcript is listed but not read
	cursorSnapshotsMax  = 12               // parsed transcripts kept
	cursorIdleWindow    = 72 * time.Hour   // a row updated within it reads as idle, as codexDesktopRecent
	// cursorHistoryGen names the projection: v2 has tool_use items (as the companion's prompt-v4), so the apps reload
	// pages read before.
	cursorHistoryGen = "cursor-v2"
)

// cursorWatchEvery is how often a watched Cursor transcript is read for new records (a var for tests).
var cursorWatchEvery = 2 * time.Second

var cursorUUID = lazyre.New(`(?i)^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$`)

// cursorRoot is Cursor's data directory: PERSONA_CURSOR_HOME when set (as for the companion), else <home>/.cursor.
func cursorRoot(home string) string {
	if d := strings.TrimSpace(os.Getenv("PERSONA_CURSOR_HOME")); d != "" {
		return d
	}
	return filepath.Join(home, ".cursor")
}

// cursorSessionID is the session id of a native Cursor conversation id, "" when it is not one.
func cursorSessionID(native string) string {
	if !cursorUUID.MatchString(native) {
		return ""
	}
	return cursorIDPrefix + native
}

// cursorChat is one CLI conversation as its metadata and transcript tell it.
type cursorChat struct {
	ID       string // cursor-cli-<uuid>
	Path     string // the transcript
	Cwd      string
	Title    string
	Modified time.Time // the transcript's mtime: when it was last written
}

type cursorTitleEntry struct {
	mtime time.Time
	size  int64
	title string
}

// cursorSnapshot is a transcript read up to its last committed line.
type cursorSnapshot struct {
	path    string
	mtime   time.Time
	size    int64
	length  int      // committed bytes read
	digest  [32]byte // of those bytes
	history string
	toSeq   int
	items   []proto.Item
}

// cursorState is the node's Cursor reader: whether it is on, the scan's cache, parsed transcripts and watches.
type cursorState struct {
	on atomic.Bool

	mu     sync.Mutex
	root   string
	at     time.Time
	titles map[string]cursorTitleEntry
	order  []cursorChat // newest first
	byID   map[string]cursorChat

	smu   sync.Mutex
	snaps map[string]*cursorSnapshot
	lru   []string

	wmu     sync.Mutex
	watches map[string]*cursorWatchHandle

	hooksMu   sync.Mutex
	hooksWait sync.WaitGroup
}

// cursorWatchHandle is one watch's stop; a newer watch of the same session replaces it.
// stored distinguishes a read-only stored-history watch from a live Cursor pane watch (which also uses a
// cursor-cli-<uuid> session id once linked, cursor_pane.go).
type cursorWatchHandle struct {
	cancel context.CancelFunc
	stored bool
}

// setCursorHistory turns the reader on or off (node.configure cursor_history). Off forgets what was read and stops
// stored-history watches (leaving live Cursor pane watches running); a change re-lists the sessions.
func (n *Node) setCursorHistory(on bool) {
	c := &n.cursor
	if c.on.Swap(on) == on {
		return
	}
	if !on {
		c.mu.Lock()
		c.root, c.at, c.titles, c.order, c.byID = "", time.Time{}, nil, nil, nil
		c.mu.Unlock()
		c.smu.Lock()
		c.snaps, c.lru = nil, nil
		c.smu.Unlock()
		c.wmu.Lock()
		for id, w := range c.watches {
			if w.stored { // a pane's watch is the pane's, even when its session id is cursor-cli-<uuid> (cursor_pane.go)
				w.cancel()
				delete(c.watches, id)
			}
		}
		c.wmu.Unlock()
	} else {
		n.ensureCursorHooksAsync()
	}
	n.notifySessionsSoon()
}

// cursorChats is every CLI conversation, newest first: nil while the reader is off, cached for cursorScanEvery.
func (n *Node) cursorChats() []cursorChat {
	c := &n.cursor
	if !c.on.Load() {
		return nil
	}
	root := cursorRoot(n.home)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.root == root && time.Since(c.at) < cursorScanEvery {
		return c.order
	}
	if c.root != root {
		c.titles = nil
	}
	c.order, c.titles = scanCursor(root, c.titles)
	c.byID = make(map[string]cursorChat, len(c.order))
	for _, ch := range c.order {
		c.byID[ch.ID] = ch
	}
	c.root, c.at = root, time.Now()
	return c.order
}

// cursorChat is the conversation id names, when the reader is on and has it.
func (n *Node) cursorChat(id string) (cursorChat, bool) {
	if !strings.HasPrefix(id, cursorIDPrefix) || !n.cursor.on.Load() {
		return cursorChat{}, false
	}
	n.cursorChats()
	c := &n.cursor
	c.mu.Lock()
	ch, ok := c.byID[id]
	c.mu.Unlock()
	return ch, ok
}

type cursorMeta struct {
	HasConversation bool   `json:"hasConversation"`
	Cwd             string `json:"cwd"`
	Title           string `json:"title"`
}

// scanCursor reads the CLI metadata, then each project's transcripts; titles caches transcript titles by path.
func scanCursor(root string, titles map[string]cursorTitleEntry) ([]cursorChat, map[string]cursorTitleEntry) {
	metas := map[string]cursorMeta{}
	chats := filepath.Join(root, "chats")
	for _, ws := range cursorDirs(chats) {
		for _, native := range cursorDirs(filepath.Join(chats, ws)) {
			if !cursorUUID.MatchString(native) {
				continue
			}
			lower := strings.ToLower(native)
			if _, seen := metas[lower]; seen {
				continue
			}
			dir := filepath.Join(chats, ws, native)
			if st, err := os.Lstat(filepath.Join(dir, "store.db")); err != nil || !st.Mode().IsRegular() {
				continue
			}
			m, ok := readCursorMeta(filepath.Join(dir, "meta.json"))
			if !ok || !m.HasConversation || !filepath.IsAbs(m.Cwd) {
				continue
			}
			metas[lower] = m
		}
	}
	kept := map[string]cursorTitleEntry{}
	byID := map[string]cursorChat{}
	consider := func(native, path string) {
		lower := strings.ToLower(native)
		m, ok := metas[lower]
		if !ok {
			return
		}
		st, err := os.Lstat(path)
		if err != nil || !st.Mode().IsRegular() || st.Size() > cursorTranscriptMax {
			return
		}
		id := cursorIDPrefix + lower
		if prev, ok := byID[id]; ok && !st.ModTime().After(prev.Modified) {
			return
		}
		title := strings.TrimSpace(m.Title)
		if title == "" {
			if e, ok := titles[path]; ok && e.mtime.Equal(st.ModTime()) && e.size == st.Size() {
				title = e.title
			} else {
				title = cursorTranscriptTitle(path)
			}
			kept[path] = cursorTitleEntry{mtime: st.ModTime(), size: st.Size(), title: title}
		}
		byID[id] = cursorChat{ID: id, Path: path, Cwd: m.Cwd, Title: title, Modified: st.ModTime()}
	}
	projects := filepath.Join(root, "projects")
	for _, project := range cursorDirs(projects) {
		folder := filepath.Join(projects, project, "agent-transcripts")
		entries, _ := os.ReadDir(folder)
		for _, e := range entries {
			switch name := e.Name(); {
			case e.IsDir():
				consider(name, filepath.Join(folder, name, name+".jsonl"))
			case e.Type().IsRegular() && strings.HasSuffix(name, ".jsonl"):
				consider(strings.TrimSuffix(name, ".jsonl"), filepath.Join(folder, name))
			}
		}
	}
	out := make([]cursorChat, 0, len(byID))
	for _, ch := range byID {
		out = append(out, ch)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Modified.Equal(out[j].Modified) {
			return out[i].Modified.After(out[j].Modified)
		}
		return out[i].ID < out[j].ID
	})
	return out, kept
}

// cursorDirs are the names of the real directories (not links) in dir.
func cursorDirs(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out
}

func readCursorMeta(path string) (cursorMeta, bool) {
	var m cursorMeta
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() == 0 || st.Size() > cursorMetaMax {
		return m, false
	}
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &m) != nil {
		return m, false // Cursor may be replacing it: the next scan reads it again
	}
	return m, true
}

// cursorTranscriptTitle is the first user prompt in the transcript's head, without Cursor's envelope.
func cursorTranscriptTitle(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return cursorLabel
	}
	defer f.Close()
	head := make([]byte, cursorTitleHead)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	if i := bytes.LastIndexByte(head, '\n'); i >= 0 {
		head = head[:i+1]
	} else {
		head = nil
	}
	for _, line := range bytes.Split(head, []byte{'\n'}) {
		rec, ok := parseCursorRecord(line)
		if !ok || rec.Role != "user" {
			continue
		}
		for _, text := range rec.texts() {
			if body, _ := cursorPrompt(text); strings.TrimSpace(body) != "" {
				return snippet(body)
			}
		}
	}
	return cursorLabel
}

// cursorRecord is one transcript line: a message, or another record (turn_ended) that only counts as a line.
type cursorRecord struct {
	Role    string `json:"role"`
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Timestamp   json.RawMessage `json:"timestamp"`
	TS          json.RawMessage `json:"ts"`
	CreatedAt   json.RawMessage `json:"created_at"`
	CreatedAtJS json.RawMessage `json:"createdAt"`
	CreatedAtMs json.RawMessage `json:"createdAtMs"`
}

func parseCursorRecord(line []byte) (cursorRecord, bool) {
	var r cursorRecord
	if len(bytes.TrimSpace(line)) == 0 || json.Unmarshal(line, &r) != nil {
		return r, false // an invalid or partial record while Cursor writes
	}
	return r, true
}

// texts are the record's non-blank text parts.
func (r cursorRecord) texts() []string {
	var out []string
	for _, p := range r.parts() {
		if p.Type == "text" {
			out = append(out, p.Text)
		}
	}
	return out
}

// cursorPart is one part of a record the reader shows: a non-blank text, or an assistant's tool call.
type cursorPart struct {
	Type  string          `json:"type"`
	Text  string          `json:"text"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

// parts are the record's shown parts in order: non-blank texts and, in an assistant's record, tool_use calls with a
// name (as the companion's prompt-v4 projection, integrations/cursor-cli/store.mjs).
func (r cursorRecord) parts() []cursorPart {
	var all []cursorPart
	if json.Unmarshal(r.Message.Content, &all) != nil {
		return nil
	}
	out := all[:0]
	for _, p := range all {
		switch {
		case p.Type == "text" && strings.TrimSpace(p.Text) != "":
			out = append(out, p)
		case p.Type == "tool_use" && r.Role == "assistant" && p.Name != "":
			out = append(out, p)
		}
	}
	return out
}

// cursorAppTools are the tool names the apps know under another spelling (runtime-sdk's appToolName). Cursor's own
// names (Shell, Read, Glob…) pass as they are, as in the companion.
var cursorAppTools = map[string]string{"bash": "Bash", "read": "Read", "write": "Write", "edit": "Edit",
	"multi_edit": "MultiEdit", "grep": "Grep", "glob": "Glob", "ls": "LS", "web_fetch": "WebFetch",
	"web_search": "WebSearch", "todo_write": "TodoWrite"}

func cursorToolName(name string) string { return cmpOr(cursorAppTools[name], name) }

// cursorToolInput is a tool call's arguments as the item carries them: an object, clipped to the wire limit; nil
// for anything else.
func cursorToolInput(raw json.RawMessage) json.RawMessage {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' || !json.Valid(raw) {
		return nil
	}
	return transcript.ClipToolInput(raw)
}

var (
	cursorPromptRe = lazyre.New(`(?s)^(?:<timestamp>([^<\r\n]+)</timestamp>\s*)?<user_query>(?:\r?\n)?(.*?)(?:\r?\n)?</user_query>\s*$`)
	cursorStampRe  = lazyre.New(`^(.*?) \(UTC(?:([+-])(\d{1,2})(?::(\d{2}))?)?\)$`)
)

// cursorPrompt strips the timestamp and user_query envelope Cursor wraps interactive prompts in, and returns the
// envelope's time when it has one.
func cursorPrompt(text string) (string, time.Time) {
	m := cursorPromptRe.FindStringSubmatch(text)
	if m == nil {
		return text, time.Time{}
	}
	stamp, body := m[1], m[2]
	if stamp == "" {
		return body, time.Time{}
	}
	z := cursorStampRe.FindStringSubmatch(stamp)
	if z == nil {
		return body, cursorTime(json.RawMessage(strconv.Quote(stamp)))
	}
	hours, _ := strconv.Atoi(cmpOr(z[3], "0"))
	minutes, _ := strconv.Atoi(cmpOr(z[4], "0"))
	if hours >= 24 || minutes >= 60 {
		return body, time.Time{}
	}
	offset := hours*3600 + minutes*60
	if z[2] == "-" {
		offset = -offset
	}
	loc := time.FixedZone("", offset)
	for _, layout := range []string{"Monday, Jan 2, 2006, 3:04 PM", "Mon, Jan 2, 2006, 3:04 PM", "Monday, January 2, 2006, 3:04 PM"} {
		if t, err := time.ParseInLocation(layout, z[1], loc); err == nil {
			return body, t.UTC()
		}
	}
	return body, time.Time{}
}

// cursorTime reads a persisted time field: an RFC 3339 string, or epoch seconds or milliseconds.
func cursorTime(raw json.RawMessage) time.Time {
	if len(raw) == 0 {
		return time.Time{}
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.000Z0700", "2006-01-02 15:04:05Z07:00"} {
			if t, err := time.Parse(layout, s); err == nil && t.Unix() > 0 {
				return t.UTC()
			}
		}
		return time.Time{}
	}
	var f float64
	if json.Unmarshal(raw, &f) != nil || f <= 0 {
		return time.Time{}
	}
	if f < 1e11 {
		f *= 1000
	}
	return time.UnixMilli(int64(f)).UTC()
}

func cursorDigest(b []byte) [32]byte { return sha256.Sum256(b) }

// readCursorSnapshot reads the transcript's committed lines (a newline commits a record). A file that grew from what
// prev read keeps prev's items and history and parses only the new lines; one rewritten in place gets a new history,
// so the apps reload it rather than mix two versions.
func readCursorSnapshot(id, path string, prev *cursorSnapshot) (*cursorSnapshot, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, &rpc.Error{Code: codeNotFound, Message: "Cursor CLI transcript not found"}
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, &rpc.Error{Code: codeNotFound, Message: "Cursor CLI transcript not found"}
	}
	if st.Size() > cursorTranscriptMax {
		return nil, &rpc.Error{Code: "transcript_too_large", Message: "Cursor CLI transcript exceeds the supported read size"}
	}
	if prev != nil && prev.path == path && prev.size == st.Size() && prev.mtime.Equal(st.ModTime()) {
		return prev, nil
	}
	data, err := io.ReadAll(io.LimitReader(f, cursorTranscriptMax+1))
	if err != nil {
		return nil, err
	}
	data = data[:bytes.LastIndexByte(data, '\n')+1]
	same := prev != nil && prev.path == path && len(data) >= prev.length && cursorDigest(data[:prev.length]) == prev.digest
	s := &cursorSnapshot{path: path, mtime: st.ModTime(), size: st.Size(), length: len(data), digest: cursorDigest(data)}
	content := data
	if same {
		content = data[prev.length:]
		s.items = append([]proto.Item(nil), prev.items...)
		s.toSeq = prev.toSeq
		s.history = prev.history
	} else {
		first := data[:bytes.IndexByte(data, '\n')+1]
		sum := sha256.Sum256(first)
		base := sha256.Sum256([]byte(cursorHistoryGen + ":" + id + ":" + hex.EncodeToString(sum[:])))
		s.history = "cursor-" + hex.EncodeToString(base[:])[:24]
		if prev != nil {
			s.history += "-" + hex.EncodeToString(s.digest[:])[:12]
		}
	}
	fallback := st.ModTime().UTC()
	lines := bytes.Split(content, []byte{'\n'})
	lines = lines[:len(lines)-1] // the empty piece after the last newline
	for _, line := range lines {
		s.toSeq++
		rec, ok := parseCursorRecord(line)
		if !ok || (rec.Role != "user" && rec.Role != "assistant") {
			continue
		}
		for i, part := range rec.parts() {
			text := part.Text
			var envelope time.Time
			if rec.Role == "user" && part.Type == "text" {
				text, envelope = cursorPrompt(text)
			}
			ts := fallback
			for _, t := range []time.Time{cursorTime(rec.Timestamp), cursorTime(rec.TS), envelope,
				cursorTime(rec.CreatedAt), cursorTime(rec.CreatedAtJS), cursorTime(rec.CreatedAtMs)} {
				if !t.IsZero() {
					ts = t
					break
				}
			}
			it := proto.Item{ID: fmt.Sprintf("%d#%d", s.toSeq, i), Seq: s.toSeq, TS: ts, Role: rec.Role, Kind: "text", Text: text}
			if part.Type == "tool_use" {
				it.Kind, it.Text, it.ToolName, it.ToolInput = "tool_use", "", cursorToolName(part.Name), cursorToolInput(part.Input)
			}
			s.items = append(s.items, it)
		}
	}
	return s, nil
}

// cursorSnapshot is the conversation's transcript as it is now, from the cache when it has not changed.
func (n *Node) cursorSnapshot(id string) (*cursorSnapshot, error) {
	ch, ok := n.cursorChat(id)
	if !ok {
		return nil, &rpc.Error{Code: codeNotFound, Message: "Cursor CLI session not found"}
	}
	return n.cursorSnapshotAt(id, ch.ID, ch.Path)
}

// cursorSnapshotAt reads the transcript at path of conversation native (cursor-cli-<uuid>), cached under key: the
// conversation's own id, or the id of the pane row that runs it (cursor_pane.go).
func (n *Node) cursorSnapshotAt(key, native, path string) (*cursorSnapshot, error) {
	id := key
	c := &n.cursor
	c.smu.Lock()
	prev := c.snaps[id]
	c.smu.Unlock()
	s, err := readCursorSnapshot(native, path, prev)
	if err != nil {
		return nil, err
	}
	c.smu.Lock()
	defer c.smu.Unlock()
	if c.snaps == nil {
		c.snaps = map[string]*cursorSnapshot{}
	}
	if _, had := c.snaps[id]; had {
		for i, k := range c.lru {
			if k == id {
				c.lru = append(c.lru[:i], c.lru[i+1:]...)
				break
			}
		}
	}
	c.snaps[id] = s
	c.lru = append(c.lru, id)
	for len(c.lru) > cursorSnapshotsMax {
		delete(c.snaps, c.lru[0])
		c.lru = c.lru[1:]
	}
	return s, nil
}

// cursorRow is the conversation's read-only row: idle when it was updated within cursorIdleWindow (as a recent Codex
// desktop thread, so the apps' running list shows it), offline before.
func cursorRow(ch cursorChat) proto.Session {
	return cursorRowAt(ch, time.Now())
}

func cursorRowAt(ch cursorChat, now time.Time) proto.Session {
	status := proto.StatusOffline
	if now.Sub(ch.Modified) < cursorIdleWindow {
		status = proto.StatusIdle
	}
	return proto.Session{
		SessionID: ch.ID, Agent: cursorAgent, Status: status,
		Title: ch.Title, Cwd: ch.Cwd, UpdatedAt: ch.Modified, Rev: ch.Modified.UnixMilli(),
		Capabilities: &proto.SessionCapabilities{Read: true},
	}
}

// cursorOfflineRows are the recent conversations no live row covers (a running companion's among them): the newest
// cursorRecentMax of the last cursorRecentDays, as the companion lists them.
func (n *Node) cursorOfflineRows(seen map[string]bool) []proto.Session {
	var out []proto.Session
	since := time.Now().Add(-cursorRecentDays * 24 * time.Hour)
	for _, ch := range n.cursorChats() {
		if len(out) >= cursorRecentMax || ch.Modified.Before(since) {
			break // newest first
		}
		if seen[ch.ID] {
			continue
		}
		out = append(out, cursorRow(ch))
	}
	return out
}

// cursorHistory lists every conversation updated in the window, whatever its age. runtimeIDs are the ids a runtime
// (the companion) already answered for. Persona starts none of them, so a node listing only Persona's own lists none.
func (n *Node) cursorHistory(q historywire.Query, ownedOnly bool, runtimeIDs map[string]bool) []sessionhistory.Item[historywire.Row] {
	if ownedOnly {
		return nil
	}
	keep := n.keptSessions()
	linked := n.cursorPanes.linkedIDs()
	var out []sessionhistory.Item[historywire.Row]
	for _, ch := range n.cursorChats() {
		if runtimeIDs[ch.ID] || linked[ch.ID] || !q.In(ch.Modified) || !n.sessionScopeAllows(ch.Cwd) || n.restBlocked(ch.ID, ch.Cwd, keep) {
			continue
		}
		var r historywire.Row
		r.Session = cursorRow(ch)
		r.Source = historySourceCursor
		r.ActiveAt = ch.Modified
		out = append(out, n.historyItem(r))
	}
	return sessionhistory.Sorted(out)
}

// cursorStored: a call about a Cursor CLI conversation this reader answers (a live pane or a runtime listing it comes first).
func (n *Node) cursorStored(method, id string) bool {
	if !strings.HasPrefix(method, "session.") || method == "session.start" {
		return false
	}
	if _, live := n.agent(id); live {
		return false
	}
	_, ok := n.cursorChat(id)
	return ok
}

type cursorItemsParams struct {
	SessionID         string   `json:"session_id"`
	FromSeq           int      `json:"from_seq"`
	ThroughSeq        int      `json:"through_seq"`
	BeforeSeq         int      `json:"before_seq"`
	UserInputs        bool     `json:"user_inputs"`
	MetaOnly          bool     `json:"meta_only"`
	Highlights        bool     `json:"highlights"`
	PendingToolUseIDs []string `json:"pending_tool_use_ids"`
	StarredItemIDs    []string `json:"starred_item_ids"`
	ItemID            string   `json:"item_id"`
	ID                string   `json:"id"`
	SinceSeq          int      `json:"since_seq"`
}

// cursorItems is one session.items page: a seq range (from_seq..through_seq, as chat navigation asks), else the
// node's disk-transcript paging.
func (n *Node) cursorItems(id string, raw json.RawMessage) (map[string]any, error) {
	s, err := n.cursorSnapshot(id)
	if err != nil {
		return nil, err
	}
	return cursorItemsOf(s, raw), nil
}

// cursorItemsOf is one session.items page of a read transcript.
func cursorItemsOf(s *cursorSnapshot, raw json.RawMessage) map[string]any {
	var p cursorItemsParams
	_ = json.Unmarshal(raw, &p)
	if p.ThroughSeq > 0 {
		page := []proto.Item{}
		for _, it := range s.items {
			if it.Seq >= p.FromSeq && it.Seq <= p.ThroughSeq {
				page = append(page, it)
			}
		}
		return map[string]any{"items": page, "more": false, "history": s.history, "to_seq": min(p.ThroughSeq, s.toSeq)}
	}
	page := diskItemsPage(s.items, s.toSeq, s.history, raw)
	if items, _ := page["items"].([]proto.Item); items == nil {
		page["items"] = []proto.Item{}
	}
	return page
}

// cursorOfflineCalls answers the calls about a stored Cursor CLI conversation: its pages, items, info and watch.
// Everything that would drive the conversation is refused: it is read-only here.
func (n *Node) cursorOfflineCalls(ctx context.Context, method, id string, params json.RawMessage) (any, error) {
	snap := func() (*cursorSnapshot, error) { return n.cursorSnapshot(id) }
	info := func() map[string]any {
		ch, _ := n.cursorChat(id)
		return map[string]any{"session_id": id, "agent": cursorAgent, "cwd": ch.Cwd, "transcript_path": "",
			"context_tokens": 0, "output_tokens": 0, "compactions": 0, "turns": 0, "usage_unknown": true}
	}
	if res, err, handled := n.cursorReadCalls(ctx, method, id, params, snap, info, true); handled {
		return res, err
	}
	return nil, errRuntimeUnsupported(cursorLabel, "这个操作（只读）")
}

// cursorReadCalls answers the reading calls about a Cursor conversation whose transcript snap reads: pages, items,
// info and the watch (stored: true for a read-only stored-history watch, which stops when snap no longer finds the
// transcript or when cursor_history turns off; false for a live Cursor pane watch). handled false for any other method.
func (n *Node) cursorReadCalls(ctx context.Context, method, id string, params json.RawMessage,
	snap func() (*cursorSnapshot, error), info func() map[string]any, stored bool) (any, error, bool) {
	read := func(q any) (json.RawMessage, error) {
		b, err := json.Marshal(q)
		if err != nil {
			return nil, err
		}
		s, err := snap()
		if err != nil {
			return nil, err
		}
		return json.Marshal(cursorItemsOf(s, b))
	}
	var p cursorItemsParams
	_ = json.Unmarshal(params, &p)
	switch method {
	case "session.items":
		if p.UserInputs {
			if p.Highlights {
				res, err := n.runtimeUserInputsWithHighlights(ctx, id, p.BeforeSeq, p.MetaOnly, p.PendingToolUseIDs, p.StarredItemIDs, read)
				return res, err, true
			}
			res, err := n.runtimeUserInputs(ctx, id, p.BeforeSeq, p.MetaOnly, read)
			return res, err, true
		}
		s, err := snap()
		if err != nil {
			return nil, err, true
		}
		return cursorItemsOf(s, params), nil, true
	case proto.MethodSessionInputPreviews, proto.MethodSessionItemsWindow:
		res, err := serveSessionNavigation(ctx, runtimeNavigation{node: n, read: read}, method, params)
		return res, err, true
	case "session.item":
		s, err := snap()
		if err != nil {
			return nil, err, true
		}
		want := cmpOr(p.ItemID, p.ID)
		for _, it := range s.items {
			if it.ID == want {
				return it, nil, true
			}
		}
		return nil, &rpc.Error{Code: codeNotFound, Message: "no item"}, true
	case "session.image", "session.visualization":
		return nil, &rpc.Error{Code: codeNotFound, Message: "no item"}, true
	case "session.info":
		return info(), nil, true
	case "session.watch":
		n.cursorWatchWith(rpc.ConnContext(ctx), id, snap, stored)
		return okResult(nil), nil, true
	case "session.unwatch":
		n.cursorUnwatch(id)
		return okResult(nil), nil, true
	case "session.seen":
		return okResult(nil), nil, true
	}
	return nil, nil, false
}

// cursorWatch follows the transcript for as long as the hub connection (parent) lasts or until session.unwatch:
// committed records are pushed as session.items continuing the last read range; a rewrite pushes the new history
// with no items, so the apps fetch the replacement.
func (n *Node) cursorWatch(parent context.Context, id string) {
	n.cursorWatchWith(parent, id, func() (*cursorSnapshot, error) { return n.cursorSnapshot(id) }, true)
}

// cursorWatchWith is cursorWatch over any reader of the transcript: a pane's link can change (a /new in the pane) or
// come later (stored false), and each change of transcript is pushed as a new history.
func (n *Node) cursorWatchWith(parent context.Context, id string, snap func() (*cursorSnapshot, error), stored bool) {
	c := &n.cursor
	c.wmu.Lock()
	if c.watches == nil {
		c.watches = map[string]*cursorWatchHandle{}
	}
	if w, ok := c.watches[id]; ok {
		w.cancel()
	}
	ctx, cancel := context.WithCancel(parent)
	handle := &cursorWatchHandle{cancel: cancel, stored: stored}
	c.watches[id] = handle
	c.wmu.Unlock()
	before, _ := snap()
	go func() {
		defer func() {
			c.wmu.Lock()
			if c.watches[id] == handle {
				delete(c.watches, id)
			}
			c.wmu.Unlock()
			cancel()
		}()
		t := time.NewTicker(cursorWatchEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			now, err := snap()
			if err != nil {
				if rpcCode(err) == codeNotFound && stored {
					return
				}
				continue
			}
			if now != before {
				n.pushCursorItems(id, before, now)
			}
			before = now
		}
	}()
}

func (n *Node) cursorUnwatch(id string) {
	c := &n.cursor
	c.wmu.Lock()
	if w, ok := c.watches[id]; ok {
		w.cancel()
		delete(c.watches, id)
	}
	c.wmu.Unlock()
}

// pushCursorItems sends what changed between two reads of a watched transcript.
func (n *Node) pushCursorItems(id string, before, now *cursorSnapshot) {
	if n.peer == nil || before != nil && now.toSeq == before.toSeq && now.history == before.history {
		return
	}
	if before == nil || now.history != before.history {
		_ = n.peer.NotifyBulk(context.Background(), "session.items",
			withSpan(map[string]any{"session_id": id, "items": []proto.Item{}}, transcript.Span{History: now.history, To: now.toSeq}, false))
		return
	}
	var fresh []proto.Item
	for _, it := range now.items {
		if it.Seq > before.toSeq {
			fresh = append(fresh, it)
		}
	}
	_ = n.peer.NotifyBulk(context.Background(), "session.items",
		withSpan(map[string]any{"session_id": id, "items": nonNil(fresh)}, transcript.Span{History: now.history, From: before.toSeq, To: now.toSeq}, true))
}
