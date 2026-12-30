//go:build !persona_without_task_workspace && !persona_without_lark && !persona_core_only

package all

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/syncread"
	"github.com/nwverse/persona/server/extensions/lark/syncrun"
	"github.com/nwverse/persona/server/extensions/lark/syncstore"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

func storageDB(t *testing.T) *db.DB {
	t.Helper()
	address := os.Getenv(dbtest.Env)
	if address == "" {
		t.Skip(dbtest.Env + " not set")
	}
	d, err := db.Open(t.Context(), address, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	if err := d.TruncateForTest(t.Context()); err != nil {
		t.Fatal(err)
	}
	return d
}

// extensionRecords is one process of an installed extension on the host's real record storage.
type extensionRecords struct {
	d     *db.DB
	scope extension.StorageScope
}

// installRecords installs the extension id and starts its first process.
func installRecords(ctx context.Context, d *db.DB, id string) (*extensionRecords, error) {
	at := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	rec := extension.Record{ID: id, Source: extension.SourceInstalled, Version: "1.0.0", Manifest: json.RawMessage(`{"id":"` + id + `"}`),
		Granted: extension.Permissions{Storage: &extension.StoragePermission{Records: syncstore.Collections}}, Enabled: true, InstalledAt: at, UpdatedAt: at}
	if err := d.PutExtension(ctx, rec); err != nil {
		return nil, err
	}
	return (&extensionRecords{d, extension.StorageScope{Plugin: rec.StorageKey(), PublicID: rec.ID, InstalledAt: at, UpdatedAt: at,
		Granted: rec.Granted.Storage}}).restart(ctx)
}

// restart is the next process of the same installation. The one before can no longer write.
func (r *extensionRecords) restart(ctx context.Context) (*extensionRecords, error) {
	scope := r.scope
	scope.Run, scope.Start = "run-"+rand.Text(), true
	initial, err := json.Marshal(storage.NewState())
	if err != nil {
		return nil, err
	}
	if _, err := r.d.ExtensionStorage(ctx, scope, initial, storage.BindRun(scope.Run)); err != nil {
		return nil, err
	}
	scope.Start = false
	return &extensionRecords{r.d, scope}, nil
}

func (r *extensionRecords) StorageRequest(context.Context) (wire.StorageRequestResult, error) {
	return wire.StorageRequestResult{RequestID: storage.NewRequestID(time.Now())}, nil
}

func recordOnWire(r extension.StorageRecord) wire.StorageRecord {
	return wire.StorageRecord{Key: string(r.Key), Revision: strconv.FormatInt(int64(r.Revision), 10), Seq: strconv.FormatInt(int64(r.Seq), 10),
		SortKeyB64: base64.StdEncoding.EncodeToString(r.SortKey), DataB64: base64.StdEncoding.EncodeToString(r.Data)}
}

func (r *extensionRecords) RecordsGet(ctx context.Context, p wire.RecordsGetParams) (wire.RecordsGetResult, error) {
	q := extension.RecordGetQuery{Collection: extension.RecordCollection(p.Collection)}
	for _, k := range p.Keys {
		q.Keys = append(q.Keys, extension.RecordLogicalKey(k))
	}
	if err := storage.ValidateRecordGet(q); err != nil {
		return wire.RecordsGetResult{}, err
	}
	got, err := r.d.ExtensionRecordsGet(ctx, r.scope, q)
	out := wire.RecordsGetResult{Consumed: got.Consumed}
	for _, l := range got.Results {
		item := wire.RecordLookup{Key: string(l.Key), Found: l.Found}
		if l.Record != nil {
			rec := recordOnWire(*l.Record)
			item.Record = &rec
		}
		out.Results = append(out.Results, item)
	}
	return out, err
}

func (r *extensionRecords) RecordsScan(ctx context.Context, p wire.RecordsScanParams) (wire.RecordsScanResult, error) {
	lower, err1 := base64.StdEncoding.DecodeString(p.LowerB64)
	upper, err2 := base64.StdEncoding.DecodeString(p.UpperB64)
	q := extension.RecordScanQuery{Collection: extension.RecordCollection(p.Collection), Order: extension.RecordScanOrder(p.Order),
		Lower: lower, Upper: upper, Cursor: p.Cursor, Limit: p.Limit}
	if err := errors.Join(err1, err2, storage.ValidateRecordScan(q)); err != nil {
		return wire.RecordsScanResult{}, err
	}
	got, err := r.d.ExtensionRecordsScan(ctx, r.scope, q)
	var records []wire.StorageRecord
	for _, rec := range got.Records {
		records = append(records, recordOnWire(rec))
	}
	return wire.RecordsScanResult{NextCursor: got.NextCursor, HasMore: got.HasMore, Records: records}, err
}

func (r *extensionRecords) RecordsCommit(ctx context.Context, b ext.RecordBatch) (wire.RecordsCommitResult, error) {
	ops := make([]extension.RecordOperation, len(b.Ops))
	for i, op := range b.Ops {
		rev, err := strconv.ParseInt(op.ExpectedRevision, 10, 64)
		if err != nil {
			return wire.RecordsCommitResult{}, err
		}
		kind := extension.RecordOpRemove
		if op.Op == "put" {
			kind = extension.RecordOpPut
		}
		ops[i] = extension.RecordOperation{Op: kind, Collection: extension.RecordCollection(op.Collection),
			Key: extension.RecordLogicalKey(op.Key), Expected: extension.RecordRevision(rev)}
		if op.Op == "put" {
			sortKey, err1 := base64.StdEncoding.DecodeString(*op.SortKeyB64)
			data, err2 := base64.StdEncoding.DecodeString(*op.DataB64)
			if err := errors.Join(err1, err2); err != nil {
				return wire.RecordsCommitResult{}, err
			}
			ops[i].SortKey, ops[i].Data = sortKey, data
		}
	}
	plan, err := storage.PlanRecordBatch(b.RequestID, nil, ops)
	if err != nil {
		return wire.RecordsCommitResult{}, err
	}
	for i := range plan.PartCount {
		part, err := plan.Part(i)
		if err != nil {
			return wire.RecordsCommitResult{}, err
		}
		if _, err := r.d.ExtensionRecordsCommitPart(ctx, r.scope, part); err != nil {
			return wire.RecordsCommitResult{}, err
		}
	}
	return wire.RecordsCommitResult{}, nil
}

// tables is a binding's part of the hub's tables, as a run has it.
type tables struct {
	d   *db.DB
	key string
}

func (s tables) Cursors(ctx context.Context) (map[string]string, error) {
	return s.d.LarkSyncCursors(ctx, s.key)
}

func (s tables) Index(ctx context.Context, keys []string) (map[string]syncread.IndexRecord, error) {
	got, err := s.d.LarkSyncIndex(ctx, keys)
	out := map[string]syncread.IndexRecord{}
	for k, r := range got {
		rec := syncread.IndexRecord{Key: r.Key, Kind: syncread.RecordKind(r.Kind), Revision: r.Revision, BodyHash: r.BodyHash}
		for _, src := range r.Sources {
			rec.Sources = append(rec.Sources, syncread.SourceRef(src))
		}
		out[k] = rec
	}
	return out, err
}

func (s tables) OutboxAfter(ctx context.Context, kind syncrun.Kind, after int64, limit int) ([]syncrun.Row, error) {
	got, err := s.d.LarkSyncOutboxAfter(ctx, larksyncwire.OutboxKind(kind), after, limit)
	var out []syncrun.Row
	for _, o := range got {
		out = append(out, syncrun.Row{Seq: o.Seq, Kind: syncrun.Kind(o.Kind), CanonicalKey: o.CanonicalKey, Payload: syncrun.RowPayload(o.Payload)})
	}
	return out, err
}

func (s tables) Commit(ctx context.Context, cursors map[string]string, recs []syncread.IndexRecord, rows []syncrun.Row) error {
	var index []larksyncwire.IndexRecord
	for _, r := range recs {
		rec := larksyncwire.IndexRecord{Key: r.Key, Kind: string(r.Kind), Revision: r.Revision, BodyHash: r.BodyHash}
		for _, src := range r.Sources {
			rec.Sources = append(rec.Sources, larksyncwire.SourceRef(src))
		}
		index = append(index, rec)
	}
	var outbox []larksyncwire.OutboxRow
	for _, o := range rows {
		outbox = append(outbox, larksyncwire.OutboxRow{Kind: larksyncwire.OutboxKind(o.Kind), CanonicalKey: o.CanonicalKey, Payload: larksyncwire.OutboxPayload(o.Payload)})
	}
	return s.d.CommitLarkSyncRun(ctx, capabilitywire.FirstTenure(), s.key, cursors, index, outbox)
}

// stored is everything a store holds that must be the same on both sides: not the times of the writes. Sequence numbers
// count from the first row, because the tables' own goes on from one check to the next.
func stored(t rapid.TB, at func(binding string) syncrun.Store, bindings, keys []string) string {
	t.Helper()
	ctx := context.Background()
	var b strings.Builder
	for _, binding := range bindings {
		cursors, err := at(binding).Cursors(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range slices.Sorted(maps.Keys(cursors)) {
			fmt.Fprintf(&b, "cursor %s %q %q\n", binding, k, cursors[k])
		}
	}
	for part := range slices.Chunk(keys, 1000) {
		recs, err := at(bindings[0]).Index(ctx, part)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range slices.Sorted(maps.Keys(recs)) {
			r := recs[k]
			fmt.Fprintf(&b, "index %s %s %d %s %v\n", r.Key, r.Kind, r.Revision, r.BodyHash, r.Sources)
		}
	}
	var all []syncrun.Row
	for _, kind := range []syncrun.Kind{syncrun.Chat, syncrun.Doc} {
		for after := int64(0); ; {
			rows, err := at(bindings[0]).OutboxAfter(ctx, kind, after, 3)
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, rows...)
			if len(rows) < 3 {
				break
			}
			after = rows[2].Seq
		}
	}
	slices.SortFunc(all, func(x, y syncrun.Row) int { return int(x.Seq - y.Seq) })
	for _, r := range all {
		var v any
		if err := json.Unmarshal(r.Payload, &v); err != nil { // jsonb keeps neither spaces nor the keys' order
			t.Fatal(err)
		}
		p, _ := json.Marshal(v)
		fmt.Fprintf(&b, "%s %d %s %s\n", r.Kind, r.Seq-all[0].Seq, r.CanonicalKey, p)
	}
	return b.String()
}

// The same runs leave the same cursors, index, outbox and sequence numbers in the extension's records as in the hub's
// tables, on the real storage of both.
func TestExtensionStoreKeepsWhatTheTablesKeep(t *testing.T) {
	d := storageDB(t)
	bindings := []string{"primary~a", "bsync~b"}
	keys := []string{"feishu_doc:a", "feishu_doc:b", "feishu_msg:c", "feishu_minute:d"}
	n := 0
	rapid.Check(t, func(t *rapid.T) {
		ctx := context.Background()
		if err := d.TruncateForTest(ctx); err != nil {
			t.Fatal(err)
		}
		n++
		hub, err := installRecords(ctx, d, fmt.Sprintf("lark-store-%d", n))
		if err != nil {
			t.Fatal(err)
		}
		records := syncstore.New(hub, time.Now)
		text := rapid.StringOfN(rapid.RuneFrom([]rune{'a', '文', 0, '"', '<', '\n', '\\', '\u2028'}), 0, 12, -1)
		for range rapid.IntRange(1, 5).Draw(t, "runs") {
			b := rapid.SampledFrom(bindings).Draw(t, "binding")
			cursors := rapid.MapOfN(rapid.SampledFrom([]string{"drive", "wiki:s", "im:oc_1", "links_queue"}), rapid.StringMatching(`[a-z{}":]{0,20}`), 0, 3).Draw(t, "cursors")
			var recs []syncread.IndexRecord
			for _, k := range rapid.SliceOfN(rapid.SampledFrom(keys), 0, 5).Draw(t, "index") {
				recs = append(recs, syncread.IndexRecord{Key: k, Kind: rapid.SampledFrom([]syncread.RecordKind{"", "doc"}).Draw(t, "kind"), Revision: rapid.Int64Range(0, 3).Draw(t, "revision"),
					BodyHash: rapid.SampledFrom([]string{"", "x", "y"}).Draw(t, "hash"), Sources: []syncread.SourceRef{{Channel: "larksync", Binding: b,
						Entry: rapid.SampledFrom([]string{"drive", "chat"}).Draw(t, "entry"), SeenAt: time.Unix(5, 0).UTC()}}})
			}
			var rows []syncrun.Row
			for range rapid.IntRange(0, 4).Draw(t, "rows") {
				p, _ := json.Marshal(map[string]string{"text": text.Draw(t, "text")})
				rows = append(rows, syncrun.Row{Kind: rapid.SampledFrom([]syncrun.Kind{syncrun.Chat, syncrun.Doc}).Draw(t, "row"), CanonicalKey: "k", Payload: p})
			}
			for side, s := range map[string]syncrun.Store{"tables": tables{d, b}, "records": records.For(b)} {
				if err := s.Commit(ctx, cursors, recs, rows); err != nil {
					t.Fatalf("%s: %v", side, err)
				}
			}
		}
		got := stored(t, records.For, bindings, keys)
		want := stored(t, func(b string) syncrun.Store { return tables{d, b} }, bindings, keys)
		if got != want {
			t.Fatalf("records\n%s\ntables\n%s", got, want)
		}
	})
}

// A first read of a large account goes over both limits of one commit, with a cursor of the size seen in practice. It is
// stored whole, and the next process finds it.
func TestExtensionStoreTakesARunOverTheLimits(t *testing.T) {
	d, ctx := storageDB(t), t.Context()
	hub, err := installRecords(ctx, d, "lark-large")
	if err != nil {
		t.Fatal(err)
	}
	const messages = ext.RecordBatchOperations + 1000
	keys, recs := make([]string, messages), make([]syncread.IndexRecord, messages)
	for i := range recs {
		keys[i] = fmt.Sprintf("feishu_msg:om_%06d", i)
		recs[i] = syncread.IndexRecord{Key: keys[i], Kind: "message", Revision: 1, Sources: []syncread.SourceRef{{Channel: "larksync", Binding: "b", Entry: "chat"}}}
	}
	cursors := map[string]string{"links_queue": strings.Repeat("0123456789abcdef", 4600<<10/16), "drive": "1"}
	var rows []syncrun.Row
	for i := range 70 {
		p, _ := json.Marshal(map[string]string{"text": strings.Repeat(string(rune('a'+i%26)), 1<<20)})
		rows = append(rows, syncrun.Row{Kind: syncrun.Doc, CanonicalKey: fmt.Sprint("feishu_doc:", i), Payload: p})
	}
	began := time.Now()
	if err := syncstore.New(hub, time.Now).For("b").Commit(ctx, cursors, recs, rows); err != nil {
		t.Fatal(err)
	}
	t.Logf("stored in %s", time.Since(began).Round(time.Millisecond))
	if hub, err = hub.restart(ctx); err != nil {
		t.Fatal(err)
	}
	s := syncstore.New(hub, time.Now)
	got, err := s.For("b").Cursors(ctx)
	if err != nil || !maps.Equal(got, cursors) {
		t.Fatalf("%d cursors, %v", len(got), err)
	}
	index, err := s.For("b").Index(ctx, keys)
	if err != nil || len(index) != messages {
		t.Fatalf("%d of %d index records, %v", len(index), messages, err)
	}
	docs, err := s.OutboxAfter(ctx, syncrun.Doc, 0, 100)
	if err != nil || len(docs) != len(rows) || docs[69].Seq != 70 || len(docs[69].Payload) != len(rows[69].Payload) {
		t.Fatalf("%d documents, %v", len(docs), err)
	}
}
