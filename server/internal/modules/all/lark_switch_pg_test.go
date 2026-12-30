//go:build !persona_without_task_workspace && !persona_without_lark && !persona_core_only

package all

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/syncread"
	"github.com/nwverse/persona/server/extensions/lark/syncrun"
	"github.com/nwverse/persona/server/extensions/lark/syncstore"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larksyncwire"
	"github.com/nwverse/persona/server/internal/modules/lark/larksync"
	"github.com/nwverse/persona/server/internal/secretkey"
)

// switchHost is a host whose store and extension storage are the real ones.
type switchHost struct {
	d    *db.DB
	box  *secretkey.Box
	next *extensionRecords
}

func (h *switchHost) HasSettings() bool { return true }
func (h *switchHost) Setting(ctx context.Context, key string, out any) (bool, error) {
	return h.d.Setting(ctx, key, out)
}
func (h *switchHost) PutSetting(ctx context.Context, key string, v any) error {
	return h.d.PutSetting(ctx, key, v)
}
func (h *switchHost) SyncStore() larksyncwire.Store           { return h.d }
func (h *switchHost) SealSecret(plain string) (string, error) { return h.box.Seal(plain) }
func (h *switchHost) OpenSecret(s string) (string, error)     { return h.box.Open(s) }
func (h *switchHost) PrimaryApp(context.Context) (appID, secret, domain string) {
	return "cli_primary", "", "feishu"
}
func (h *switchHost) PrimaryTokens(context.Context) larksyncwire.TokenSource {
	return struct{ larksyncwire.TokenSource }{}
}
func (h *switchHost) Registrar() botport.SyncRegistrar                          { return nil }
func (h *switchHost) RegisteredDomain(region string) string                     { return region }
func (h *switchHost) CanWrite(*http.Request) bool                               { return true }
func (h *switchHost) RunContext() context.Context                               { return context.Background() }
func (h *switchHost) Logf(string, ...any)                                       {}
func (h *switchHost) BotLang(context.Context) i18n.Lang                         { return i18n.En }
func (h *switchHost) UserLang() i18n.Lang                                       { return i18n.En }
func (h *switchHost) Audit(context.Context, string, map[string]any)             {}
func (h *switchHost) KBKick(string, connectorwire.Scope)                        {}
func (h *switchHost) EmitLarkMessages(string, []larksyncwire.Message)           {}
func (h *switchHost) PushLocalized(func(i18n.Lang) map[string]any, string)      {}
func (h *switchHost) IsMember() bool                                            { return false }
func (h *switchHost) SyncSuccessor(context.Context) (larksync.Successor, error) { return h, nil }

func (h *switchHost) VerifyToken(context.Context) (capabilitywire.SuccessorID, error) {
	return capabilitywire.SuccessorID(h.next.scope.PublicID), nil
}

// Every start and stop is another process of the extension's storage: the one before can no longer write.
func (h *switchHost) Stop(ctx context.Context) (capabilitywire.Records, error) {
	next, err := h.next.restart(ctx)
	h.next = next
	return pgWireRecords{next}, err
}
func (h *switchHost) Start(ctx context.Context) (capabilitywire.Records, error) {
	return h.Stop(ctx)
}
func (h *switchHost) Records(context.Context) (capabilitywire.Records, error) {
	return pgWireRecords{h.next}, nil
}

// pgWireRecords adapts the extension store's ext batch commit to the wire contract.
type pgWireRecords struct{ *extensionRecords }

func (w pgWireRecords) RecordsCommit(ctx context.Context, p wire.RecordsCommitParams) (wire.RecordsCommitResult, error) {
	return w.extensionRecords.RecordsCommit(ctx, ext.RecordBatch{RequestID: p.RequestID, Guards: p.Guards, Ops: p.Ops})
}

// sums reads both sides' stores to the same kind of digest.
type hubSaved struct {
	syncstore.Saved
	last *int64
}

func (s hubSaved) Index(r larksyncwire.IndexRecord) error {
	rec := syncread.IndexRecord{Key: r.Key, Kind: syncread.RecordKind(r.Kind), Revision: r.Revision, BodyHash: r.BodyHash, Updated: r.Updated}
	for _, src := range r.Sources {
		rec.Sources = append(rec.Sources, syncread.SourceRef(src))
	}
	return s.Saved.Index(rec)
}
func (s hubSaved) Seq(last int64) error { *s.last = last; return s.Saved.Seq(last) }
func (s hubSaved) Row(o larksyncwire.OutboxRow) error {
	return s.Saved.Row(syncrun.Row{Seq: o.Seq, Kind: syncrun.Kind(o.Kind), CanonicalKey: o.CanonicalKey, Payload: syncrun.RowPayload(o.Payload), CreatedAt: o.CreatedAt})
}

// The sync goes to the extension's real storage and back to the real tables, with a cursor, documents and an index over
// every limit of one record and one commit. Both hold the same each time, and the sequence goes on.
func TestTheSyncGoesAndComesBackOnTheRealStorage(t *testing.T) {
	d, ctx := storageDB(t), t.Context()
	records, err := installRecords(ctx, d, "lark-switch")
	if err != nil {
		t.Fatal(err)
	}
	h := &switchHost{d: d, box: secretkey.New(filepath.Join(t.TempDir(), "key")), next: records}
	svc := larksync.NewService(h)
	var last int64 // the tables' sequence, which goes on from one test to the next
	tablesHold := func() string {
		t.Helper()
		var sum syncstore.Digest
		if err := d.ReadLarkSync(ctx, hubSaved{&sum, &last}); err != nil {
			t.Fatal(err)
		}
		return sum.String()
	}
	recordsHold := func() string {
		t.Helper()
		var sum syncstore.Digest
		if err := syncstore.New(h.next, time.Now).Read(ctx, &sum); err != nil {
			t.Fatal(err)
		}
		return sum.String()
	}
	run := func(n int) (map[string]string, []syncread.IndexRecord, []syncrun.Row) {
		recs := make([]syncread.IndexRecord, n)
		for i := range recs {
			recs[i] = syncread.IndexRecord{Key: fmt.Sprintf("feishu_msg:om_%d_%06d", n, i), Kind: "message", Revision: 1,
				Sources: []syncread.SourceRef{{Channel: "larksync", Binding: "b", Entry: "chat", SeenAt: time.Unix(5, 0).UTC()}}}
		}
		var rows []syncrun.Row
		for i := range 70 {
			p, _ := json.Marshal(map[string]any{"text": "\x00" + strings.Repeat("文<", 150<<10), "n": i, "at": 1.5})
			rows = append(rows, syncrun.Row{Kind: []syncrun.Kind{syncrun.Chat, syncrun.Doc}[i%2], CanonicalKey: fmt.Sprint("k", i), Payload: p})
		}
		return map[string]string{"links_queue": strings.Repeat("0123456789abcdef", 4600<<10/16), "drive": fmt.Sprint(n)}, recs, rows
	}
	cursors, recs, rows := run(ext.RecordBatchOperations + 1000)
	if err := (tables{d, "b"}).Commit(ctx, cursors, recs, rows); err != nil {
		t.Fatal(err)
	}
	was, before, began := tablesHold(), last, time.Now()
	if err := svc.HandOver(ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("handed over in %s: %s", time.Since(began).Round(time.Millisecond), was)
	if got := recordsHold(); got != was {
		t.Fatalf("the extension has %s, the tables %s", got, was)
	}
	if err := (tables{d, "b"}).Commit(ctx, cursors, nil, nil); !errors.Is(err, capabilitywire.ErrNotOwner) {
		t.Fatalf("a late run of the built-in: %v", err)
	}
	stopped := h.next
	cursors, recs, rows = run(500)
	if err := syncstore.New(h.next, time.Now).For("b").Commit(ctx, cursors, recs, rows); err != nil {
		t.Fatal(err)
	}
	has := recordsHold()
	began = time.Now()
	if err := svc.TakeBack(ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("taken back in %s: %s", time.Since(began).Round(time.Millisecond), has)
	if got := tablesHold(); got != has || got == was || last != before+70 {
		t.Fatalf("the tables have %s, the extension had %s", got, has)
	}
	if err := syncstore.New(stopped, time.Now).For("b").Commit(ctx, cursors, nil, nil); err == nil {
		t.Fatal("the stopped process of the extension stored a run")
	}
	held, err := d.LarkSyncTenure(ctx)
	if err != nil || held != (capabilitywire.Tenure{Owner: capabilitywire.OwnerBuiltin, Generation: 3}) {
		t.Fatalf("%+v, %v", held, err)
	}
	if err := d.CommitLarkSyncRun(ctx, held, "b", nil, nil, []larksyncwire.OutboxRow{{Kind: larksyncwire.OutboxDoc, CanonicalKey: "next", Payload: larksyncwire.OutboxPayload(`{}`)}}); err != nil {
		t.Fatal(err)
	}
	next, err := d.LarkSyncOutboxAfter(ctx, larksyncwire.OutboxDoc, last, 10)
	if err != nil || len(next) != 1 || next[0].Seq != last+1 {
		t.Fatalf("after row %d come %d rows, %v", last, len(next), err)
	}
}
