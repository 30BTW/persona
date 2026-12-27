package syncrun

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/extensions/lark/internal/wire"
	"github.com/nwverse/persona/server/extensions/lark/larkauth"
	"github.com/nwverse/persona/server/extensions/lark/syncread"
)

// index is what a run reads the index through: what it staged first, then the storage's. Nothing is written before the
// commit, so a run whose hand-over fails reads the same content again.
type index struct {
	store  Store
	mu     sync.Mutex
	staged map[string]syncread.IndexRecord
	order  []string
}

func (x *index) Lookup(ctx context.Context, keys []string) (map[string]syncread.IndexRecord, error) {
	out := map[string]syncread.IndexRecord{}
	var ask []string
	x.mu.Lock()
	for _, k := range keys {
		if r, ok := x.staged[k]; ok {
			out[k] = r
		} else {
			ask = append(ask, k)
		}
	}
	x.mu.Unlock()
	if len(ask) == 0 {
		return out, nil
	}
	got, err := x.store.Index(ctx, ask)
	if err != nil {
		return nil, err
	}
	for k, r := range got {
		out[k] = r
	}
	return out, nil
}

// Put stages recs; a key staged twice keeps the later record with the sources of both.
func (x *index) Put(_ context.Context, recs []syncread.IndexRecord) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.staged == nil {
		x.staged = map[string]syncread.IndexRecord{}
	}
	for _, r := range recs {
		if r.Key == "" {
			continue
		}
		if have, ok := x.staged[r.Key]; ok {
			r.Sources = syncread.MergeSources(have.Sources, r.Sources)
		} else {
			x.order = append(x.order, r.Key)
		}
		x.staged[r.Key] = r
	}
	return nil
}

func (x *index) records() []syncread.IndexRecord {
	x.mu.Lock()
	defer x.mu.Unlock()
	out := make([]syncread.IndexRecord, 0, len(x.order))
	for _, k := range x.order {
		out = append(out, x.staged[k])
	}
	return out
}

// detail is err in the platform's words, never a token.
func detail(err error) string {
	var e *syncread.Error
	if errors.As(err, &e) && e != nil {
		return larkauth.FormatErrorDetail(string(e.Kind), e.Code, e.Msg)
	}
	s := err.Error()
	if len(s) > 300 {
		s = strings.ToValidUTF8(s[:300], "")
	}
	return s
}

var unsafeID = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`[^\p{L}\p{N}._@+-]+`) })

// Rows turn a run's result into the outbox's rows: one chat batch per chat (filed as
// "larksync-<chat id>", whichever binding read it) and one item per document. It also says how many of each.
func Rows(b syncread.Binding, res syncread.Result, now time.Time) (rows []Row, chats, docs int) {
	byChat := map[syncread.ChatID]*ChatBatch{}
	var order []syncread.ChatID
	for _, m := range res.Messages {
		cb := byChat[m.ChatID]
		if cb == nil {
			kind := wire.ConversationGroup
			if m.ChatType == wire.ChatP2P {
				kind = wire.ConversationDM
			}
			cb = &ChatBatch{Chat: SourceChat{ID: m.ChatID, Name: m.ChatName, Kind: kind, Topic: m.ChatType == wire.ChatTopic}}
			byChat[m.ChatID] = cb
			order = append(order, m.ChatID)
		}
		if cb.Chat.Name == "" {
			cb.Chat.Name = m.ChatName
		}
		var media []string
		for _, f := range m.Files {
			media = append(media, f.Ref)
		}
		cb.Messages = append(cb.Messages, history.SourceMessage{ID: string(m.ID), SenderID: string(m.SenderID), SenderName: m.SenderName,
			Mine: m.Mine, Type: string(m.Type), Text: m.Text, At: m.At, Media: media})
	}
	for _, id := range order {
		cb := byChat[id]
		slices.SortStableFunc(cb.Messages, func(x, y history.SourceMessage) int { return x.At.Compare(y.At) })
		raw, err := json.Marshal(cb)
		if err != nil {
			continue
		}
		rows = append(rows, Row{Kind: Chat, CanonicalKey: "chat:" + string(id), Payload: raw})
		chats++
	}
	for _, d := range res.Docs {
		token := d.ObjToken
		if token == "" {
			token = strings.TrimPrefix(strings.TrimPrefix(d.Key, syncread.KeyDoc), syncread.KeyMinute)
		}
		kind := d.Kind
		if kind == "" {
			kind = wire.ItemDocs
		}
		sources := d.Sources
		if len(sources) == 0 {
			sources = []syncread.SourceRef{{Channel: syncread.ConnectorID, Binding: b.Key, Account: b.AccountID, SeenAt: now}}
		}
		var signals []string
		if kind == wire.ItemDocs {
			signals = syncread.CanonicalSignals(d.Signals)
		}
		it := Item{Kind: kind, Source: syncread.ConnectorID, ID: wire.ItemID(safeID(token)), Title: d.Title, URL: d.URL, At: d.At,
			Note: d.Note, Seen: now, Signals: signals, CanonicalKey: d.Key, Aliases: d.Aliases, Revision: d.Revision, BodyHash: d.BodyHash, Content: d.Body,
			Sources: sources}
		raw, err := json.Marshal(it)
		if err != nil {
			continue
		}
		rows = append(rows, Row{Kind: Doc, CanonicalKey: d.Key, Payload: raw})
		docs++
	}
	return rows, chats, docs
}

// safeID turns a source id into a directory-safe knowledge-base item ID (matching kb.SafeID).
func safeID(s string) string {
	s = unsafeID().ReplaceAllString(s, "_")
	s = strings.Trim(s, "._")
	if len(s) > 120 {
		s = strings.ToValidUTF8(s[:120], "")
	}
	return s
}
