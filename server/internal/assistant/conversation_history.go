package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/conversationlog"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
	"golang.org/x/sync/singleflight"
)

const (
	conversationHistoryKey      = "assistant.history"
	historyProbeInterval        = 30 * time.Second
	historyOfflineProbeInterval = 10 * time.Minute
	historyPersistTimeout       = 15 * time.Second
	historyUpgradeTimeout       = 10 * time.Second
	// historyStoreWait is how long a source read waits for its page to be stored before it answers anyway. A store is
	// usually a few milliseconds and the reader then finds the page in the database as before; a slow one (full-text
	// upgrades read one by one from a busy node) finishes behind the answer.
	historyStoreWait = 300 * time.Millisecond
	// historyDurableReadTimeout bounds one durable read made while a reader waits (a page, a user-input index, a
	// handoff). The database answers these in milliseconds; when it does not (a bad plan, a stalled disk) the reader
	// goes on to the source, which has the same lines, instead of spending the hub's whole 29.5 s deadline there and
	// then reaching the node with no time left (#19453).
	historyDurableReadTimeout = 5 * time.Second
)

var errHistoryGenerationUnavailable = errors.New("runtime did not provide a history generation")

type conversationHistoryStore interface {
	ConversationHistory(context.Context, string, string) (*db.ConversationHistory, error)
	PutConversationPage(context.Context, db.ConversationPage) error
	ConversationItems(context.Context, string, string, string, int, int, int, bool) ([]conversationlog.Item, error)
	ConversationItem(context.Context, string, string, string, string) (*conversationlog.Item, error)
	PutConversationSummary(context.Context, string, string, string, int64, string) error
	ConversationHistoryStats(context.Context) (db.ConversationHistoryStats, error)
}

type conversationHistoryBook struct {
	mu               sync.Mutex
	now              func() time.Time
	wake             chan struct{}
	changes, checked map[searchKey]uint64
	probed           map[searchKey]time.Time
	retry            map[searchKey]historyRetry
	// settled is, by conversation, the revision at which historySync last found the stored history complete and the
	// change count then: while both are the same and no probe is due, a sweep does not read the database again for it
	// (#21969: four round trips a conversation a second, when nothing had changed).
	settled map[searchKey]historySettled
	// looks is, by listed conversation (the machine the sweep found it on), what the sweep's last authoritative look
	// found: while it still holds, the sweep reads nothing for the conversation, not even the logical lookup (#22290).
	looks map[searchKey]historyLook
	// reads shares identical source pages, pressure holds background stores while durable reads time out, and
	// persisting deduplicates per-conversation page stores and bounds concurrency across reads and sweeps (histguard).
	// archiveSync coalesces repairs of the same unlisted physical transcript.
	reads       histguard.Reads[historyPage]
	pressure    histguard.Pressure
	archiveSync singleflight.Group
	persisting  histguard.PersistGate[searchKey]
	// remembered, when set (tests), is told each time a background store ends.
	remembered func(searchKey, error)
	// durableRead, when set (tests), replaces historyDurableReadTimeout.
	durableRead time.Duration
}

// historyDurableRead bounds a durable read made on a waiting reader's behalf (historyDurableReadTimeout). A read
// that runs out of it fails like any database error, and every caller then reads the source with the time left.
func (s *Service) historyDurableRead(ctx context.Context) (context.Context, context.CancelFunc) {
	s.history.mu.Lock()
	limit := s.history.durableRead
	s.history.mu.Unlock()
	if limit <= 0 {
		limit = historyDurableReadTimeout
	}
	return context.WithTimeout(ctx, limit)
}

// historyDurableReadFailed logs a durable read that ran out of its own bound while the reader still had time: the
// database, not the reader, was slow, and the answer comes from the source instead.
func (s *Service) historyDurableReadFailed(ctx, read context.Context, h *db.ConversationHistory, what string, err error) {
	if ctx.Err() == nil && read.Err() != nil {
		s.logf("assistant: durable history %s for %s/%s took over its bound: %v; reading the source", what, h.MachineID, h.SessionID, err)
		if hold := s.history.pressure.Failed(s.historyNow()); hold > 0 {
			s.logf("assistant: durable history reads keep timing out; background history stores wait %s", hold)
		}
	}
}

func (s *Service) historyNow() time.Time {
	s.history.mu.Lock()
	nowFn := s.history.now
	s.history.mu.Unlock()
	if nowFn != nil {
		return nowFn()
	}
	return time.Now()
}

type historyRetry struct {
	until    time.Time
	revision int64
	change   uint64
}

// historySettled is a conversation whose stored history was found complete at revision, with change events told of it.
type historySettled struct {
	revision int64
	change   uint64
}

// historyLook is what historySweep's last authoritative look at a listed conversation found, with the machine's
// physical aliases it read under: the machine its durable history is kept under (source), or that it is deleted.
// A source look holds while historySync would read nothing for that key (historyState's idle); a deleted look while
// revision and change are the conversation's and until has not passed. Either way, anything that would make the
// sweep read or write goes back to the authoritative lookup first.
type historyLook struct {
	aliases  string
	source   string
	deleted  bool
	revision int64
	change   uint64
	until    time.Time
}

// The read marks durable history shares with the logical layer (histguard): a synchronization read of the source, a
// call routed to one physical source of a logical conversation, a sweep that keeps only logical conversations' sources.
type historySourceKey = histguard.SourceKey
type logicalSourceKey = histguard.LogicalSourceKey
type logicalHistoryOnlyKey = histguard.LogicalHistoryOnlyKey

// liveHistoryRead and frozenSegmentRead delegate to histguard so internal/assistant stays thin.
func withLiveHistoryRead(ctx context.Context) context.Context { return histguard.WithLiveRead(ctx) }
func withoutLiveHistoryRead(ctx context.Context) context.Context {
	return histguard.WithoutLiveRead(ctx)
}
func liveHistoryRead(ctx context.Context) bool { return histguard.LiveRead(ctx) }
func withFrozenSegmentRead(ctx context.Context, history string, end int) context.Context {
	return histguard.WithFrozenSegment(ctx, history, end)
}

// historyPageMeta separates coverage/staleness partiality from per-item payload
// truncation on internal durable history reads without changing the wire semantics
// of historyPage.Partial.
type historyPageMeta struct {
	observed          bool
	coveragePartial   bool
	payloadIncomplete bool
}

func withHistoryPageMeta(ctx context.Context, meta *historyPageMeta) context.Context {
	return histguard.WithPageMeta(ctx, func(coveragePartial, payloadIncomplete bool) {
		if meta != nil {
			meta.observed, meta.coveragePartial, meta.payloadIncomplete = true, coveragePartial, payloadIncomplete
		}
	})
}

func (s *Service) historyDB(ctx context.Context) conversationHistoryStore {
	st := s.store()
	if st == nil {
		return nil
	}
	if ctx.Value(logicalSourceKey{}) != nil {
		durable, _ := st.(conversationHistoryStore)
		return durable
	}
	var setting struct {
		Enabled *bool `json:"enabled"`
	}
	_, err := st.Setting(ctx, conversationHistoryKey, &setting)
	if err != nil || (setting.Enabled != nil && !*setting.Enabled) {
		return nil
	}
	durable, _ := st.(conversationHistoryStore)
	return durable
}

func (s *Service) historySource(ctx context.Context, machine, method string, params, out any) error {
	return s.call(context.WithValue(ctx, historySourceKey{}, true), machine, method, params, out)
}

// Desktop, Remote, and CLI Antigravity companions number transcript records from one.
func agyHistorySession(sid string) bool {
	return histguard.IsAgyHistorySession(sid)
}

// historyGeneration reads the current source token without ingesting a page.
func (s *Service) historyGeneration(ctx context.Context, machine, sid string, through int) (string, error) {
	var result struct {
		History string `json:"history"`
	}
	if agyHistorySession(sid) {
		// AGY item sequences start at one. Older nodes and companions already
		// return the current generation on this empty, exclusive older page.
		// An after_seq page can carry hundreds of items regardless of limit.
		err := s.historySource(ctx, machine, DeviceSessionItems, map[string]any{"session_id": sid, "before_seq": 1, "limit": 1, "lazy_images": true}, &result)
		if err == nil && result.History != "" {
			return result.History, nil
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		result.History = ""
	}
	// Keep the existing probe for other runtimes and for an older peer
	// that did not return a generation on the empty older page.
	err := s.historySource(ctx, machine, DeviceSessionItems, map[string]any{"session_id": sid, "after_seq": through, "limit": 1, "lazy_images": true}, &result)
	return result.History, err
}

func (s *Service) historyAfter(ctx context.Context, machine, sid string, after int) (historyPage, error) {
	read, cancel := context.WithTimeout(ctx, historyPersistTimeout)
	defer cancel()
	var page historyPage
	err := s.historySource(read, machine, DeviceSessionItems, map[string]any{
		"session_id": sid, "after_seq": after, "limit": 500, "lazy_images": true,
	}, &page)
	return page, err
}

func (s *Service) historySession(ctx context.Context, machine, sid string) (proto.Session, bool) {
	if s.devs != nil {
		if c, ok := s.physicalDevices().Session(machine, sid); ok {
			if m, exists := s.fleetMachine(machine); exists {
				c.Assistant = m.isAssistant(c)
			}
			return c, true
		}
		// Never fall back to logicalDevices.Session on physical segment reads:
		// the logical row carries the active tail segment's revision, not the retired root's.
		if _, wrapped := s.devs.(*logicalDevices); wrapped && ctx.Value(logicalSourceKey{}) != nil {
			return proto.Session{}, false
		}
	}
	return s.session(ctx, machine, sid)
}

// historyEligible never enrolls a coding Agent merely because its launcher also runs assistants.
func (s *Service) historyEligible(ctx context.Context, machine, sid string) bool {
	if sid == "" || s.conversationAvailable(ctx, machine, sid) != nil {
		return false
	}
	cfg := s.settings(ctx)
	if s.isShadowedAssistant(cfg, machine, sid) {
		return false
	}
	if c, ok := s.historySession(ctx, machine, sid); ok {
		return c.Assistant && c.PaneID == ""
	}
	return sid == cfg.Main && machine == cfg.mainRouteMachine()
}

type historyParams struct {
	SessionID          string   `json:"session_id"`
	ItemID             string   `json:"item_id"`
	Preview            int      `json:"preview"`
	IncludeBeforeClear bool     `json:"include_before_clear"`
	Before             *int     `json:"before_seq"`
	After              *int     `json:"after_seq"`
	From               *int     `json:"from_seq"`
	Through            *int     `json:"through_seq"`
	Limit              int      `json:"limit"`
	Turns              int      `json:"turns"`
	LazyImages         bool     `json:"lazy_images"`
	SkipBackground     bool     `json:"skip_background"` // assistant.handoff: leave the background rounds out of the recent messages (prompts.BackgroundRounds)
	FoldWork           bool     `json:"fold_work"`
	Strict             bool     `json:"strict_read"`
	UserInputs         bool     `json:"user_inputs"`
	MetaOnly           bool     `json:"meta_only"`
	Highlights         bool     `json:"highlights"`
	PendingToolUseIDs  []string `json:"pending_tool_use_ids,omitempty"`
	StarredItemIDs     []string `json:"starred_item_ids,omitempty"`
}

type historyPage struct {
	Items          []proto.Item `json:"items"`
	History        string       `json:"history"`
	ClearFloorSeq  *int         `json:"clear_floor_seq,omitempty"`
	FromSeq        *int         `json:"from_seq,omitempty"`
	ToSeq          *int         `json:"to_seq,omitempty"`
	CommittedToSeq *int         `json:"committed_to_seq,omitempty"`
	HasMore        *bool        `json:"has_more,omitempty"`
	MoreAfter      bool         `json:"more_after,omitempty"`
	More           bool         `json:"more,omitempty"`
	StrictRead     bool         `json:"strict_read,omitempty"`
	// Partial marks missing coverage, incomplete payloads or an uncertain offline end.
	Partial bool `json:"partial,omitempty"`
	// Fallback marks durable history served when the machine is offline or the live source read failed.
	// The page may lag behind live items.
	Fallback bool `json:"fallback,omitempty"`
}

func (p historyPage) endSeq() int {
	end := intValue(p.ToSeq)
	for _, item := range p.Items {
		end = max(end, item.Seq)
	}
	return end
}

// historyCall covers both manager-internal reads and hub-proxied node calls. It
// leaves live execution and strict source exports on the runtime, and serves
// user-input indexes from durable history only when coverage is complete and fresh.
func (s *Service) historyCall(ctx context.Context, machine, method string, raw json.RawMessage) (result json.RawMessage, handled bool, err error) {
	if ctx.Value(historySourceKey{}) != nil || liveHistoryRead(ctx) || ctx.Value(histguard.InlineViewSourceKey{}) != nil {
		return nil, false, nil
	}
	if method != DeviceSessionItems && method != DeviceAssistantHandoff && method != "session.item" && method != "session.image" {
		return nil, false, nil
	}
	st := s.historyDB(ctx)
	if st == nil {
		return nil, false, nil
	}
	var p historyParams
	if json.Unmarshal(raw, &p) != nil || p.SessionID == "" || p.Strict {
		return nil, false, nil
	}
	defer func() {
		if handled && err == nil {
			if gone := s.conversationAvailable(ctx, machine, p.SessionID); gone != nil {
				result, err = nil, gone
			}
		}
	}()
	if err := s.conversationAvailable(ctx, machine, p.SessionID); err != nil {
		return nil, true, err
	}
	h, err := st.ConversationHistory(ctx, machine, p.SessionID)
	if err != nil {
		s.logf("assistant: read durable history: %v", err)
		return nil, false, nil
	}
	if h == nil && !s.historyEligible(ctx, machine, p.SessionID) {
		return nil, false, nil
	}
	frozenEnd, frozenCovered := 0, false
	if h != nil {
		frozenEnd, frozenCovered = histguard.FrozenCovered(ctx, h.History, func(from, through int) bool {
			return conversationlog.Covers(h.Coverage, from, through)
		})
	}
	if method == DeviceSessionItems && p.UserInputs {
		if h != nil {
			if out, ok := s.historyUserInputs(ctx, st, h, p); ok {
				return out, true, nil
			}
		}
		return nil, false, nil
	}
	var c proto.Session
	var listed bool
	if h != nil {
		c, listed = s.historySession(ctx, machine, p.SessionID)
		if !listed && s.archivedAgyChanged(ctx, st, h) {
			return nil, false, nil
		}
	}
	if method == "session.item" || method == "session.image" {
		if h == nil || (method == "session.image" && p.Preview != 0) {
			return nil, false, nil
		}
		if !frozenCovered && listed && (c.Rev == 0 || c.Rev != h.Revision || s.historyDirty(searchKey{machine, p.SessionID})) {
			return nil, false, nil
		}
		row, err := st.ConversationItem(ctx, machine, p.SessionID, h.History, p.ItemID)
		if err != nil || row == nil || !row.Complete || isIncompleteExternalToolRow(row.Item) {
			return nil, false, nil
		}
		var result any = row.Item
		if method == "session.image" {
			if row.Item.Image == nil || row.Item.Image.Data == "" {
				return nil, false, nil
			}
			result = row.Item.Image
		}
		out, err := json.Marshal(result)
		return out, true, err
	}
	if method == DeviceAssistantHandoff {
		if h != nil {
			fresh := true
			if listed {
				fresh = c.Rev > 0 && c.Rev == h.Revision && !s.historyDirty(searchKey{machine, p.SessionID})
			}
			if fresh {
				if out, ok := s.historyHandoff(ctx, st, h, false, p.SkipBackground); ok {
					return out, true, nil
				}
			}
			var native json.RawMessage
			if sourceErr := s.historySource(ctx, machine, method, json.RawMessage(raw), &native); sourceErr == nil {
				return native, true, nil
			}
			if ctx.Err() != nil {
				return nil, true, ctx.Err()
			}
			if out, ok := s.historyHandoff(ctx, st, h, true, p.SkipBackground); ok {
				if !fresh || s.historyMachineOffline(ctx, machine) {
					var handoff mainHandoff
					if json.Unmarshal(out, &handoff) == nil {
						handoff.Partial = true
						out, _ = json.Marshal(handoff)
					}
				}
				return out, true, nil
			}
		}
		return nil, false, nil
	}
	// Known current revision gives the latest end; an offline node may still have a
	// durable end, but cannot prove it has not appended since then.
	fresh := true
	offline := false
	if h != nil {
		offline = s.historyMachineOffline(ctx, machine)
		if listed {
			fresh = c.Rev > 0 && h.Revision == c.Rev && !s.historyDirty(searchKey{machine, p.SessionID})
		}
		pageHistory := h
		if frozenCovered {
			// Retired frozen segments are immutable within [1..frozenEnd] under their verified
			// generation: serve straight from Postgres even if post-freeze bytes moved c.Rev or
			// marked durable history dirty, avoiding live multi-megabyte JSONL re-parses on the node.
			fresh = true
			copied := *h
			end := frozenEnd
			copied.TailSeq = &end
			pageHistory = &copied
		}
		if pageHistory.TailSeq != nil {
			if out, coveragePartial, payloadIncomplete, ok := s.historyPage(ctx, st, pageHistory, p, fresh || offline, offline && !frozenCovered); ok {
				if offline && !frozenCovered {
					out = partialHistoryPage(out)
					coveragePartial = true
				}
				histguard.RecordPageMeta(ctx, coveragePartial, payloadIncomplete)
				return out, true, nil
			}
		}
	}
	params := map[string]any{}
	_ = json.Unmarshal(raw, &params)
	delete(params, "fold_work") // persist source blocks, never display folds
	sourceRevision := int64(0)
	if current, known := s.historySession(ctx, machine, p.SessionID); known {
		sourceRevision = current.Rev
	}
	source, err := s.historySharedRead(ctx, machine, params)
	if err != nil {
		if ctx.Err() != nil {
			return nil, true, ctx.Err()
		}
		if h != nil && (fresh || offline) {
			if out, _, payloadIncomplete, ok := s.historyPage(ctx, st, h, p, true, true); ok {
				out = partialHistoryPage(out)
				histguard.RecordPageMeta(ctx, true, payloadIncomplete)
				return out, true, nil
			}
		}
		if h != nil && !fresh && !offline {
			// The node is online and durable history is already known stale/dirty; refuse to
			// serve an outdated Postgres snapshot as HTTP 200 over a transient RPC error.
			s.historyWake()
		}
		return nil, true, err
	}
	select {
	case <-s.historyRememberLater(ctx, st, machine, p.SessionID, h, p, source, sourceRevision):
	case <-time.After(historyStoreWait):
	case <-ctx.Done():
	}
	source.Items = finalizeHistoryItems(source.Items, p)
	out, err := json.Marshal(source)
	return out, true, err
}

func finalizeHistoryItems(items []proto.Item, p historyParams) []proto.Item {
	if p.FoldWork && p.After == nil && p.Through == nil {
		if p.Before == nil || *p.Before <= 0 {
			items = transcript.FoldWorkLatest(items)
		} else {
			items = transcript.FoldWork(items)
		}
	}
	if p.LazyImages {
		items = proto.WithoutImageData(items)
	}
	return items
}

// historySharedRead reads a page from the source once for every identical request in flight, and decodes it once. The
// web, the phone and a second tab open on one active conversation ask for its newest page at the same moment; each used
// to read it from the node, and then to decode its own copy. Distinct pages of one conversation are read a few at a
// time, and every reader still gives up at its own deadline (histguard.Reads). A reader whose context routes the read
// differently (a logical conversation's physical source) shares only with readers routed the same way.
func (s *Service) historySharedRead(ctx context.Context, machine string, params map[string]any) (historyPage, error) {
	var page historyPage
	key, err := json.Marshal(struct {
		Machine string         `json:"m"`
		Logical bool           `json:"l,omitempty"`
		Only    bool           `json:"o,omitempty"`
		Params  map[string]any `json:"p"`
	}{machine, ctx.Value(logicalSourceKey{}) != nil, ctx.Value(logicalHistoryOnlyKey{}) != nil, params})
	if err != nil {
		return page, s.historySource(ctx, machine, DeviceSessionItems, params, &page)
	}
	sid, _ := params["session_id"].(string)
	return s.history.reads.Do(ctx, s.runCtx(), string(key), machine+"\x00"+sid, func(readCtx context.Context) (read historyPage, err error) {
		readCtx, _ = devicelist.LiveContext(readCtx)
		err = s.historySource(readCtx, machine, DeviceSessionItems, params, &read)
		return read, err
	}, func(shared historyPage) historyPage {
		shared.Items = slices.Clone(shared.Items) // folded and stripped per request afterwards
		return shared
	})
}

// historyRememberLater stores a page a reader fetched from the source in the background and returns a channel closed
// when the store ends; the reader waits for it at most historyStoreWait. Storing can take most of
// historyPersistTimeout (up to 16 full-text upgrades read one by one from the node, a check page, then the write), and
// an active conversation's durable copy is behind on every read: an 80 MB transcript's newest page used to answer in
// 10–30 s, past the hub's 30 s deadline. One store per conversation runs at a time; a page arriving while one runs is
// left to the background sweep, which reads only what the database does not have.
func (s *Service) historyRememberLater(ctx context.Context, st conversationHistoryStore, machine, sid string, previous *db.ConversationHistory, p historyParams, page historyPage, revision int64) <-chan struct{} {
	ended := make(chan struct{})
	k, release := searchKey{machine, sid}, func(func()) {}
	ok := !s.history.pressure.Holding(s.historyNow())
	if ok {
		release, ok = s.history.persisting.TryAcquire(k)
	}
	if !ok {
		s.historyWake()
		close(ended)
		return ended
	}
	s.history.mu.Lock()
	done := s.history.remembered
	s.history.mu.Unlock()
	ctx, _ = devicelist.LiveContext(ctx)
	ctx = db.Background(context.WithoutCancel(ctx)) // historyRemember bounds itself and stops with the service; folds never edit items
	go func() {
		defer close(ended)
		defer release(s.historyWake)
		tail := (p.Before == nil || *p.Before <= 0) && p.Through == nil && !page.MoreAfter
		err := histguard.PersistWithRetry(previous, page.History, tail, revision,
			func(prev *db.ConversationHistory, rev int64) error {
				return s.historyRemember(ctx, st, machine, sid, prev, p, page, rev)
			},
			func() (*db.ConversationHistory, string, int64, bool) {
				latest, rerr := st.ConversationHistory(ctx, machine, sid)
				if rerr != nil || latest == nil {
					return nil, "", 0, false
				}
				return latest, latest.History, latest.Revision, true
			},
			func(e error) bool { return errors.Is(e, db.ErrConversationHistoryChanged) },
			func(e error) bool { return errors.Is(e, errHistoryGenerationUnavailable) },
			func() { s.historyMarkDirty(machine, sid); s.historyWake() },
		)
		if err != nil && !errors.Is(err, errHistoryGenerationUnavailable) {
			s.logf("assistant: persist history page: %v", err)
		}
		release(s.historyWake)
		if done != nil {
			done(k, err)
		}
	}()
	return ended
}

func (s *Service) historyMarkDirty(machine, sid string) {
	s.history.mu.Lock()
	if s.history.changes == nil {
		s.history.changes = map[searchKey]uint64{}
	}
	for _, alias := range s.physicalAliases(machine) {
		s.history.changes[searchKey{alias, sid}]++
	}
	s.history.mu.Unlock()
}

func partialHistoryPage(raw json.RawMessage) json.RawMessage {
	var page historyPage
	if json.Unmarshal(raw, &page) != nil {
		return raw
	}
	page.Partial = true
	page.Fallback = true
	out, err := json.Marshal(page)
	if err != nil {
		return raw
	}
	return out
}

func (s *Service) historyMachineOffline(ctx context.Context, machine string) bool {
	for _, d := range s.devices(ctx) {
		if d.ID == machine {
			return !d.Online && !d.Reachable
		}
	}
	return false
}

func isIncompleteExternalToolRow(it proto.Item) bool {
	return it.Kind == proto.KindToolResult && transcript.IsAntigravityExternalOutputNotice(it.Text)
}

func historyItem(row conversationlog.Item, h *db.ConversationHistory) proto.Item {
	it := row.Item
	if row.Complete && isIncompleteExternalToolRow(it) {
		it.FullSize = max(it.FullSize, len(it.Text))
		row.Complete = false
	}
	if !row.Complete {
		it.Stored = &proto.StoredItem{Complete: false, SourceBytes: row.SourceBytes,
			MachineID: h.MachineID, SessionID: h.SessionID, History: h.History, ItemID: it.ID}
	}
	return it
}

func (s *Service) historyPage(ctx context.Context, st conversationHistoryStore, h *db.ConversationHistory, p historyParams, fresh, allowPartial bool) (out json.RawMessage, coveragePartial, payloadIncomplete, ok bool) {
	unknownTail := h.TailSeq == nil
	if unknownTail {
		if !fresh || len(h.Coverage) == 0 {
			return nil, false, false, false
		}
		copy := *h
		end := h.Coverage[len(h.Coverage)-1].Through
		copy.TailSeq = &end
		h = &copy
	}
	// Any source change may be a rewind, even when the file grew. Verify the
	// generation before using old ranges; offline fallback is explicitly partial.
	if !fresh {
		return nil, false, false, false
	}
	from, through, newest, validWindow := histguard.PageWindow(*h.TailSeq, p.After, p.From, p.Through, p.Before)
	if !validWindow {
		return nil, false, false, false
	}
	var span *conversationlog.Range
	for _, r := range h.Coverage {
		back := newest && (r.From < through || (through == 0 && r.From == 0)) && r.Through >= through
		forward := !newest && r.From <= from && (r.Through > from || (from == *h.TailSeq && r.Through == from))
		if back || forward {
			copy := r
			span = &copy
			break
		}
	}
	if span == nil {
		return nil, false, false, false
	}
	requestedFrom, requestedThrough := from, through
	from, through = max(from, span.From), min(through, span.Through)
	limit := histguard.LogicalPageLimit(p.Through != nil, p.After != nil, p.Turns, p.Limit)
	read, cancel := s.historyDurableRead(ctx)
	rows, err := st.ConversationItems(read, h.MachineID, h.SessionID, h.History, from, through, limit, newest)
	cancel()
	if err != nil {
		s.historyDurableReadFailed(ctx, read, h, "page", err)
		return nil, false, false, false
	}
	windowRows := rows
	if p.Turns > 0 && newest {
		start, seen := len(rows), 0
		for start > 0 && seen < min(p.Turns, 10) {
			start--
			if transcript.IsPagePrompt(rows[start].Item) {
				seen++
			}
		}
		for start > 0 && rows[start].Item.Seq == rows[start-1].Item.Seq {
			start--
		}
		if !allowPartial && seen < min(p.Turns, 10) && len(rows) < limit && from > requestedFrom {
			return nil, false, false, false
		}
		windowRows = rows[start:]
		if start > 0 {
			from = max(from, windowRows[0].Item.Seq-1)
		}
	}
	// A covered suffix or prefix does not prove a larger requested window. Fill
	// it from the source while online; retain partial data when the source fails.
	if !allowPartial && len(rows) < limit && (p.Turns <= 0 || !newest) {
		if (newest && from > requestedFrom) || (!newest && through < requestedThrough) {
			return nil, false, false, false
		}
	}
	items := make([]proto.Item, 0, len(windowRows))
	for _, row := range windowRows {
		incomplete := !row.Complete || isIncompleteExternalToolRow(row.Item)
		payloadIncomplete = payloadIncomplete || incomplete
		if histguard.NeedsLiveImageHydration(h.SessionID, p.LazyImages, row.Complete, row.SourceBytes, conversationlog.MaxItemBytes, row.Item) {
			return nil, false, false, false
		}
		items = append(items, historyItem(row, h))
	}
	pageFrom, pageTo := from, through
	if len(items) > 0 {
		if newest && len(rows) >= limit {
			pageFrom = max(from, items[0].Seq-1)
		}
		if !newest && len(rows) >= limit {
			pageTo = items[len(items)-1].Seq
		}
	}
	hasMore := pageFrom > 0
	coveragePartial = unknownTail || !conversationlog.Covers(h.Coverage, 0, *h.TailSeq)
	answer := historyPage{Items: items, History: h.History, ToSeq: &pageTo,
		Partial: payloadIncomplete || coveragePartial}
	if newest {
		answer.HasMore = &hasMore
	} else {
		answer.FromSeq = &pageFrom
		answer.MoreAfter = pageTo < *h.TailSeq
	}
	if p.Through != nil {
		answer.More = pageTo < min(*p.Through, *h.TailSeq)
		answer.MoreAfter = false
	}
	answer.Items = finalizeHistoryItems(answer.Items, p)
	out, err = json.Marshal(answer)
	return out, coveragePartial, payloadIncomplete, err == nil
}

// historyUserInputs serves user_inputs=1 directly from durable conversation_items
// when [0, end] is completely covered, fresh against the live session revision,
// and every item that affects the projection retains its semantic fields.
func (s *Service) historyUserInputs(ctx context.Context, st conversationHistoryStore, h *db.ConversationHistory, p historyParams) (json.RawMessage, bool) {
	if h == nil || h.History == "" || h.TailSeq == nil {
		return nil, false
	}
	if s.historyMachineOffline(ctx, h.MachineID) || s.historyDirty(searchKey{h.MachineID, h.SessionID}) {
		return nil, false
	}
	if c, known := s.historySession(ctx, h.MachineID, h.SessionID); known {
		if c.Rev == 0 || h.Revision != c.Rev {
			return nil, false
		}
	} else if ctx.Value(logicalSourceKey{}) == nil || p.Before == nil || *p.Before <= 0 {
		return nil, false
	}
	end := *h.TailSeq
	if p.Before != nil && *p.Before > 0 {
		if *p.Before-1 > end {
			return nil, false
		}
		end = *p.Before - 1
	}
	if !conversationlog.Covers(h.Coverage, 0, end) {
		return nil, false
	}
	const (
		batchLimit = 5000
		maxBatches = 20
	)
	var (
		compact    transcript.CompactInputIndex
		all        []proto.Item
		useCompact = p.MetaOnly && !p.Highlights
	)
	after := 0
	read, cancel := s.historyDurableRead(ctx) // one bound for every batch: the reader waits for all of them
	defer cancel()
	for batch := 0; after < end; batch++ {
		if batch >= maxBatches {
			return nil, false
		}
		rows, err := st.ConversationItems(read, h.MachineID, h.SessionID, h.History, after, end, batchLimit, false)
		if err != nil {
			s.historyDurableReadFailed(ctx, read, h, "user inputs", err)
			return nil, false
		}
		if len(rows) == 0 {
			break
		}
		chunk := make([]proto.Item, 0, len(rows))
		for _, row := range rows {
			if row.Item.Fold != nil {
				return nil, false
			}
			if !row.Complete && !userInputRowSafe(row, useCompact) {
				return nil, false
			}
			chunk = append(chunk, row.Item)
		}
		if useCompact {
			compact.Add(chunk)
		} else {
			all = append(all, chunk...)
		}
		lastSeq := rows[len(rows)-1].Item.Seq
		if lastSeq <= after {
			return nil, false
		}
		after = lastSeq
		if len(rows) < batchLimit {
			break
		}
	}
	var index proto.UserInputIndex
	switch {
	case useCompact:
		index = compact.Index(h.History)
	case p.Highlights:
		positions := transcript.UserInputPositionsWithHighlights(all, p.MetaOnly, p.PendingToolUseIDs, p.StarredItemIDs)
		if positions == nil {
			positions = []proto.UserInputPosition{}
		}
		index = proto.UserInputIndex{Total: len(positions), Inputs: positions, History: h.History}
	default:
		positions := transcript.UserInputPositions(all)
		if positions == nil {
			positions = []proto.UserInputPosition{}
		}
		index = proto.UserInputIndex{Total: len(positions), Inputs: positions, History: h.History}
	}
	out, err := json.Marshal(index)
	return out, err == nil
}

// userInputRowSafe reports whether an incomplete durable row still preserves every
// field required by CompactInputIndex (meta_only) or UserInputPositions (full).
func userInputRowSafe(row conversationlog.Item, metaOnly bool) bool {
	it := row.Item
	lazyImageOnly := it.Kind == proto.KindImage && it.FullSize == 0 && row.SourceBytes <= conversationlog.MaxItemBytes
	if it.Role == "user" && (it.Kind == proto.KindText || it.Kind == proto.KindImage) && it.ToolUseID == "" {
		return lazyImageOnly
	}
	if metaOnly {
		return true
	}
	if it.Role == "assistant" && it.Kind == proto.KindText && it.ToolUseID == "" {
		return false
	}
	return true
}

func intValue(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// historyRemember stores only coverage the source page proves. No content-equality deduplication.
func (s *Service) historyRemember(ctx context.Context, st conversationHistoryStore, machine, sid string, previous *db.ConversationHistory, p historyParams, page historyPage, revision int64) error {
	if page.History == "" {
		return errHistoryGenerationUnavailable
	}
	// Detach persistence from a nearly exhausted caller deadline (such as a slow
	// session.items HTTP request) so an already-fetched page can finish item
	// upgrades and DB persistence while still canceling promptly on service stop.
	persistCtx, cancelPersist := context.WithTimeout(context.WithoutCancel(ctx), historyPersistTimeout)
	defer cancelPersist()
	if runCtx := s.runCtx(); runCtx.Done() != nil {
		if err := runCtx.Err(); err != nil {
			return err
		}
		stop := context.AfterFunc(runCtx, cancelPersist)
		defer stop()
	}
	if err := s.conversationAvailable(persistCtx, machine, sid); err != nil {
		return err
	}
	from := 0
	if p.After != nil {
		from = max(0, *p.After)
	}
	if p.Through != nil {
		from = max(0, intValue(p.From)-1)
	}
	if page.FromSeq != nil {
		from = *page.FromSeq
	}
	if p.After == nil && page.FromSeq == nil && (page.HasMore == nil || *page.HasMore) && len(page.Items) > 0 {
		from = max(0, page.Items[0].Seq-1)
	}
	through := page.endSeq()
	if page.ToSeq != nil && through < from {
		// The source ends before the reader's cursor, which is from an earlier numbering of it: what the page
		// proves is that end. Stored at the cursor, the tail would claim lines the source does not have.
		from = through
	}
	through = max(from, through)
	expected, history := "", page.History
	if previous != nil {
		expected = previous.History
		if history == "" {
			history = expected
		}
	}
	if previous != nil && history != expected && from != 0 {
		return db.ErrConversationHistoryChanged
	}
	tail := (p.Before == nil || *p.Before <= 0) && p.Through == nil && !page.MoreAfter
	items := append([]proto.Item(nil), page.Items...)
	upgradeCtx, cancelUpgrades := context.WithTimeout(persistCtx, historyUpgradeTimeout)
	defer cancelUpgrades()
	upgrades := 0
	for i := range items {
		it := &items[i]
		if it.ID == "" {
			return errors.New("source item has no stable identity")
		}
		// Full source text below the storage limit is worth recovering; oversized
		// output remains a reference and cannot turn a page into an unbounded fetch.
		if (it.FullSize > 0 && it.FullSize <= conversationlog.MaxItemBytes || it.FullSize == 0 && isIncompleteExternalToolRow(*it)) && upgrades < 16 && upgradeCtx.Err() == nil {
			upgrades++
			var full proto.Item
			if err := s.historySource(upgradeCtx, machine, "session.item", map[string]any{"session_id": sid, "item_id": it.ID}, &full); err == nil && full.ID == it.ID && full.Seq == it.Seq && !isIncompleteExternalToolRow(full) {
				*it = full
			}
		}
	}
	if upgrades > 0 {
		generation, err := s.historyGeneration(upgradeCtx, machine, sid, through)
		if err != nil {
			items = page.Items
		} else if generation != "" && generation != page.History {
			return db.ErrConversationHistoryChanged
		}
	}
	return st.PutConversationPage(persistCtx, db.ConversationPage{MachineID: machine, SessionID: sid, History: history, ExpectedHistory: expected,
		Revision: revision, FromSeq: from, ThroughSeq: through, Tail: tail, Items: items})
}

// historyHandoff is assistant.handoff read from durable history; skipBackground leaves the background rounds out of
// the recent messages (prompts.BackgroundRounds, assistant.main_handoff_skips_background).
func (s *Service) historyHandoff(ctx context.Context, st conversationHistoryStore, h *db.ConversationHistory, allowPartial, skipBackground bool) (json.RawMessage, bool) {
	if h.TailSeq == nil {
		return nil, false
	}
	partial := !h.SummaryKnown || !conversationlog.Covers(h.Coverage, 0, *h.TailSeq)
	if partial && !allowPartial {
		return nil, false
	}
	read, cancel := s.historyDurableRead(ctx)
	rows, err := st.ConversationItems(read, h.MachineID, h.SessionID, h.History, 0, *h.TailSeq, 500, true)
	cancel()
	if err != nil {
		s.historyDurableReadFailed(ctx, read, h, "handoff", err)
		return nil, false
	}
	result := mainHandoff{Summary: h.Summary, Partial: partial}
	afterCompact := 0
	for _, row := range rows {
		if row.Item.Compact != nil {
			afterCompact = max(afterCompact, row.Item.Seq)
		}
	}
	var rounds prompts.BackgroundRounds
	for _, row := range rows {
		it := row.Item
		background := rounds.In(it)
		if !row.Complete {
			result.Partial = true
			if !allowPartial {
				return nil, false
			}
		}
		if skipBackground && background {
			continue
		}
		if !row.Complete || it.Seq <= afterCompact || it.Kind != proto.KindText || (it.Role != "user" && it.Role != "assistant") {
			continue
		}
		text := strings.TrimSpace(transcript.StripInjected(it.Text))
		if text == "" {
			continue
		}
		result.Recent = append(result.Recent, struct {
			Role string `json:"role"`
			Text string `json:"text"`
		}{it.Role, clip(text, 800)})
	}
	if len(result.Recent) > 12 {
		result.Recent = result.Recent[len(result.Recent)-12:]
	}
	total := 0
	for i := len(result.Recent) - 1; i >= 0; i-- {
		total += len([]rune(result.Recent[i].Text))
		if total > 6000 {
			result.Recent = result.Recent[i+1:]
			break
		}
	}
	if len(result.Recent) == 0 && result.Summary == "" {
		return nil, false
	}
	out, err := json.Marshal(result)
	return out, err == nil
}

func (s *Service) historyKnown(ctx context.Context, machine, sid string) bool {
	st := s.historyDB(ctx)
	if st == nil {
		return false
	}
	h, err := st.ConversationHistory(ctx, machine, sid)
	return err == nil && h != nil
}

func (s *Service) historyWake() {
	s.history.mu.Lock()
	if s.history.wake == nil {
		s.history.wake = make(chan struct{}, 1)
	}
	wake := s.history.wake
	s.history.mu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (s *Service) historyDirty(k searchKey) bool {
	s.history.mu.Lock()
	defer s.history.mu.Unlock()
	return s.history.changes[k] != s.history.checked[k]
}

// Notifications are hints, never source records: an old event may cause a pull
// but cannot put an old generation back into the database.
func (s *Service) historySignal(machine, event string, raw json.RawMessage) {
	keys := []searchKey{}
	switch event {
	case "session.items":
		var p struct {
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal(raw, &p) == nil && p.SessionID != "" {
			keys = append(keys, searchKey{machine, p.SessionID})
		}
	case "sessions.revs":
		var p struct {
			Revs map[string]int64 `json:"revs"`
		}
		if json.Unmarshal(raw, &p) == nil {
			for sid := range p.Revs {
				keys = append(keys, searchKey{machine, sid})
			}
		}
	default:
		return
	}
	expanded := make([]searchKey, 0, len(keys))
	for _, k := range keys {
		for _, alias := range s.physicalAliases(k.machine) {
			expanded = append(expanded, searchKey{alias, k.session})
		}
	}
	keys = expanded

	s.history.mu.Lock()
	if s.history.changes == nil {
		s.history.changes = map[searchKey]uint64{}
	}
	for _, k := range keys {
		s.history.changes[k]++
	}
	s.history.mu.Unlock()
	s.historyWake()
}

// historyLoop does bounded revision-driven pulls, without a session subscription
// or a connected UI. It also catches up after manager/node reconnects and rollback.
func (s *Service) historyLoop(ctx context.Context) {
	if _, ok := s.store().(conversationHistoryStore); !ok {
		return
	}
	s.historyWake()
	s.history.mu.Lock()
	wake := s.history.wake
	s.history.mu.Unlock()
	for {
		s.logicalSweep(ctx)
		s.wakeConversationSwitches()
		s.machineFallbackSweep(ctx, time.Now())
		if st := s.historyDB(ctx); st != nil {
			s.historySweep(ctx, st)
		} else if st, ok := s.store().(conversationHistoryStore); ok {
			rows, _, err := s.readLogicalIndex(false)
			if err == nil && len(rows) > 0 {
				syncCtx := context.WithValue(context.WithValue(ctx, logicalSourceKey{}, true), logicalHistoryOnlyKey{}, true)
				s.historySweep(syncCtx, st)
			}
		}
		timer := time.NewTimer(5 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-wake:
			timer.Stop()
		case <-timer.C:
		}
		// Multiple revisions in one burst share a pull, and source reads stay bounded.
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (s *Service) historySweep(ctx context.Context, st conversationHistoryStore) {
	if s.history.pressure.Holding(s.historyNow()) {
		return // durable reads keep timing out: the sweep's reads and writes wait (histguard.Pressure)
	}
	cfg := s.settings(ctx)
	for _, machine := range s.devices(ctx) {
		if !machine.Online && !machine.Reachable {
			continue
		}
		var list []proto.Session
		if physical := s.physicalDevices(); physical != nil {
			var known bool
			list, known = physical.Sessions(machine.ID)
			if !known {
				continue
			}
			if m, ok := s.fleetMachine(machine.ID); ok {
				for i := range list {
					list[i].Assistant = m.isAssistant(list[i])
				}
			}
		} else {
			var err error
			list, err = s.sessions(ctx, machine.ID)
			if err != nil {
				continue
			}
		}
		aliases := strings.Join(s.physicalAliases(machine.ID), "\x00")
		for _, c := range list {
			if ctx.Err() != nil {
				return
			}
			if !c.Assistant || c.PaneID != "" || c.IsDeleted() || s.isShadowedAssistant(cfg, machine.ID, c.SessionID) {
				continue
			}
			listed := searchKey{machine.ID, c.SessionID}
			// Nothing to read or write since the last authoritative look: no logical lookup either (#22290).
			if s.historyLookHolds(listed, aliases, c) {
				continue
			}
			source := machine.ID
			root, lookupErr := func() (*db.LogicalConversation, error) {
				if logical, ok := s.store().(logicalConversationStore); ok {
					return s.physicalLogicalConversation(ctx, logical, source, c.SessionID)
				}
				return nil, nil
			}()
			if errors.Is(lookupErr, db.ErrConversationDeleted) {
				s.historyNoteLook(listed, historyLook{aliases: aliases, deleted: true}, c)
				continue
			}
			skip := lookupErr != nil || ctx.Value(logicalHistoryOnlyKey{}) != nil && root == nil
			if !skip && root != nil {
				// Retired sources remain readable for frozen history, but their tails do
				// not revise the logical generation. Keep their original durable keys.
				matches := 0
				var matched conversationlog.Segment
				for _, seg := range root.Segments {
					if seg.SessionID == c.SessionID && s.physicalSameMachine(seg.MachineID, source) {
						source = seg.MachineID
						matched = seg
						matches++
					}
				}
				skip = matches != 1
				if !skip && matched.State == "retired" && matched.FrozenEnd != nil && matched.SourceHistory != "" {
					if h, err := st.ConversationHistory(ctx, source, c.SessionID); err == nil && h != nil &&
						h.History == matched.SourceHistory && h.SummaryKnown &&
						conversationlog.Covers(h.Coverage, 0, *matched.FrozenEnd) {
						continue
					}
				}
			}
			if skip {
				// Nothing this look found can be kept (a failed read, no logical conversation where only those are
				// synchronized, a segment it cannot place): the next sweep looks again, as it always has.
				s.historyForgetLook(listed)
				continue
			}
			s.historyNoteLook(listed, historyLook{aliases: aliases, source: source}, c)
			err := s.historySync(ctx, st, source, c)
			if isConversationDeletedErr(err) {
				// Deleted for good (the ledger is never undone): the sweep looks again only when told of it, at a new
				// revision or when a probe falls due, and still finds it deleted before anything is written.
				s.historyNoteLook(listed, historyLook{aliases: aliases, deleted: true}, c)
				continue
			}
			// A concurrent switch can hold the logical row briefly. Observation keeps
			// its NOWAIT fence; contention is not a durable-history failure and needs
			// neither an error log nor a one-minute backoff before the normal sweep.
			if errors.Is(err, db.ErrConversationSwitchBusy) {
				continue
			}
			if err != nil && !errors.Is(err, db.ErrConversationHistoryChanged) && ctx.Err() == nil {
				k := searchKey{source, c.SessionID}
				now := s.historyNow()
				s.history.mu.Lock()
				if s.history.retry == nil {
					s.history.retry = map[searchKey]historyRetry{}
				}
				s.history.retry[k] = historyRetry{now.Add(time.Minute), c.Rev, s.history.changes[k]}
				s.history.mu.Unlock()
				if !errors.Is(err, errHistoryGenerationUnavailable) {
					s.logf("assistant: synchronize durable conversation: %v", err)
				}
			}
		}
	}
}

func isConversationDeletedErr(err error) bool {
	if errors.Is(err, db.ErrConversationDeleted) {
		return true
	}
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == "conversation_deleted"
}

// historyProbeEvery is how long c's stored history goes without its source being asked again.
func historyProbeEvery(c proto.Session) time.Duration {
	if c.Status == proto.StatusOffline {
		// Idle offline conversations whose durable history already covers the full
		// range at the current revision do not need a forced node probe every 30s;
		// still re-probe periodically so a same-revision rewrite is detected.
		return historyOfflineProbeInterval
	}
	return historyProbeInterval
}

// historyState is what the book says of conversation k, listed as c, at now: the change events told of it, whether the
// next look must read its source (force: something told of it, a first look or a probe due), and whether historySync
// has nothing to read at all (idle: a retry wait, or found complete at this revision with nothing told of it since and
// no probe due).
func (s *Service) historyState(k searchKey, c proto.Session, now time.Time) (change uint64, force, idle bool) {
	s.history.mu.Lock()
	change = s.history.changes[k]
	dirty := change != s.history.checked[k]
	probedAt := s.history.probed[k]
	retry := s.history.retry[k]
	settled, wasSettled := s.history.settled[k]
	s.history.mu.Unlock()
	if retry.revision == c.Rev && retry.change == change && now.Before(retry.until) {
		return change, false, true
	}
	force = dirty || probedAt.IsZero() || now.Sub(probedAt) >= historyProbeEvery(c)
	// Found complete at this revision, nothing told of it since and no probe due: the reads would find it so again
	// (the switch, the deletion ledger, the stored history), so they wait for a change or the next probe.
	idle = !force && wasSettled && c.Rev > 0 && settled == (historySettled{revision: c.Rev, change: change})
	return change, force, idle
}

// historyNoteLook keeps what an authoritative look at listed conversation c found (historyLook). A deleted look is
// stamped with c's revision, the change events told of it and the time its probe falls due.
func (s *Service) historyNoteLook(listed searchKey, look historyLook, c proto.Session) {
	if look.deleted {
		look.revision, look.until = c.Rev, s.historyNow().Add(historyProbeEvery(c))
	}
	s.history.mu.Lock()
	defer s.history.mu.Unlock()
	if look.deleted {
		look.change = s.history.changes[listed]
	}
	if s.history.looks == nil {
		s.history.looks = map[searchKey]historyLook{}
	}
	s.history.looks[listed] = look
}

// historyForgetLook drops what the last look at listed conversation found, so the next sweep looks again.
func (s *Service) historyForgetLook(listed searchKey) {
	s.history.mu.Lock()
	delete(s.history.looks, listed)
	s.history.mu.Unlock()
}

// historyLookHolds reports whether the last authoritative look at listed conversation c, under the machine's physical
// aliases, still answers for it: deleted, with nothing told of it, the same revision and no probe due; or kept under a
// source whose history historySync would read nothing for (historyState's idle). The sweep then reads nothing for c.
func (s *Service) historyLookHolds(listed searchKey, aliases string, c proto.Session) bool {
	now := s.historyNow()
	s.history.mu.Lock()
	look, ok := s.history.looks[listed]
	change := s.history.changes[listed]
	s.history.mu.Unlock()
	if !ok || look.aliases != aliases {
		return false
	}
	if look.deleted {
		return look.revision == c.Rev && look.change == change && now.Before(look.until)
	}
	_, _, idle := s.historyState(searchKey{look.source, c.SessionID}, c, now)
	return idle
}

func (s *Service) historySync(ctx context.Context, st conversationHistoryStore, machine string, c proto.Session) error {
	k := searchKey{machine, c.SessionID}
	change, force, idle := s.historyState(k, c, s.historyNow())
	if idle {
		return nil
	}
	release, ok := s.history.persisting.TryAcquire(k)
	if !ok {
		return nil
	}
	defer release(s.historyWake)
	for range 8 {
		if s.historyDB(ctx) == nil {
			return nil
		}
		if err := s.conversationAvailable(ctx, machine, c.SessionID); err != nil {
			return err
		}
		h, err := st.ConversationHistory(ctx, machine, c.SessionID)
		if err != nil {
			return err
		}
		revision := c.Rev
		if !force && h != nil && revision > 0 && h.Revision == revision && h.TailSeq != nil && conversationlog.Covers(h.Coverage, 0, *h.TailSeq) {
			s.history.mu.Lock()
			if s.history.settled == nil {
				s.history.settled = map[searchKey]historySettled{}
			}
			s.history.settled[k] = historySettled{revision: revision, change: change}
			s.history.mu.Unlock()
			return nil
		}
		after := 0
		if h != nil {
			for _, r := range h.Coverage {
				if r.From == 0 {
					after = r.Through
					break
				}
			}
		}
		p := historyParams{SessionID: c.SessionID, After: &after, LazyImages: true}
		page, err := s.historyAfter(ctx, machine, c.SessionID, after)
		if err != nil {
			return err
		}
		if h != nil && page.History != "" && page.History != h.History && after != 0 {
			after = 0
			p.After = &after
			page, err = s.historyAfter(ctx, machine, c.SessionID, after)
			if err != nil {
				return err
			}
		}
		if err := s.historyRemember(ctx, st, machine, c.SessionID, h, p, page, revision); err != nil {
			return err
		}
		if logical, ok := s.store().(logicalConversationStore); ok {
			prevHistory := ""
			if h != nil {
				prevHistory = h.History
			}
			if err := histguard.ObserveLogicalSource(ctx, prevHistory, page.History, page.endSeq(),
				func(cctx context.Context) (histguard.ActiveLogicalState, bool) {
					return s.activeLogicalState(cctx, logical, machine, c.SessionID)
				},
				func(cctx context.Context) error {
					return logical.ObserveConversationSource(cctx, machine, c.SessionID, page.History)
				},
				s.logicalChanged, func(m string, payload map[string]any) { s.logicalEmit(m, "session.items", payload) }); err != nil {
				return err
			}
			if err := logical.ObserveConversationRevision(ctx, machine, c.SessionID, c.Rev); err != nil {
				return err
			}
			s.logicalChanged()
		}
		if page.MoreAfter && page.endSeq() <= after {
			return errors.New("runtime history cursor did not advance")
		}
		if !page.MoreAfter {
			fresh, err := st.ConversationHistory(ctx, machine, c.SessionID)
			if err != nil || fresh == nil {
				return err
			}
			needSummary := !fresh.SummaryKnown
			for _, it := range page.Items {
				needSummary = needSummary || it.Compact != nil
			}
			if needSummary {
				var handoff mainHandoff
				cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
				err := s.historySource(cctx, machine, DeviceAssistantHandoff, map[string]any{"session_id": c.SessionID}, &handoff)
				cancel()
				if err == nil {
					// The summary is read separately; fence a rewrite between the page and summary reads.
					cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
					generation, verifyErr := s.historyGeneration(cctx, machine, c.SessionID, intValue(fresh.TailSeq))
					cancel()
					if verifyErr != nil {
						return verifyErr
					}
					if generation != fresh.History {
						return db.ErrConversationHistoryChanged
					}
					if err := st.PutConversationSummary(ctx, machine, c.SessionID, fresh.History, fresh.Revision, textfmt.ClipHandoffSummaryBytes(handoff.Summary, textfmt.HandoffSummaryMaxBytes)); err != nil {
						return err
					}
				}
			}
			probedAt := s.historyNow()
			s.history.mu.Lock()
			if s.history.checked == nil {
				s.history.checked = map[searchKey]uint64{}
			}
			if s.history.probed == nil {
				s.history.probed = map[searchKey]time.Time{}
			}
			s.history.checked[k], s.history.probed[k] = change, probedAt
			delete(s.history.retry, k)
			s.history.mu.Unlock()
			return nil
		}
	}
	s.historyWake() // more legacy pages remain; continue in the next bounded sweep
	return nil
}

func (s *Service) historyRoutes() {
	s.handle("GET /api/v1/assistant/history", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		st, ok := s.store().(conversationHistoryStore)
		if !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		stats, err := st.ConversationHistoryStats(r.Context())
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"enabled": s.historyDB(r.Context()) != nil, "stats": stats})
	})
	s.handle("PUT /api/v1/assistant/history", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var p struct {
			Enabled *bool `json:"enabled"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&p); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		if p.Enabled == nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if s.store() == nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if err := s.store().PutSetting(r.Context(), conversationHistoryKey, p); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		if *p.Enabled {
			s.history.mu.Lock()
			s.history.retry = nil
			s.history.probed = nil
			s.history.mu.Unlock()
		}
		s.historyWake()
		apierr.WriteJSON(w, p)
	})
}
