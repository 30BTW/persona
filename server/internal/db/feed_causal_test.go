package db

import (
	"context"
	"encoding/json"
	"io/fs"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/proto"
)

const feedCausalMigration = "20261225225819_assistant_feed_causal.sql"

func applyMigrationSQL(t *testing.T, d *DB) {
	t.Helper()
	raw, err := fs.ReadFile(migrations, "migrations/manager/"+feedCausalMigration)
	if err != nil {
		t.Fatal(err)
	}
	var sql strings.Builder
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "--") {
			continue
		}
		sql.WriteString(line)
		sql.WriteByte('\n')
	}
	for _, stmt := range strings.Split(sql.String(), ";") {
		stmt = strings.TrimSpace(stmt)
		if stmt == "" {
			continue
		}
		if _, err := d.pool.Exec(context.Background(), stmt); err != nil {
			t.Fatalf("re-apply %s: %v\n%s", feedCausalMigration, err, stmt)
		}
	}
}

func feedColumnInfo(t *testing.T, d *DB, table, column string) (dataType, nullable, defaultValue string, exists bool) {
	t.Helper()
	err := d.pool.QueryRow(context.Background(), `SELECT data_type, is_nullable, coalesce(column_default, '')
		FROM information_schema.columns WHERE table_schema='public' AND table_name=$1 AND column_name=$2`,
		table, column).Scan(&dataType, &nullable, &defaultValue)
	if err != nil {
		return "", "", "", false
	}
	return dataType, nullable, defaultValue, true
}

func TestFeedCausalMigrationFreshSchemaAndIdempotency(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, freshDatabase(t), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, col := range []struct {
		name, typ, nullable string
	}{
		{"turn_id", "text", "YES"},
		{"after_item_id", "text", "YES"},
		{"causal_seq", "bigint", "YES"},
		{"causal_epoch", "bigint", "YES"},
	} {
		typ, nullable, _, ok := feedColumnInfo(t, d, "assistant_feed", col.name)
		if !ok || typ != col.typ || nullable != col.nullable {
			t.Fatalf("assistant_feed.%s = type %q nullable %q ok=%v, want %q %q", col.name, typ, nullable, ok, col.typ, col.nullable)
		}
	}
	for _, col := range []string{"conversation", "next_causal_seq", "causal_epoch", "clear_epoch", "clear_before_seq", "updated_at"} {
		if _, _, _, ok := feedColumnInfo(t, d, "assistant_feed_causal_state", col); !ok {
			t.Fatalf("assistant_feed_causal_state.%s missing", col)
		}
	}
	// An older build's insert names only the pre-existing columns: anchors stay NULL and
	// the epoch takes the default pre-causal watermark 0, never a fabricated anchor.
	if _, err := d.pool.Exec(ctx, `INSERT INTO assistant_feed (id, conversation, at, kind, ref, body)
		VALUES ('old-row', 'conv-fresh', $1, 'notice', '', '{"owner_item_id":"u1"}'::jsonb)`, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	var turnID, afterID *string
	var causalSeq, causalEpoch *int64
	if err := d.pool.QueryRow(ctx, `SELECT turn_id, after_item_id, causal_seq, causal_epoch FROM assistant_feed WHERE id='old-row'`).
		Scan(&turnID, &afterID, &causalSeq, &causalEpoch); err != nil {
		t.Fatal(err)
	}
	if turnID != nil || afterID != nil || causalSeq != nil || causalEpoch == nil || *causalEpoch != 0 {
		t.Fatalf("old writer row anchors = %v %v %v; epoch=%v, want NULL anchors and epoch 0", turnID, afterID, causalSeq, causalEpoch)
	}

	// Re-running the migration SQL is idempotent and leaves legacy anchors untouched.
	applyMigrationSQL(t, d)
	applyMigrationSQL(t, d)
	if err := d.pool.QueryRow(ctx, `SELECT turn_id, after_item_id, causal_seq, causal_epoch FROM assistant_feed WHERE id='old-row'`).
		Scan(&turnID, &afterID, &causalSeq, &causalEpoch); err != nil {
		t.Fatal(err)
	}
	if turnID != nil || afterID != nil || causalSeq != nil || causalEpoch == nil || *causalEpoch != 0 {
		t.Fatalf("idempotent migration changed legacy row: %v %v %v %v", turnID, afterID, causalSeq, causalEpoch)
	}
	// New manager rows still allocate from the state table after the re-run.
	if err := d.AppendFeed(ctx, FeedRow{ID: "new-row", Conversation: "conv-fresh", At: time.Now().UTC(), Kind: "notice"}); err != nil {
		t.Fatal(err)
	}
	if err := d.pool.QueryRow(ctx, `SELECT causal_seq, causal_epoch FROM assistant_feed WHERE id='new-row'`).Scan(&causalSeq, &causalEpoch); err != nil {
		t.Fatal(err)
	}
	if causalSeq == nil || *causalSeq != 1 || causalEpoch == nil || *causalEpoch != 1 {
		t.Fatalf("new row causal = %v %v, want 1 1", causalSeq, causalEpoch)
	}
}

func TestFeedCausalMigrationUpgradeBackfillAndLegacyReads(t *testing.T) {
	ctx := context.Background()
	url := freshDatabase(t)
	ourVersion, err := migrationVersion(feedCausalMigration)
	if err != nil {
		t.Fatal(err)
	}
	pre := buildOf(t, func(v int64) bool { return v < ourVersion }, nil)
	older, err := Attach(ctx, url, ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	if err := older.migrateFrom(ctx, pre); err != nil {
		older.Close()
		t.Fatal(err)
	}
	// Pre-causal rows: one notice whose body names an owner item (the migration must NOT
	// promote body text into an anchor) and one plain row.
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if _, err := older.pool.Exec(ctx, `INSERT INTO assistant_feed (id, conversation, at, kind, ref, body) VALUES
		('legacy-notice', 'conv-upgrade', $1, 'notice', '', '{"owner_item_id":"u1","text":"legacy"}'::jsonb),
		('legacy-receipt', 'conv-upgrade', $2, 'message', 'todo-1', '{"draft":"old"}'::jsonb)`,
		at, at.Add(time.Second)); err != nil {
		older.Close()
		t.Fatal(err)
	}
	older.Close()

	d, err := Open(ctx, url, ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	// Safe backfill: anchors remain NULL, epoch is the pre-causal watermark 0, state seeded
	// at the first unallocated sequence and generation 1.
	for _, id := range []string{"legacy-notice", "legacy-receipt"} {
		var turnID, afterID *string
		var causalSeq *int64
		var causalEpoch int64
		if err := d.pool.QueryRow(ctx, `SELECT turn_id, after_item_id, causal_seq, causal_epoch FROM assistant_feed WHERE id=$1`, id).
			Scan(&turnID, &afterID, &causalSeq, &causalEpoch); err != nil {
			t.Fatal(err)
		}
		if turnID != nil || afterID != nil || causalSeq != nil || causalEpoch != 0 {
			t.Fatalf("legacy row %s: turn=%v after=%v seq=%v epoch=%d; want NULL anchors and epoch 0",
				id, turnID, afterID, causalSeq, causalEpoch)
		}
	}
	var nextSeq, epoch, clearEpoch, clearBeforeSeq int64
	if err := d.pool.QueryRow(ctx, `SELECT next_causal_seq, causal_epoch, clear_epoch, clear_before_seq FROM assistant_feed_causal_state WHERE conversation='conv-upgrade'`).
		Scan(&nextSeq, &epoch, &clearEpoch, &clearBeforeSeq); err != nil {
		t.Fatal(err)
	}
	if nextSeq != 1 || epoch != 1 || clearEpoch != 0 || clearBeforeSeq != 0 {
		t.Fatalf("seeded causal state = next %d epoch %d clear %d/%d, want 1 1 0/0", nextSeq, epoch, clearEpoch, clearBeforeSeq)
	}
	// Reads preserve the legacy zero anchors (no fabrication) and return the two rows.
	rows, err := d.Feed(ctx, "conv-upgrade", time.Time{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("Feed returned %d rows, want 2", len(rows))
	}
	for _, row := range rows {
		if row.TurnID != "" || row.AfterItemID != "" || row.CausalSeq != 0 || row.CausalEpoch != 0 {
			t.Fatalf("legacy row %s gained causal fields: %+v", row.ID, row)
		}
	}
	// New writes continue monotonically at sequence 1, epoch 1.
	if err := d.AppendFeed(ctx, FeedRow{ID: "new-1", Conversation: "conv-upgrade", At: at.Add(2 * time.Second), Kind: "notice",
		TurnID: "u2", AfterItemID: "u2", Body: json.RawMessage(`{"text":"new"}`)}); err != nil {
		t.Fatal(err)
	}
	if err := d.AppendFeed(ctx, FeedRow{ID: "new-2", Conversation: "conv-upgrade", At: at.Add(3 * time.Second), Kind: "notice"}); err != nil {
		t.Fatal(err)
	}
	new1, err := d.FeedItem(ctx, "new-1")
	if err != nil || new1 == nil {
		t.Fatalf("FeedItem new-1: %+v %v", new1, err)
	}
	new2, err := d.FeedItem(ctx, "new-2")
	if err != nil || new2 == nil {
		t.Fatalf("FeedItem new-2: %+v %v", new2, err)
	}
	if new1.CausalSeq != 1 || new1.CausalEpoch != 1 || new1.TurnID != "u2" || new1.AfterItemID != "u2" {
		t.Fatalf("new-1 causal = %+v", new1)
	}
	if new2.CausalSeq != 2 || new2.CausalEpoch != 1 || new2.TurnID != "" || new2.AfterItemID != "" {
		t.Fatalf("new-2 causal = %+v", new2)
	}
	// Upgrade idempotency: re-applying the SQL after new rows preserves both legacy and new rows.
	applyMigrationSQL(t, d)
	legacy, err := d.FeedItem(ctx, "legacy-notice")
	if err != nil || legacy == nil || legacy.CausalSeq != 0 || legacy.CausalEpoch != 0 {
		t.Fatalf("legacy after re-apply = %+v, err=%v", legacy, err)
	}
	after, err := d.FeedItem(ctx, "new-1")
	if err != nil || after == nil || after.CausalSeq != 1 || after.CausalEpoch != 1 {
		t.Fatalf("new row after re-apply = %+v, err=%v", after, err)
	}
}

func TestFeedCausalReadsAndAllocationPaths(t *testing.T) {
	ctx := context.Background()
	d := open(t)
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	allocated := []FeedRow{
		{ID: "feed-a", Conversation: "conv-causal", At: at, Kind: "notice", TurnID: "turn-1", AfterItemID: "u1", Body: json.RawMessage(`{"text":"a"}`)},
		{ID: "feed-b", Conversation: "conv-causal", At: at.Add(time.Second), Kind: "notice", TurnID: "turn-2", AfterItemID: "u2", Body: json.RawMessage(`{"text":"b"}`)},
		{ID: "feed-c", Conversation: "conv-causal", At: at.Add(2 * time.Second), Kind: "message", Ref: "todo-1", Body: json.RawMessage(`{"draft":"pending"}`)},
	}
	for i := range allocated {
		if err := d.AppendFeed(ctx, allocated[i]); err != nil {
			t.Fatal(err)
		}
	}
	all, err := d.Feed(ctx, "conv-causal", time.Time{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 || all[0].CausalSeq != 1 || all[1].CausalSeq != 2 || all[2].CausalSeq != 3 ||
		all[0].CausalEpoch != 1 || all[1].CausalEpoch != 1 || all[2].CausalEpoch != 1 ||
		all[0].TurnID != "turn-1" || all[0].AfterItemID != "u1" || all[0].ID != "feed-a" {
		t.Fatalf("Feed rows = %+v", all)
	}
	fi, err := d.FeedItem(ctx, "feed-b")
	if err != nil || fi == nil || fi.CausalSeq != 2 || fi.AfterItemID != "u2" || fi.CausalEpoch != 1 {
		t.Fatalf("FeedItem = %+v, err=%v", fi, err)
	}
	page, err := d.FeedPage(ctx, "conv-causal", time.Time{}, at.Add(time.Minute), time.Time{}, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != 3 || page[1].CausalSeq != 2 || page[1].AfterItemID != "u2" || page[1].CausalEpoch != 1 {
		t.Fatalf("FeedPage = %+v", page)
	}
	openRows, err := d.FeedOpen(ctx, "conv-causal", time.Time{}, at.Add(time.Minute), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(openRows) != 1 || openRows[0].ID != "feed-c" || openRows[0].CausalSeq != 3 || openRows[0].CausalEpoch != 1 {
		t.Fatalf("FeedOpen = %+v", openRows)
	}
	tail, err := d.FeedTail(ctx, "conv-causal", time.Time{}, at.Add(time.Minute), time.Time{}, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(tail) != 3 || tail[0].CausalSeq != 3 || tail[1].CausalSeq != 2 || tail[1].AfterItemID != "u2" ||
		tail[2].CausalSeq != 1 || tail[2].AfterItemID != "u1" {
		t.Fatalf("FeedTail = %+v", tail)
	}
	units, err := d.FeedPending(ctx, "conv-causal", time.Time{}, at.Add(time.Minute), false, 0, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	foundPending := false
	for _, unit := range units {
		for _, item := range unit.Items {
			if item.ID == "feed-c" {
				foundPending = true
				if item.CausalSeq != 3 || item.CausalEpoch != 1 {
					t.Fatalf("FeedPending item causal = %+v", item)
				}
			}
		}
	}
	if !foundPending {
		t.Fatalf("FeedPending did not return feed-c: %+v", units)
	}
	byRef, err := d.FeedByRef(ctx, "todo-1", []string{"message"}, 10)
	if err == nil {
		t.Fatalf("FeedByRef message should refuse, got %+v", byRef)
	}
	// Explicit direct insertion path (used by supervision notices) allocates and writes the
	// causal anchor back into the caller's row before it is stored.
	var direct FeedRow
	err = pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		direct = FeedRow{ID: "feed-direct", Conversation: "conv-causal", At: at.Add(3 * time.Second), Kind: "notice"}
		return insertFeedCausal(ctx, tx, &direct)
	})
	if err != nil {
		t.Fatal(err)
	}
	if direct.CausalSeq != 4 || direct.CausalEpoch != 1 {
		t.Fatalf("insertFeedCausal writeback = %+v, want seq 4 epoch 1", direct)
	}
	stored, err := d.FeedItem(ctx, "feed-direct")
	if err != nil || stored == nil || stored.CausalSeq != 4 || stored.CausalEpoch != 1 {
		t.Fatalf("stored direct = %+v, err=%v", stored, err)
	}
	// NextFeedCausal allocates the superseding sequence atomically.
	next, epoch, err := d.NextFeedCausal(ctx, "conv-causal")
	if err != nil || next != 5 || epoch != 1 {
		t.Fatalf("NextFeedCausal = %d %d err=%v, want 5 1", next, epoch, err)
	}
	// A rewrite advances the epoch and raises the next sequence floor; the next write gets both.
	err = pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		return advanceFeedCausalRewriteTx(ctx, tx, "conv-causal", 20)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.AppendFeed(ctx, FeedRow{ID: "feed-rewritten", Conversation: "conv-causal", At: at.Add(4 * time.Second), Kind: "notice"}); err != nil {
		t.Fatal(err)
	}
	rewritten, err := d.FeedItem(ctx, "feed-rewritten")
	if err != nil || rewritten == nil || rewritten.CausalSeq != 20 || rewritten.CausalEpoch != 2 {
		t.Fatalf("rewritten row = %+v, err=%v, want seq 20 epoch 2", rewritten, err)
	}
	// Historical branch commit bumps the conversation epoch in the commit transaction.
	if _, err := d.CreatePendingBranch(ctx, ConversationBranchSnapshot{
		ID: "br_causal", GroupID: "bg_causal", MachineID: "m1", SessionID: "conv-causal",
		AnchorItemID: "u1", ReplacedItemID: "u2", Kind: "rewind", SourceHistory: "h1",
		Items:     []proto.Item{{ID: "u2", Seq: 2, Role: "user", Kind: "text"}},
		CreatedAt: at,
	}); err != nil {
		t.Fatalf("CreatePendingBranch: %v", err)
	}
	if _, err := d.CommitBranch(ctx, "br_causal"); err != nil {
		t.Fatalf("CommitBranch: %v", err)
	}
	if err := d.AppendFeed(ctx, FeedRow{ID: "feed-after-branch", Conversation: "conv-causal", At: at.Add(5 * time.Second), Kind: "notice"}); err != nil {
		t.Fatal(err)
	}
	afterBranch, err := d.FeedItem(ctx, "feed-after-branch")
	if err != nil || afterBranch == nil || afterBranch.CausalEpoch <= rewritten.CausalEpoch || afterBranch.CausalSeq <= rewritten.CausalSeq {
		t.Fatalf("row after branch commit = %+v, err=%v (epoch should advance, seq stay monotonic)", afterBranch, err)
	}
}

func TestFeedCausalClearCommitAdvancesFloorAndEpoch(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()
	op := prepareLogicalSwitch(t, d)
	const machine, session = "root-machine", "root-chat"
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	if err := d.AppendFeed(ctx, FeedRow{ID: "pre-clear", Conversation: session, At: at, Kind: "notice",
		Body: json.RawMessage(`{"text":"before"}`)}); err != nil {
		t.Fatal(err)
	}
	pre, err := d.FeedItem(ctx, "pre-clear")
	if err != nil || pre == nil || pre.CausalSeq != 1 || pre.CausalEpoch != 1 {
		t.Fatalf("pre-clear row = %+v, err=%v", pre, err)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE conversation_switches SET request=convert_to('{"direction_clear":{}}','UTF8')
		WHERE logical_machine=$1 AND logical_session=$2 AND operation_id=$3`, machine, session, op.OperationID); err != nil {
		t.Fatal(err)
	}
	if err := d.ActivateClearedConversationSegment(ctx, machine, session, op.OperationID, 1, 100); err != nil {
		t.Fatalf("ActivateClearedConversationSegment: %v", err)
	}
	conv, err := d.LogicalConversation(ctx, machine, session)
	if err != nil || conv == nil || conv.ClearFloorSeq == nil || *conv.ClearFloorSeq != 100 {
		t.Fatalf("clear floor = %+v, err=%v", conv, err)
	}
	clearEpoch, clearBeforeSeq, err := d.FeedClearFence(ctx, session)
	if err != nil || clearEpoch != pre.CausalEpoch+1 || clearBeforeSeq != pre.CausalSeq {
		t.Fatalf("clear fence = epoch %d beforeSeq %d err=%v, want epoch %d beforeSeq %d",
			clearEpoch, clearBeforeSeq, err, pre.CausalEpoch+1, pre.CausalSeq)
	}
	if err := d.AppendFeed(ctx, FeedRow{ID: "post-clear", Conversation: session, At: at.Add(time.Minute), Kind: "notice",
		Body: json.RawMessage(`{"text":"after"}`)}); err != nil {
		t.Fatal(err)
	}
	post, err := d.FeedItem(ctx, "post-clear")
	if err != nil || post == nil {
		t.Fatalf("post-clear row = %+v, err=%v", post, err)
	}
	// Feed causal_seq is an independent per-conversation counter: a transcript clear
	// boundary must not force a feed sequence floor, only a strictly higher epoch and seq
	// above the recorded pre-clear feed maximum.
	if post.CausalSeq <= clearBeforeSeq || post.CausalSeq != pre.CausalSeq+1 || post.CausalEpoch != clearEpoch {
		t.Fatalf("post-clear row = %+v, want seq %d epoch %d (transcript floor %d)",
			post, pre.CausalSeq+1, clearEpoch, *conv.ClearFloorSeq)
	}
}

func TestFeedAllUncappedAndCausalAnchorNormalization(t *testing.T) {
	ctx := context.Background()
	d := open(t)
	at := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	const total = 550
	for i := 0; i < total; i++ {
		if err := d.AppendFeed(ctx, FeedRow{ID: "page-" + string(rune('a'+i%26)) + "-" + itoaTest(i), Conversation: "conv-all",
			At: at.Add(time.Duration(i) * time.Second), Kind: "notice"}); err != nil {
			t.Fatal(err)
		}
	}
	capped, err := d.Feed(ctx, "conv-all", time.Time{}, 500)
	if err != nil || len(capped) != 500 {
		t.Fatalf("Feed capped = %d rows err=%v, want 500", len(capped), err)
	}
	all, err := d.FeedAll(ctx, "conv-all")
	if err != nil || len(all) != total {
		t.Fatalf("FeedAll = %d rows err=%v, want %d", len(all), err, total)
	}
	if all[total-1].CausalSeq != total {
		t.Fatalf("FeedAll tail causal seq = %d, want %d", all[total-1].CausalSeq, total)
	}
	if fence, before, err := d.FeedClearFence(ctx, "conv-all"); err != nil || fence != 0 || before != 0 {
		t.Fatalf("uncleared fence = %d/%d err=%v, want 0/0", fence, before, err)
	}

	// UTF-8 boundary: 200 copies of U+4E2D (600 bytes) must truncate on a rune boundary to
	// at most 512 bytes, and invalid UTF-8 must be cleaned rather than stored broken.
	long := strings.Repeat("\u4e2d", 200)
	row := FeedRow{ID: "utf8-row", Conversation: "conv-all", At: at.Add(time.Hour), Kind: "notice",
		TurnID: "  " + long + "\xff", AfterItemID: long + "\xff", Body: json.RawMessage(`{"text":"ok"}`)}
	if err := d.AppendFeed(ctx, row); err != nil {
		t.Fatal(err)
	}
	stored, err := d.FeedItem(ctx, "utf8-row")
	if err != nil || stored == nil {
		t.Fatalf("FeedItem utf8-row = %+v err=%v", stored, err)
	}
	for name, got := range map[string]string{"turn_id": stored.TurnID, "after_item_id": stored.AfterItemID} {
		if len(got) == 0 || len(got) > 512 || len(got)%3 != 0 || !strings.HasPrefix(got, "\u4e2d") {
			t.Fatalf("%s normalized = len %d prefix %q, want rune-aligned <=512 bytes", name, len(got), got[:min(len(got), 9)])
		}
	}
	for _, r := range stored.TurnID + stored.AfterItemID {
		if r < 0x20 || r == utf8.RuneError {
			t.Fatalf("normalized anchor contains invalid rune %q", r)
		}
	}
	// A direct view feed insertion writes the allocated causal anchor back to the caller.
	viewAt := at.Add(2 * time.Hour)
	viewFeed := FeedRow{ID: "view-feed", Conversation: "conv-all", At: viewAt, Kind: "view", Ref: "view-card"}
	if err := d.CreateAssistantViewWithFeed(ctx, AssistantViewRow{ID: "view-card", Conversation: "conv-all", MachineID: "mac",
		View: json.RawMessage(`{"sections":[]}`), Version: 1, CreatedAt: viewAt, UpdatedAt: viewAt}, &viewFeed); err != nil {
		t.Fatal(err)
	}
	if viewFeed.CausalSeq <= 0 || viewFeed.CausalEpoch <= 0 {
		t.Fatalf("CreateAssistantViewWithFeed writeback = %+v, want nonzero causal fields", viewFeed)
	}
	storedView, err := d.FeedItem(ctx, "view-feed")
	if err != nil || storedView == nil || storedView.CausalSeq != viewFeed.CausalSeq || storedView.CausalEpoch != viewFeed.CausalEpoch {
		t.Fatalf("stored view feed = %+v err=%v, writeback %+v", storedView, err, viewFeed)
	}
}

func itoaTest(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}
