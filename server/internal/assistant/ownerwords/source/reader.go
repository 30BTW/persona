package source

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/deeplink"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

// owner_messages (#22324): the owner's own messages over a fixed window, from the Persona conversations and every
// reachable computer's Agent sessions, each with its source and why that is known (source.go). It
// reads what the apps read, each node's session list and its session.items pages from the newest back to the window's
// start, so nothing ssh-es anywhere and no node needs a new method. A computer or a session that cannot be read is
// listed as unread, never counted as zero; one read only part of the way is incomplete (#28295). One read of a window
// covers every computer, whichever one a call asks about: a line's sender may be a session on another computer, so a
// computer's rows are the same asked alone or with the rest. Pages are cut by size as well as count and follow a
// position in the window's order, not an offset. Health stays out, as it stays out of the weekly review: the health
// space's conversations and every session working in it.

// ToolName is the tool this package answers.
const ToolName = "owner_messages"

const (
	ownerMaxSpan      = 31 * 24 * time.Hour
	ownerPageSize     = 500
	ownerPageBudget   = 4000 // pages the read of one computer takes at most, across its sessions
	ownerReadTimeout  = 4 * time.Minute
	ownerCallTimeout  = 30 * time.Second
	ownerReaders      = 4 // sessions of one computer read at once; the computers are read side by side
	ownerCacheTTL     = 10 * time.Minute
	ownerCacheMax     = 4
	ownerDefaultLimit = 50
	ownerMaxLimit     = 200
	// ownerPageBytes is the most of the rows' JSON one answer carries, whatever limit asks: the MCP boundary passes
	// 48 KB of a result and keeps only the head and the tail of a longer one (mcpserver/result_guard.go), which would
	// drop rows from the middle of a page while next_cursor still pointed past them.
	ownerPageBytes = 32 << 10
	// ownerAnswerBytes is the most one whole answer comes to, unread, incomplete and next_cursor included: under the
	// MCP boundary's 48 KB with room to spare. The rows get what the rest leaves, ownerPageBytes at most.
	ownerAnswerBytes = 44 << 10
	// ownerGapBytes is the most unread and incomplete together come to: each of their entries may be a long title in
	// three- or four-byte characters, and twenty of each would otherwise crowd the rows past the boundary.
	ownerGapBytes    = 8 << 10
	ownerListMax     = 20          // entries of unread and of incomplete one answer lists; a last one counts the rest
	ownerEntryMax    = 240         // runes of one such entry
	ownerEntryBytes  = 480         // and its bytes
	ownerRecordSlack = time.Minute // a record is kept when the hub took the send, just before its line was written
)

// errStillReading answers a call that gave up while the read of its window went on: the next call gets that read.
var errStillReading = errors.New(ToolName + ": still reading every computer for this window; call again with the same arguments in a minute")

type ownerMessagesArgs struct {
	Since       string   `json:"since"`
	Until       string   `json:"until"`
	Machine     string   `json:"machine"`
	Sources     []string `json:"sources"`
	AgentPrefix string   `json:"agent_prefix"`
	Limit       int      `json:"limit"`
	Cursor      string   `json:"cursor"`
}

// ownerRow is one message as owner_messages lists it; key is its place in the window's order.
type ownerRow struct {
	At      string `json:"at"`
	Machine string `json:"machine"`
	Session string `json:"session"`
	Title   string `json:"title,omitempty"`
	Link    string `json:"link,omitempty"`
	Source  string `json:"source"`
	Why     string `json:"why"`
	Text    string `json:"text"`
	// Via, Spoken, Pasted and OwnText are what assistant.messages says of a user message's words (#28296): a voice
	// call passed it on, with the owner's own lines it carries; parts look pasted, and the words without them.
	Via     assistantwire.AssistantMessageVia   `json:"via,omitempty"`
	Spoken  []string                            `json:"spoken,omitempty"`
	Pasted  []assistantwire.AssistantPastedKind `json:"pasted,omitempty"`
	OwnText string                              `json:"own_text,omitempty"`
	key     ownerKey
}

// ownerKey orders the lines of a window the same way on every read: by time, then computer, session and item, so a
// position in it (next_cursor) still means the same place when the window is read again.
type ownerKey struct {
	at                     time.Time
	machine, session, item string
	seq                    int
}

// before says whether k comes before o.
func (k ownerKey) before(o ownerKey) bool {
	switch {
	case !k.at.Equal(o.at):
		return k.at.Before(o.at)
	case k.machine != o.machine:
		return k.machine < o.machine
	case k.session != o.session:
		return k.session < o.session
	case k.seq != o.seq:
		return k.seq < o.seq
	}
	return k.item < o.item
}

// keyOf is a line's place in the window's order.
func keyOf(l ownerLine) ownerKey {
	return ownerKey{at: l.item.TS, machine: l.machine, session: l.session, item: l.item.ID, seq: l.item.Seq}
}

type ownerResult struct {
	Since      string         `json:"since"`
	Until      string         `json:"until"`
	Counts     map[string]int `json:"counts"`
	Total      int            `json:"total"`
	Unread     []string       `json:"unread,omitempty"`
	Incomplete []string       `json:"incomplete,omitempty"`
	Messages   []ownerRow     `json:"messages"`
	NextCursor string         `json:"next_cursor,omitempty"`
}

// ownerTarget is one conversation or session to read.
type ownerTarget struct {
	machine, machineName, session string
	title, link                   string
	pane                          string // the pane it runs in now, when its node says
	persona                       bool
}

// ownerPage is a session.items page counted back from the end.
type ownerPage struct {
	Items   []proto.Item `json:"items"`
	HasMore bool         `json:"has_more"`
}

// ownerReader reads the page of a session's items before seq before (0: the latest).
type ownerReader func(ctx context.Context, machine, session string, before int) (ownerPage, error)

// ownerScanned is a user line read, with the target it is in.
type ownerScanned struct {
	line   ownerLine
	target *ownerTarget
}

// ownerScan is what one read of a window found, over every computer, kept a while so the next page of rows (or
// another computer's rows) does not read it all again. Its fields are written before done is closed and only read
// after.
type ownerScan struct {
	lines      []ownerScanned
	evidence   ownerEvidence
	disk       ownerDisk
	unread     []ownerGap // what was not read at all: an offline computer, one no session of which answered, a session never reached
	incomplete []ownerGap // what was read only part of the way: a session not read back to the window's start, a disk search that did not finish
	at         time.Time  // when the read finished
	done       chan struct{}
}

// ownerGap is one entry of unread or incomplete: the computer it is about and the words a result gives it.
type ownerGap struct{ machine, text string }

// finished says whether the read is over.
func (sc *ownerScan) finished() bool {
	select {
	case <-sc.done:
		return true
	default:
		return false
	}
}

// stale says whether the read is over and older than ownerCacheTTL: a window still open shows what came since only
// after a new read. A read still going on is never stale.
func (sc *ownerScan) stale() bool { return sc.finished() && time.Since(sc.at) >= ownerCacheTTL }

// ownerScanKey is a window; one read of it covers every computer, whichever computer a call asks about, since a
// line's sender may be a session on another computer.
type ownerScanKey struct{ from, until time.Time }

// Host is what owner_messages reads through: the assistant's shared base (platform.Base: the machines, their
// sessions and pages, the nodes' transcript search through Call, the web app's address, the log), and what only the
// assistant itself can answer.
type Host interface {
	platform.Base
	// Canonical is the id of the computer id names (one another id was absorbed into: that one).
	Canonical(id string) string
	// PersonaConversations are the owner's own assistant conversations (archived ones too) changed since since, with
	// their computer set, each titled as the assistant names it; the health space's are left out.
	PersonaConversations(ctx context.Context, since time.Time) []proto.Session
	// AgentSessions are a computer's Agent sessions changed since since: no assistant conversation, subagent,
	// placeholder, deleted session or session working in the health space.
	AgentSessions(machine string, since time.Time) []proto.Session
	// OwnersOwn says whether the tool call in ctx comes from one of the owner's own conversations.
	OwnersOwn(ctx context.Context) bool
}

// Reader answers owner_messages over its host, keeping the last few reads so the pages of one answer come from one
// read. The zero Reader is not one: New makes it.
type Reader struct {
	host  Host
	mu    sync.Mutex
	scans map[ownerScanKey]*ownerScan
}

// New is a Reader over h.
func New(h Host) *Reader { return &Reader{host: h, scans: map[ownerScanKey]*ownerScan{}} }

// Answer answers an owner_messages call with these arguments. Who may call it is the caller's to decide.
func (r *Reader) Answer(ctx context.Context, raw json.RawMessage) (string, error) {
	var a ownerMessagesArgs
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return "", fmt.Errorf("%s: arguments: %v", ToolName, err)
	}
	loc := r.host.Location(ctx)
	from, err := ownerTime(a.Since, loc)
	if err != nil {
		return "", fmt.Errorf("since: %w", err)
	}
	until, err := ownerTime(a.Until, loc)
	if err != nil {
		return "", fmt.Errorf("until: %w", err)
	}
	if !until.After(from) || until.Sub(from) > ownerMaxSpan {
		return "", errors.New("the window runs from since to until, at most 31 days")
	}
	for _, src := range a.Sources {
		if !slices.Contains(ownerSources, src) {
			return "", fmt.Errorf("sources: %q is not one of %s", src, strings.Join(ownerSources, ", "))
		}
	}
	prefix, err := ownerAgentPrefix(a.AgentPrefix)
	if err != nil {
		return "", fmt.Errorf("agent_prefix: %w", err)
	}
	limit := a.Limit
	if limit <= 0 {
		limit = ownerDefaultLimit
	}
	limit = min(limit, ownerMaxLimit)
	cursor, err := parseOwnerCursor(a.Cursor)
	if err != nil {
		return "", err
	}
	machineID, err := r.machineOf(ctx, a.Machine)
	if err != nil {
		return "", err
	}
	scan, err := r.scanCached(ctx, ownerScanKey{from: from, until: until}, func() []ownerTarget { return r.targets(ctx, from) })
	if err != nil {
		return "", err
	}
	rows := ownerRowsOf(scan, r.records(ctx, from), prefix, loc)
	res := ownerResult{Since: from.In(loc).Format(time.RFC3339), Until: until.In(loc).Format(time.RFC3339), Counts: map[string]int{}}
	res.Unread, res.Incomplete = ownerGapLists(scan, machineID)
	var kept []ownerRow
	for _, r := range rows {
		if machineID != "" && r.key.machine != machineID {
			continue
		}
		res.Counts[r.Source]++
		if len(a.Sources) == 0 || slices.Contains(a.Sources, r.Source) {
			kept = append(kept, r)
		}
	}
	res.Total = len(kept)
	head, _ := json.Marshal(res) // all but the rows and the cursor; ownerPageOf counts those
	res.Messages, res.NextCursor = ownerPageOf(kept, cursor.start(kept), limit, min(ownerPageBytes, ownerAnswerBytes-len(head)))
	out, err := json.Marshal(res)
	return string(out), err
}

// ownerTime reads a window's end: a date (midnight where the owner lives), a date and time there, or an RFC 3339 time.
func ownerTime(s string, loc *time.Location) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, errors.New("required: a fixed date or time, never a relative one")
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	for _, layout := range []string{"2006-01-02", "2006-01-02T15:04", "2006-01-02 15:04", "2006-01-02T15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("%q is not a date (2026-11-20), a local time (2026-11-20T08:00) or an RFC 3339 time", s)
}

// machineOf is the canonical id of the computer machine names (by id or name); "" when it names none, for every
// computer.
func (r *Reader) machineOf(ctx context.Context, machine string) (string, error) {
	if machine = strings.TrimSpace(machine); machine == "" {
		return "", nil
	}
	canonical := r.host.Canonical(machine)
	for _, d := range r.host.DeviceList(ctx) {
		if d.ID == machine || d.ID == canonical || strings.EqualFold(d.Name, machine) {
			return d.ID, nil
		}
	}
	return "", fmt.Errorf("no machine %q (machines_list has them)", machine)
}

// targets are the Persona conversations and the Agent sessions of every computer to read, leaving out what has not
// changed since the lookback before the window.
func (r *Reader) targets(ctx context.Context, from time.Time) []ownerTarget {
	since := from.Add(-ownerLookback) // a sender's call may come before the window
	web := r.host.WebBase(ctx)
	link := func(machine, session string, persona bool) string {
		if persona {
			return deeplink.Web(web, deeplink.Conversation(session))
		}
		return deeplink.Web(web, deeplink.Session(machine, session))
	}
	names := map[string]string{}
	var machines []string
	for _, d := range r.host.DeviceList(ctx) {
		names[d.ID] = cmp.Or(d.Name, d.ID)
		machines = append(machines, d.ID)
	}
	var out []ownerTarget
	seen := map[[2]string]bool{}
	for _, c := range r.host.PersonaConversations(ctx, since) {
		mid := r.host.Canonical(c.MachineID)
		if seen[[2]string{mid, c.SessionID}] {
			continue
		}
		seen[[2]string{mid, c.SessionID}] = true
		out = append(out, ownerTarget{machine: mid, machineName: cmp.Or(names[mid], mid), session: c.SessionID,
			title: c.Title, link: link(mid, c.SessionID, true), persona: true})
	}
	for _, m := range machines {
		for _, c := range r.host.AgentSessions(m, since) {
			if seen[[2]string{m, c.SessionID}] {
				continue
			}
			seen[[2]string{m, c.SessionID}] = true
			title := strings.TrimSpace(c.Title)
			if title == "" || title == "Claude Code" {
				title = path.Base(c.Cwd)
			}
			out = append(out, ownerTarget{machine: m, machineName: names[m], session: c.SessionID,
				title: title, link: link(m, c.SessionID, false), pane: c.PaneID})
		}
	}
	return out
}

// scanCached is the read of key: the one kept, or a new one when there is none or it is older than ownerCacheTTL
// (the pages of one answer come from one read; a window still open shows what came since only after that). Calls for
// the same window share a read going on; it does not stop when a caller gives up, and the next call gets it.
// targets lists what a new read reads.
func (r *Reader) scanCached(ctx context.Context, key ownerScanKey, targets func() []ownerTarget) (*ownerScan, error) {
	r.mu.Lock()
	sc := r.scans[key]
	r.mu.Unlock()
	if sc == nil || sc.stale() {
		list := targets()
		r.mu.Lock()
		if sc = r.scans[key]; sc == nil || sc.stale() {
			sc = &ownerScan{done: make(chan struct{})}
			r.keepScan(key, sc)
			go r.scan(context.WithoutCancel(ctx), key, list, sc)
		}
		r.mu.Unlock()
	}
	select {
	case <-sc.done:
		return sc, nil
	case <-ctx.Done():
		return nil, errStillReading
	}
}

// keepScan keeps sc as the read of key, dropping the oldest finished read when the book is full. Called with r.mu.
func (r *Reader) keepScan(key ownerScanKey, sc *ownerScan) {
	delete(r.scans, key)
	for len(r.scans) >= ownerCacheMax {
		var oldest ownerScanKey
		var at time.Time
		found := false
		for k, old := range r.scans {
			if old.finished() && (!found || old.at.Before(at)) {
				oldest, at, found = k, old.at, true
			}
		}
		if !found {
			break // every read kept is still going on
		}
		delete(r.scans, oldest)
	}
	r.scans[key] = sc
}

// scan reads key's window over targets into sc, then asks the computers' disks for senders (disk.go), and closes
// sc.done.
func (r *Reader) scan(ctx context.Context, key ownerScanKey, targets []ownerTarget, sc *ownerScan) {
	offline := map[string]string{}
	for _, d := range r.host.DeviceList(ctx) {
		if !d.Reachable {
			offline[d.ID] = cmp.Or(d.Name, d.ID)
		}
	}
	read := ownerScanTargets(ctx, targets, key.from, key.until, r.readPage, offline, ownerPageBudget)
	sc.lines, sc.evidence, sc.unread, sc.incomplete = read.lines, read.evidence, read.unread, read.incomplete
	r.diskSenders(ctx, sc)
	sortGaps(sc.unread)
	sortGaps(sc.incomplete)
	sc.at = time.Now()
	close(sc.done)
}

// readPage reads one page through the host.
func (r *Reader) readPage(ctx context.Context, machine, session string, before int) (ownerPage, error) {
	ctx, cancel := context.WithTimeout(ctx, ownerCallTimeout)
	defer cancel()
	params := map[string]any{"session_id": session, "limit": ownerPageSize, "lazy_images": true}
	if before > 0 {
		params["before_seq"] = before
	}
	var page ownerPage
	err := r.host.Call(ctx, machine, assistantwire.DeviceSessionItems, params, &page)
	return page, err
}

// ownerScanTargets reads every target's lines in [from, until) and tool calls from ownerLookback before it, within
// ownerReadTimeout: the computers side by side, each a few sessions at once within a budget of its own of pages
// (ownerPageBudget), so one busy computer does not use up another's read. The targets of an offline computer are not
// read.
func ownerScanTargets(ctx context.Context, targets []ownerTarget, from, until time.Time, read ownerReader, offline map[string]string, pages int) *ownerScan {
	ctx, cancel := context.WithTimeout(ctx, ownerReadTimeout)
	defer cancel()
	sc := &ownerScan{}
	for id, name := range offline {
		sc.unread = append(sc.unread, ownerGap{machine: id, text: name + ": offline"})
	}
	byMachine := map[string][]*ownerTarget{}
	var machines []string
	for i := range targets {
		t := &targets[i]
		if _, off := offline[t.machine]; off {
			continue
		}
		if _, ok := byMachine[t.machine]; !ok {
			machines = append(machines, t.machine)
		}
		byMachine[t.machine] = append(byMachine[t.machine], t)
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, m := range machines {
		wg.Go(func() {
			got := ownerReadMachine(ctx, byMachine[m], from, until, read, pages)
			mu.Lock()
			defer mu.Unlock()
			sc.lines = append(sc.lines, got.lines...)
			sc.evidence.calls = append(sc.evidence.calls, got.evidence.calls...)
			sc.unread = append(sc.unread, got.unread...)
			sc.incomplete = append(sc.incomplete, got.incomplete...)
		})
	}
	wg.Wait()
	sortGaps(sc.unread)
	sortGaps(sc.incomplete)
	sc.evidence.sort()
	return sc
}

// ownerReadMachine reads one computer's targets, ownerReaders at once within pages pages. A session not read at all
// (its read failed, or the budget or the time ran out before it) is unread; one read part of the way is incomplete. A
// computer none of whose sessions could be read is unread as a whole, not a computer with nothing to say.
func ownerReadMachine(ctx context.Context, targets []*ownerTarget, from, until time.Time, read ownerReader, pages int) *ownerScan {
	sc := &ownerScan{}
	var mu sync.Mutex
	var budget atomic.Int64
	budget.Store(int64(pages))
	failed, skipped := 0, 0
	work := make(chan *ownerTarget)
	var wg sync.WaitGroup
	for range ownerReaders {
		wg.Go(func() {
			for t := range work {
				lines, calls, pages, done, err := ownerReadTarget(ctx, t, from, until, read, &budget)
				where := t.machineName + " / " + t.title + " (" + t.session + "): "
				mu.Lock()
				sc.lines = append(sc.lines, lines...)
				sc.evidence.calls = append(sc.evidence.calls, calls...)
				switch {
				case err != nil && pages == 0:
					failed++
					sc.unread = append(sc.unread, ownerGap{machine: t.machine, text: where + err.Error()})
				case !done && pages == 0:
					skipped++
					sc.unread = append(sc.unread, ownerGap{machine: t.machine, text: where + "not read (the read's time or page budget ran out first)"})
				case err != nil:
					sc.incomplete = append(sc.incomplete, ownerGap{machine: t.machine, text: where + err.Error()})
				case !done:
					sc.incomplete = append(sc.incomplete, ownerGap{machine: t.machine, text: where + "not read back to the window's start (the read's time or page budget ran out)"})
				}
				mu.Unlock()
			}
		})
	}
	for _, t := range targets {
		work <- t
	}
	close(work)
	wg.Wait()
	if len(targets) > 0 && failed+skipped == len(targets) {
		why := "no session could be read"
		switch {
		case skipped == 0:
			why = "every read failed"
		case failed == 0:
			why = "not read (the read's time or page budget ran out first)"
		}
		sc.unread = []ownerGap{{machine: targets[0].machine, text: targets[0].machineName + ": " + why}}
	}
	return sc
}

// ownerReadTarget reads one target back from its latest page until a page reaches before the lookback: its user
// lines in the window, and its tool calls from the lookback before it. pages: how many pages it read; done: it read
// back that far.
func ownerReadTarget(ctx context.Context, t *ownerTarget, from, until time.Time, read ownerReader, budget *atomic.Int64) (lines []ownerScanned, calls []ownerCall, pages int, done bool, err error) {
	start := from.Add(-ownerLookback)
	who := t.machineName + " / " + t.title
	var ev ownerEvidence
	before := 0
	for {
		if ctx.Err() != nil || budget.Add(-1) < 0 {
			return lines, ev.calls, pages, false, nil
		}
		page, err := read(ctx, t.machine, t.session, before)
		if err != nil {
			if ctx.Err() != nil {
				return lines, ev.calls, pages, false, nil
			}
			return lines, ev.calls, pages, false, err
		}
		pages++
		typed := map[int]bool{}
		for _, pos := range transcript.UserInputPositions(page.Items) {
			typed[pos.Seq] = true
		}
		first, reached := 0, false
		for _, it := range page.Items {
			if first == 0 || it.Seq < first {
				first = it.Seq
			}
			if it.TS.IsZero() {
				continue
			}
			if it.TS.Before(start) {
				reached = true
				continue
			}
			if !it.TS.Before(until) {
				continue
			}
			if it.Kind == proto.KindToolUse {
				ev.add(it, t.machine, t.session, who)
				continue
			}
			if it.Role == "user" && !it.TS.Before(from) {
				lines = append(lines, ownerScanned{target: t, line: ownerLine{item: it, machine: t.machine, session: t.session,
					pane: t.pane, persona: t.persona, typedTurn: typed[it.Seq]}})
			}
		}
		if reached || !page.HasMore || len(page.Items) == 0 || first <= 1 || (before > 0 && first >= before) {
			return lines, ev.calls, pages, true, nil
		}
		before = first
	}
}

// sortGaps orders unread or incomplete entries by their words.
func sortGaps(gaps []ownerGap) {
	sort.Slice(gaps, func(i, j int) bool { return gaps[i].text < gaps[j].text })
}

// ownerGapLists are a result's unread and incomplete for machine (every computer's for ""), both together within
// ownerGapBytes of JSON: each has half of it, and what the other leaves of its half.
func ownerGapLists(sc *ownerScan, machine string) (unread, incomplete []string) {
	half := ownerGapBytes / 2
	room := half
	ownerGapList(sc.incomplete, machine, &room)
	took := half - room // what incomplete takes of its half
	room = ownerGapBytes - took
	unread = ownerGapList(sc.unread, machine, &room)
	room += took // incomplete's own, and what unread left
	return unread, ownerGapList(sc.incomplete, machine, &room)
}

// ownerGapList is what a result lists of gaps: those of machine (every computer's for ""), each at most
// ownerEntryMax runes and ownerEntryBytes bytes, at most ownerListMax of them while their JSON fits in room (which
// it takes from), and then a count of the rest.
func ownerGapList(gaps []ownerGap, machine string, room *int) []string {
	var out []string
	more := 0
	for _, g := range gaps {
		if machine != "" && g.machine != machine {
			continue
		}
		if more == 0 && len(out) < ownerListMax {
			entry := textfmt.ClipBytes(textfmt.Clip(g.text, ownerEntryMax), ownerEntryBytes)
			if n := ownerJSONLen(entry) + 1; n+ownerMoreBytes <= *room {
				*room -= n
				out = append(out, entry)
				continue
			}
		}
		more++ // once one does not fit, the rest are counted, so what is listed stays a prefix of the order
	}
	if more > 0 {
		last := "… and " + strconv.Itoa(more) + " more"
		*room -= ownerJSONLen(last) + 1
		out = append(out, last)
	}
	return out
}

// ownerMoreBytes is what an "… and N more" entry takes at most, kept free for it while entries are listed.
const ownerMoreBytes = 32

// ownerJSONLen is how many bytes s takes as a JSON string.
func ownerJSONLen(s string) int {
	b, _ := json.Marshal(s)
	return len(b)
}

// ownerCursor is where a page starts: after the row a position names (next_cursor: the last row the page before
// gave), or at an offset a cursor from before positions gave. The zero ownerCursor is the window's start.
type ownerCursor struct {
	after  *ownerKey
	offset int
}

// ownerCursorWire is a position as next_cursor carries it, base64url JSON: what is opaque to the caller stays
// readable in a log.
type ownerCursorWire struct {
	At      int64  `json:"t"`
	Machine string `json:"m"`
	Session string `json:"s"`
	Seq     int    `json:"q"`
	Item    string `json:"i,omitempty"`
}

// errOwnerCursor refuses a cursor owner_messages did not give.
var errOwnerCursor = errors.New("cursor: pass next_cursor as it came, with the same arguments")

// parseOwnerCursor reads a cursor: "" the start, a position, or the bare offset of an older build.
func parseOwnerCursor(s string) (ownerCursor, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return ownerCursor{}, nil
	}
	if n, err := strconv.Atoi(s); err == nil {
		if n < 0 {
			return ownerCursor{}, errOwnerCursor
		}
		return ownerCursor{offset: n}, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return ownerCursor{}, errOwnerCursor
	}
	var w ownerCursorWire
	if err := json.Unmarshal(raw, &w); err != nil || w.Machine == "" || w.Session == "" {
		return ownerCursor{}, errOwnerCursor
	}
	return ownerCursor{after: &ownerKey{at: time.Unix(0, w.At), machine: w.Machine, session: w.Session, seq: w.Seq, item: w.Item}}, nil
}

// ownerCursorOf is the cursor of the page after k.
func ownerCursorOf(k ownerKey) string {
	raw, _ := json.Marshal(ownerCursorWire{At: k.at.UnixNano(), Machine: k.machine, Session: k.session, Seq: k.seq, Item: k.item})
	return base64.RawURLEncoding.EncodeToString(raw)
}

// start is the index in rows (in their order) of the page's first row.
func (c ownerCursor) start(rows []ownerRow) int {
	if c.after == nil {
		return min(c.offset, len(rows))
	}
	return sort.Search(len(rows), func(i int) bool { return c.after.before(rows[i].key) })
}

// ownerPageOf is the page of rows from start: at most limit rows, whose JSON and the next page's cursor after them
// come to at most budget bytes (at least one row), and the cursor of the next page while rows remain.
func ownerPageOf(rows []ownerRow, start, limit, budget int) ([]ownerRow, string) {
	page := []ownerRow{}
	size, i := 0, start
	for ; i < len(rows) && len(page) < limit; i++ {
		b, _ := json.Marshal(rows[i])
		cursor := len(`,"next_cursor":""`) + len(ownerCursorOf(rows[i].key))
		if len(page) > 0 && size+len(b)+1+cursor > budget {
			break
		}
		size += len(b) + 1
		page = append(page, rows[i])
	}
	if i < len(rows) && len(page) > 0 {
		return page, ownerCursorOf(page[len(page)-1].key)
	}
	return page, ""
}

// ownerRecord is one owner-input record: the owner's app sent these words to this session (#22076).
type ownerRecord struct {
	at    time.Time
	words string // ownerSquash of the words, at most ownerWindowRunes runes
	used  bool
}

// records are the owner's app sends from the lookback before from, by computer and session; none when they cannot
// be read.
func (r *Reader) records(ctx context.Context, from time.Time) ownerRecordBook {
	out := ownerRecordBook{}
	err := OwnerAppInputs(ctx, workEvents(r.host.Store()), from.Add(-ownerLookback), func(at time.Time, machine, session, text string) {
		out.add(r.host.Canonical(machine), session, at, text)
	})
	if err != nil {
		r.host.Logf("assistant: owner_messages: read the owner's app sends: %v", err)
		return nil
	}
	return out
}

// ownerRecordBook is the owner-input records by canonical machine and session.
type ownerRecordBook map[[2]string][]*ownerRecord

// add keeps one of the owner's app sends to session on machine.
func (b ownerRecordBook) add(machine, session string, at time.Time, text string) {
	if words := ownerRecordWords(text); words != "" {
		k := [2]string{machine, session}
		b[k] = append(b[k], &ownerRecord{at: at, words: words})
	}
}

// ownerRecordWords is what a record and a line are compared by: their first ownerWindowRunes runes, whitespace out.
func ownerRecordWords(s string) string {
	r := []rune(ownerSquash(strings.TrimSuffix(strings.TrimSpace(s), "…")))
	return string(r[:min(len(r), ownerWindowRunes)])
}

// ownerRecorded says whether one of the records unused yet is of these words, kept in the lookback before at (or
// just after it), and uses it.
func ownerRecorded(records []*ownerRecord, words string, at time.Time) bool {
	w := ownerRecordWords(words)
	if w == "" {
		return false
	}
	for _, r := range records {
		if r.used || r.words != w || r.at.Before(at.Add(-ownerLookback)) || r.at.After(at.Add(ownerRecordSlack)) {
			continue
		}
		r.used = true
		return true
	}
	return false
}

// ownerRowsOf judges every line of a scan (source.go), drops the copies resume and fork leave (one row
// per machine, second and words, the best-proven kept) and sorts them in the window's order (ownerKey), the same
// however the read went. Each record proves one line at most.
func ownerRowsOf(sc *ownerScan, records ownerRecordBook, prefix *regexp.Regexp, loc *time.Location) []ownerRow {
	lines := slices.Clone(sc.lines)
	sort.Slice(lines, func(i, j int) bool { return keyOf(lines[i].line).before(keyOf(lines[j].line)) })
	type kept struct {
		row  ownerRow
		rank int
	}
	byKey := map[string]int{}
	var out []kept
	for _, l := range lines {
		v := judgeOwnerLine(l.line)
		if v.skip {
			continue
		}
		recorded := false
		if v.source == ownerSourceTyped || v.source == ownerSourceRoute {
			recorded = ownerRecorded(records[[2]string{l.line.machine, l.line.session}], v.words, l.line.item.TS)
		}
		v = judgeOwnerSender(v, l.line, recorded, &sc.evidence, sc.disk.of(l.line), prefix)
		at := l.line.item.TS
		row := ownerRow{At: at.In(loc).Format(time.RFC3339), Machine: l.target.machineName, Session: l.target.session,
			Title: l.target.title, Link: l.target.link, Source: v.source, Why: v.why, Text: v.text, key: keyOf(l.line),
			Via: v.via, Spoken: v.spoken, Pasted: v.pasted, OwnText: v.ownText}
		key := l.line.machine + "\x00" + strconv.FormatInt(at.Unix(), 10) + "\x00" + ownerSquash(v.text)
		rank := ownerRank(v.source)
		if i, dup := byKey[key]; dup {
			if rank > out[i].rank {
				out[i] = kept{row, rank}
			}
			continue
		}
		byKey[key] = len(out)
		out = append(out, kept{row, rank})
	}
	rows := make([]ownerRow, 0, len(out))
	for _, k := range out {
		rows = append(rows, k.row)
	}
	// A copy kept in place of an earlier one moves its row to the copy's place.
	sort.Slice(rows, func(i, j int) bool { return rows[i].key.before(rows[j].key) })
	return rows
}

// ownerRank is how well a source is proven: of two copies of one message, the better-proven one is listed.
func ownerRank(source string) int {
	switch source {
	case ownerSourceTyped:
		return 0
	case ownerSourceRoute:
		return 1
	}
	return 2
}
