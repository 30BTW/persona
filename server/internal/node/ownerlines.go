package node

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The node's private report of the lines written into its Agents' sessions (#22405, step 3 of #22393;
// docs/design/proposals/owner-utterances.md "The node's private report"; the wire is assistantwire/owner_lines.go).
//
// Where the words come from. Claude Code's UserPromptSubmit hook has a prompt's text, but the apps see every hook event
// (hookEventParams sends none of it, on purpose), it fires only in sessions with Persona's or the global hooks and
// before the line is written, so without the line's id, and Codex and the other runtimes have no such hook. The
// transcript has every line, typed or not, with its id, the same way for Claude Code and Codex: the report reads each
// listed session's transcript as it grows, with a reader of its own (ownerTail) so the watched sessions' shared files
// (transcript_files.go) keep their new items for their watchers, and parses only what was appended.
//
// What it sends. Every user line with words (not a tool's result) of a session the owner may have typed into: not the
// assistant's conversations (the manager has those), not a health conversation, not a subagent's, not a session the
// owner left out (a blocked folder or herdr session never reaches the list; with "Persona-started sessions only" on,
// only those). Each carries its masked text, whether the transcript counts it as a typed turn, the marks the line
// itself has about its sender (ownerMarks) and, for a line Persona's send route wrote, the client_msg_id the node's
// echo ties it to. It judges nothing: the manager decides with the owner_messages rule (#22324). The other sessions'
// tool calls that may have carried a line's words join the report once that rule's matcher is shared (#22324); the
// node does not match words itself.
//
// When. A round runs after every tick of the session poll (pollAgents, once a second) on a goroutine of its own, so a
// big first read never holds the list up; the poll only hands it the rows whose transcript grew. The lines a round
// reads wait for the next round before they are queued: an app's send is tied to its line by the echo check, which may
// come just after the line is written.
//
// Reliability. Lines go to a queue kept with the readers' positions in one file (owner-lines.json in the data dir,
// 0600, written whole and renamed), and leave it only when the manager says it took them: a manager away or one that
// refuses keeps them, and a later connection (a resident node carries the report from one connection's Node to the
// next, attach.go) sends them. A position is saved only up to the lines already queued, so a node that stops between
// reading a line and queuing it reads it again. The queue keeps the newest ownerLinesQueueMost lines and
// ownerLinesQueueBytes, none older than ownerLinesQueueAge. The manager keys a line on (machine, session, item); the
// copies resume and fork write of earlier lines (same second, same words, another session) are sent once (Copies).
//
// A transcript seen for the first time (a new session, or one the file does not name) is read from at most its last
// ownerLinesColdBytes, and its lines count only after Since (when this computer first ran the report: nothing written
// before is sent) and within ownerLinesBackfill; one not written in that long is not read until it grows.

// ownerLinesFile is the report's file in the data dir.
const ownerLinesFile = "owner-lines.json"

// OwnerLinesPath is where the node keeps its report's queue and its readers' positions.
func OwnerLinesPath() string { return filepath.Join(identity.HomeDir(), ownerLinesFile) }

const (
	ownerLinesColdBytes  = 4 << 20        // a transcript first seen is read from at most this much before its end
	ownerLinesReadMost   = 16 << 20       // bytes one round reads of one transcript; the rest the next round
	ownerLinesBackfill   = 24 * time.Hour // a line of a transcript first seen counts only this far back
	ownerLinesCopyKeep   = 24 * time.Hour // how long a line's copy key is kept
	ownerLinesTailKeep   = 7 * 24 * time.Hour
	ownerLinesSendWait   = 30 * time.Second
	ownerLinesRetryFirst = 5 * time.Second
	ownerLinesRetryMost  = 5 * time.Minute
	ownerLinesBatchBytes = 1 << 20
)

var (
	ownerLinesQueueMost  = 2000
	ownerLinesQueueBytes = 8 << 20
	ownerLinesQueueAge   = 7 * 24 * time.Hour
)

// ownerLinesState is what the file keeps.
type ownerLinesState struct {
	Since  time.Time                 `json:"since"`
	Tails  map[string]ownerTailMark  `json:"tails,omitempty"`
	Queue  []assistantwire.OwnerLine `json:"queue,omitempty"`
	Copies map[string]time.Time      `json:"copies,omitempty"`
}

// ownerTailMark is where a reader of one transcript is: the bytes and lines read, a hash of its first line (a file
// rewritten or replaced under the same path starts over) and when it last moved.
type ownerTailMark struct {
	Off   int64     `json:"off"`
	Lines int       `json:"lines"`
	Head  uint32    `json:"head,omitempty"`
	Seen  time.Time `json:"seen"`
}

// ownerRow is one listed session whose transcript grew.
type ownerRow struct {
	session, path                       string
	runtime, workspace, tab, cwd, title string
}

// ownerHeld is a line read in one round and queued in the next.
type ownerHeld struct {
	row   ownerRow
	item  proto.Item
	typed bool // the transcript counts it as a typed turn
}

// ownerTail reads one transcript as it grows.
type ownerTail struct {
	path    string
	off     int64
	lines   int
	head    uint32
	partial []byte
	meta    transcript.Meta
	cold    bool // read from a position no file named: its lines count only after Since and within the backfill
	seen    time.Time
}

// ownerRound is what a round reads, and how it sends and ties lines to Persona's sends.
type ownerRound struct {
	rows []ownerRow
	send func(context.Context, []assistantwire.OwnerLine) error
	// echo gives a session's items the client_msg_id of the sends their lines are (echo.go); nil: as they are.
	echo func(session string, items []proto.Item) []proto.Item
}

// ownerLineReport is a node process's report, carried from one connection's Node to the next.
type ownerLineReport struct {
	path string
	logf func(string, ...any)
	now  func() time.Time

	// feedMu: the poll's side. revs are each session's rev as the poll last handed it on; next waits for the round
	// running (running) to end. A round never holds it while it reads.
	feedMu  sync.Mutex
	revs    map[string]int64
	next    *ownerRound
	running bool

	// mu: the round's side, held through a round.
	mu        sync.Mutex
	loaded    bool
	state     ownerLinesState
	tails     map[string]*ownerTail
	committed map[string]ownerTailMark // the positions up to the lines queued: what the file gets
	held      []ownerHeld
	dirty     bool
	retryAt   time.Time
	retryWait time.Duration
}

func newOwnerLineReport(path string, logf func(string, ...any)) *ownerLineReport {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &ownerLineReport{path: path, logf: logf, now: time.Now}
}

// grew says whether session's rev moved since the poll last handed it on, and remembers it. A rev of 0 (the list
// knows no size) always counts: the reader's own stat says whether there is anything new.
func (r *ownerLineReport) grew(session string, rev int64) bool {
	r.feedMu.Lock()
	defer r.feedMu.Unlock()
	if r.revs == nil {
		r.revs = map[string]int64{}
	}
	if rev != 0 && r.revs[session] == rev {
		return false
	}
	r.revs[session] = rev
	return true
}

// feed hands a round its rows. A round running takes them when it ends, together with any it was handed meanwhile.
func (r *ownerLineReport) feed(round *ownerRound) {
	r.feedMu.Lock()
	if r.next != nil {
		seen := map[string]bool{}
		for _, row := range round.rows {
			seen[row.path] = true
		}
		for _, row := range r.next.rows {
			if !seen[row.path] {
				round.rows = append(round.rows, row)
			}
		}
	}
	r.next = round
	if r.running {
		r.feedMu.Unlock()
		return
	}
	r.running = true
	r.feedMu.Unlock()
	go r.drain()
}

func (r *ownerLineReport) drain() {
	for {
		r.feedMu.Lock()
		round := r.next
		r.next = nil
		if round == nil {
			r.running = false
			r.feedMu.Unlock()
			return
		}
		r.feedMu.Unlock()
		r.round(round)
	}
}

// round queues the lines the previous round held, reads what the rows' transcripts gained, saves the file and sends.
func (r *ownerLineReport) round(round *ownerRound) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	r.load(now)
	before := r.positions() // the positions after the lines held: what the file gets once they are queued
	r.queueHeld(round, now)
	r.held = r.read(round, now)
	if !maps.Equal(before, r.committed) {
		r.dirty = true
	}
	r.committed = before
	r.prune(now)
	if r.dirty {
		r.save()
	}
	if round.send != nil && len(r.state.Queue) > 0 && !now.Before(r.retryAt) {
		r.sendQueue(round.send)
	}
}

// load reads the file once; a missing or broken one starts the report now.
func (r *ownerLineReport) load(now time.Time) {
	if r.loaded {
		return
	}
	r.loaded = true
	r.tails = map[string]*ownerTail{}
	raw, err := os.ReadFile(r.path)
	if err == nil {
		err = json.Unmarshal(raw, &r.state)
	}
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			r.logf("owner lines: %s: %v: starting over", r.path, err)
		}
		r.state = ownerLinesState{}
	}
	if r.state.Since.IsZero() {
		r.state.Since = now
		r.dirty = true
	}
	if r.state.Copies == nil {
		r.state.Copies = map[string]time.Time{}
	}
	r.committed = r.state.Tails
	if r.committed == nil {
		r.committed = map[string]ownerTailMark{}
	}
}

// positions are every reader's position now, and the file's for the paths not read since the node started.
func (r *ownerLineReport) positions() map[string]ownerTailMark {
	out := make(map[string]ownerTailMark, len(r.committed)+len(r.tails))
	for path, m := range r.committed {
		out[path] = m
	}
	for path, t := range r.tails {
		out[path] = ownerTailMark{Off: t.off, Lines: t.lines, Head: t.head, Seen: t.seen}
	}
	return out
}

// read reads every row's transcript and returns its user lines to hold.
func (r *ownerLineReport) read(round *ownerRound, now time.Time) []ownerHeld {
	var held []ownerHeld
	seen := map[string]bool{}
	for _, row := range round.rows {
		if row.path == "" || seen[row.path] {
			continue
		}
		seen[row.path] = true
		t := r.tail(row.path, now)
		if t == nil {
			continue
		}
		off := t.off
		items := t.readNew()
		if t.off != off {
			t.seen = now
			r.dirty = true
		}
		after := r.state.Since
		if t.cold {
			after = latest(after, now.Add(-ownerLinesBackfill))
			t.cold = false
		}
		if len(items) == 0 {
			continue
		}
		typed := map[string]bool{}
		for _, p := range transcript.UserInputPositions(items) {
			typed[ownerItemStem(p.ID)] = true
		}
		for _, it := range items {
			if it.Role != "user" || it.Kind != proto.KindText || it.ToolUseID != "" || strings.TrimSpace(it.Text) == "" ||
				it.TS.IsZero() || !it.TS.After(after) {
				continue
			}
			held = append(held, ownerHeld{row: row, item: it, typed: typed[ownerItemStem(it.ID)]})
		}
	}
	return held
}

// tail is path's reader: the one this process has, else one from the file's position, else a cold one; nil for a file
// not written within the backfill that no reader has yet (read once it grows).
func (r *ownerLineReport) tail(path string, now time.Time) *ownerTail {
	if t := r.tails[path]; t != nil {
		return t
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil
	}
	t := &ownerTail{path: path, seen: now}
	if m, ok := r.committed[path]; ok {
		t.off, t.lines, t.head = m.Off, m.Lines, m.Head
	} else {
		if now.Sub(st.ModTime()) > ownerLinesBackfill {
			return nil
		}
		t.cold = true
	}
	r.tails[path] = t
	r.dirty = true
	return t
}

// queueHeld ties the lines the previous round held to Persona's sends, turns them into reports with their candidates
// and queues them; a copy of a line already queued is left out.
func (r *ownerLineReport) queueHeld(round *ownerRound, now time.Time) {
	if len(r.held) == 0 {
		return
	}
	held := r.held
	r.held = nil
	if round.echo != nil {
		bySession := map[string][]int{}
		for i, h := range held {
			bySession[h.row.session] = append(bySession[h.row.session], i)
		}
		for session, at := range bySession {
			items := make([]proto.Item, len(at))
			for j, i := range at {
				items[j] = held[i].item
			}
			items = round.echo(session, items)
			for j, i := range at {
				held[i].item = items[j]
			}
		}
	}
	for _, h := range held {
		key := ownerCopyKey(h.item.TS, h.item.Text)
		if _, dup := r.state.Copies[key]; dup {
			continue
		}
		r.state.Copies[key] = now
		r.state.Queue = append(r.state.Queue, r.line(h))
		r.dirty = true
	}
}

// line is the report of one held line.
func (r *ownerLineReport) line(h ownerHeld) assistantwire.OwnerLine {
	it := h.item
	text, clipped := clipBytes(transcript.MaskSecrets(it.Text), assistantwire.OwnerLineTextMax)
	return assistantwire.OwnerLine{
		SessionID: wireids.SessionID(h.row.session), Item: assistantwire.TranscriptItemID(it.ID), At: it.TS.UTC(),
		Runtime: h.row.runtime, Workspace: h.row.workspace, Tab: h.row.tab, Cwd: h.row.cwd, Title: h.row.title,
		Text: text, Clipped: clipped, TypedTurn: h.typed, Marks: ownerMarks(it), From: it.From,
		ClientMsgID: wireids.ClientMsgID(it.ClientMsgID),
	}
}

// prune drops what is past its time or over the queue's bounds.
func (r *ownerLineReport) prune(now time.Time) {
	for k, at := range r.state.Copies {
		if now.Sub(at) > ownerLinesCopyKeep {
			delete(r.state.Copies, k)
			r.dirty = true
		}
	}
	for path, m := range r.committed {
		if now.Sub(m.Seen) > ownerLinesTailKeep {
			delete(r.committed, path)
			delete(r.tails, path)
			r.dirty = true
		}
	}
	r.state.Tails = r.committed
	q := r.state.Queue
	old := now.Add(-ownerLinesQueueAge)
	drop := 0
	for drop < len(q) && q[drop].At.Before(old) {
		drop++
	}
	size := 0
	for _, l := range q[drop:] {
		size += ownerLineSize(l)
	}
	for drop < len(q) && (len(q)-drop > ownerLinesQueueMost || size > ownerLinesQueueBytes) {
		size -= ownerLineSize(q[drop])
		drop++
	}
	if drop > 0 {
		r.state.Queue = slices.Clone(q[drop:])
		r.dirty = true
		r.logf("owner lines: the queue was full or old: %d of the oldest lines dropped", drop)
	}
}

// save writes the file whole (a crash leaves the old one or the new one).
func (r *ownerLineReport) save() {
	r.dirty = false
	raw, err := json.Marshal(r.state)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(r.path), 0o700)
	}
	if err == nil {
		err = writeFileAtomic(r.path, raw) // 0600 (writeAtomic)
	}
	if err != nil {
		r.logf("owner lines: save %s: %v", r.path, err)
	}
}

// sendQueue sends the queue in batches until it is empty or the manager does not take one; then it waits longer
// before the next try, up to ownerLinesRetryMost.
func (r *ownerLineReport) sendQueue(send func(context.Context, []assistantwire.OwnerLine) error) {
	for len(r.state.Queue) > 0 {
		batch := ownerBatch(r.state.Queue)
		ctx, cancel := context.WithTimeout(context.Background(), ownerLinesSendWait)
		err := send(ctx, batch)
		cancel()
		if err != nil {
			r.retryWait = min(max(2*r.retryWait, ownerLinesRetryFirst), ownerLinesRetryMost)
			r.retryAt = r.now().Add(r.retryWait)
			r.logf("owner lines: %d lines not taken (next try in %s): %v", len(batch), r.retryWait, err)
			return
		}
		r.retryWait, r.retryAt = 0, time.Time{}
		r.state.Queue = slices.Clone(r.state.Queue[len(batch):])
		r.save()
	}
}

// ownerBatch is the queue's first lines that fit one request.
func ownerBatch(q []assistantwire.OwnerLine) []assistantwire.OwnerLine {
	size, n := 0, 0
	for n < len(q) && n < assistantwire.OwnerLinesBatchMax {
		size += ownerLineSize(q[n])
		if n > 0 && size > ownerLinesBatchBytes {
			break
		}
		n++
	}
	return q[:n:n]
}

// ownerLineSize is about what a line takes in the file and on the wire.
func ownerLineSize(l assistantwire.OwnerLine) int {
	return len(l.Text) + len(l.Cwd) + len(l.Title) + 256
}

// readNew parses what was appended since the last read (at most ownerLinesReadMost of it), starting over when the
// file was rewritten or replaced. A cold reader starts at most ownerLinesColdBytes before the end, counting the lines
// before it so that a line's seq (and the id of a line that has none) is what the session's own reader gives it.
func (t *ownerTail) readNew() []proto.Item {
	fh, err := os.Open(t.path)
	if err != nil {
		return nil
	}
	defer fh.Close()
	st, err := fh.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil
	}
	size := st.Size()
	if t.off > 0 && (size < t.off || t.head != 0 && firstLineHash(fh) != t.head) {
		t.off, t.lines, t.head, t.partial, t.meta, t.cold = 0, 0, 0, nil, transcript.Meta{}, true
	}
	if t.cold && t.off == 0 && size > ownerLinesColdBytes {
		lines, at, ok := countLinesBefore(fh, size-ownerLinesColdBytes)
		if !ok {
			return nil
		}
		t.off, t.lines, t.head = at, lines, firstLineHash(fh)
	}
	if size == t.off {
		return nil
	}
	end := min(size, t.off+ownerLinesReadMost)
	buf := make([]byte, end-t.off)
	n, err := fh.ReadAt(buf, t.off)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil
	}
	data := append(t.partial, buf[:n]...)
	t.off += int64(n)
	var out []proto.Item
	for {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			break
		}
		line := data[:i]
		data = data[i+1:]
		t.lines++
		if t.lines == 1 {
			t.head = crc32.ChecksumIEEE(line)
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		out = append(out, transcript.ParseLine(t.lines, line, &t.meta)...)
	}
	t.partial = append([]byte(nil), data...)
	if len(t.partial) > ownerLinesReadMost { // a line this long is no turn: let go
		t.partial = nil
	}
	return out
}

// countLinesBefore counts the lines that end before start and returns them with where the line after them begins.
func countLinesBefore(fh *os.File, start int64) (int, int64, bool) {
	buf := make([]byte, 1<<20)
	lines, next := 0, int64(0)
	for at := int64(0); at < start; {
		n, err := fh.ReadAt(buf[:min(int64(len(buf)), start-at)], at)
		for i := 0; i < n; {
			j := bytes.IndexByte(buf[i:n], '\n')
			if j < 0 {
				break
			}
			lines++
			next = at + int64(i+j) + 1
			i += j + 1
		}
		at += int64(n)
		if err != nil && !errors.Is(err, io.EOF) {
			return 0, 0, false
		}
		if n == 0 {
			break
		}
	}
	return lines, next, true
}

// firstLineHash is the hash of a file's first line (of its first 64 KiB when that has no line end yet).
func firstLineHash(fh *os.File) uint32 {
	buf := make([]byte, 64<<10)
	n, _ := fh.ReadAt(buf, 0)
	if i := bytes.IndexByte(buf[:n], '\n'); i >= 0 {
		n = i
	}
	return crc32.ChecksumIEEE(buf[:n])
}

// ownerMarks are the marks a line carries about its sender.
func ownerMarks(it proto.Item) []assistantwire.OwnerLineMark {
	var out []assistantwire.OwnerLineMark
	add := func(ok bool, m assistantwire.OwnerLineMark) {
		if ok {
			out = append(out, m)
		}
	}
	add(it.From != "", assistantwire.OwnerLineMarkPeer)
	add(prompts.ItemSource(it) != nil || prompts.DeliveredSource(it.Text) != nil, assistantwire.OwnerLineMarkEnvelope)
	add(it.Injected != nil || prompts.ParseInjected(it.Text) != nil, assistantwire.OwnerLineMarkInjected)
	add(strings.Contains(it.Text, "<task-notification>"), assistantwire.OwnerLineMarkNotification)
	add(it.Wake, assistantwire.OwnerLineMarkWake)
	add(it.SupervisionUser, assistantwire.OwnerLineMarkSupervision)
	add(it.Botmux != nil, assistantwire.OwnerLineMarkBot)
	add(it.ClientMsgID != "", assistantwire.OwnerLineMarkSendRoute)
	add(it.Queued, assistantwire.OwnerLineMarkQueued)
	return out
}

// ownerCopyKey keys a line's copies: its second and its words.
func ownerCopyKey(at time.Time, text string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(text)))
	return at.UTC().Format("20060102T150405") + ":" + hex.EncodeToString(sum[:8])
}

// ownerItemStem is the line part of an item id (before "#").
func ownerItemStem(id string) string {
	stem, _, _ := strings.Cut(id, "#")
	return stem
}

// clipBytes cuts s to at most most bytes on a rune boundary.
func clipBytes(s string, most int) (string, bool) {
	if len(s) <= most {
		return s, false
	}
	end := most
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end], true
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// ---- the Node's part ----

// feedOwnerLines hands the report the poll's rows whose transcript grew, while the manager takes it
// (managerOwnerLines).
func (n *Node) feedOwnerLines(list []proto.Session) {
	if !n.managerOwnerLines.Load() || n.peer == nil {
		return
	}
	r := n.ownerLineReport()
	var visible map[string]bool
	if n.personaStartedSessionsOnly.Load() {
		visible = map[string]bool{}
		for _, s := range n.visibleSessions(list) {
			visible[s.SessionID] = true
		}
	}
	var rows []ownerRow
	for i := range list {
		s := &list[i]
		id := s.SessionID
		if !validID(id) || s.Assistant || strings.Contains(id, subagentSep) || identity.SpaceOf(s.Cwd) == identity.SpaceHealth ||
			(visible != nil && !visible[id]) || n.isAssistantSession(id) || !r.grew(id, s.Rev) {
			continue
		}
		path := n.transcriptPath(id)
		if path == "" {
			continue
		}
		rows = append(rows, ownerRow{session: id, path: path, runtime: s.Agent, workspace: s.SpaceName, tab: s.SlotName,
			cwd: s.Cwd, title: s.Title})
	}
	peer := n.peer
	r.feed(&ownerRound{
		rows: rows,
		send: func(ctx context.Context, lines []assistantwire.OwnerLine) error {
			_, err := buswire.Call(ctx, peer, assistantwire.OwnerLinesMethod, assistantwire.OwnerLinesRequest{Lines: lines})
			return err
		},
		echo: n.ownerLinesEchoed,
	})
}

// ownerLinesEchoed gives items of session the client_msg_id of the app's sends they are: a send the node still looks
// for is looked for first, as the hub's echo check does (readEcho), on the session's own reader.
func (n *Node) ownerLinesEchoed(session string, items []proto.Item) []proto.Item {
	if !n.echoes.known(session) {
		return items
	}
	if _, waiting := n.echoes.waitingFrom(session, echoInTranscript); waiting {
		if f, err := n.file(session); err == nil && n.refresh(session, f) == nil {
			n.echoed(session, f, nil)
		}
	}
	return n.echoes.tag(session, echoInTranscript, items)
}

// ownerLineReport is the report this Node feeds: the resident node's, carried from one connection to the next
// (attach.go), else one of its own over the same file.
func (n *Node) ownerLineReport() *ownerLineReport {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.ownerLines == nil {
		n.ownerLines = newOwnerLineReport(OwnerLinesPath(), n.logger.Printf)
	}
	return n.ownerLines
}
