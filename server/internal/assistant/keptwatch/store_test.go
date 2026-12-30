package keptwatch

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type testItem struct {
	ID           int64     `json:"-"`
	From         string    `json:"from,omitempty"`
	Tool         string    `json:"tool,omitempty"`
	OnceID       string    `json:"once_id,omitempty"`
	Text         string    `json:"text,omitempty"`
	QueuedAt     time.Time `json:"queued_at,omitzero"`
	DeferredWake bool      `json:"deferred_wake,omitempty"`
	LookBy       time.Time `json:"look_by,omitzero"`
	LookByTold   bool      `json:"look_by_told,omitempty"`
}

type testSend struct {
	At    time.Time  `json:"at"`
	Text  string     `json:"text,omitempty"`
	Items []testItem `json:"items,omitempty"`
}

// memLaterStore implements LaterStore in memory with exact per-operation write telemetry.
type memLaterStore struct {
	mu     sync.Mutex
	nextID int64
	items  map[int64]db.RelayLaterRow
	sends  map[string]db.RelayLaterSendRow

	failLoad   error
	failAppend error
	failSend   error
	failSettle error
	failUpdate error
	failDelete error

	appendCalls int
	sendCalls   int
	settleCalls int
	updateCalls int
	deleteCalls int

	lastWriteBytes  int
	totalWriteBytes int
	lastTouchedConv []string
}

func newMemLaterStore() *memLaterStore {
	return &memLaterStore{
		items: map[int64]db.RelayLaterRow{},
		sends: map[string]db.RelayLaterSendRow{},
	}
}

func (m *memLaterStore) LoadRelayLater(context.Context) ([]db.RelayLaterRow, []db.RelayLaterSendRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failLoad != nil {
		return nil, nil, m.failLoad
	}
	items := make([]db.RelayLaterRow, 0, len(m.items))
	for _, r := range m.items {
		r.Payload = slices.Clone(r.Payload)
		items = append(items, r)
	}
	slices.SortFunc(items, func(a, b db.RelayLaterRow) int {
		if a.ConversationID != b.ConversationID {
			return strings.Compare(a.ConversationID, b.ConversationID)
		}
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	sends := make([]db.RelayLaterSendRow, 0, len(m.sends))
	for _, r := range m.sends {
		r.Payload = slices.Clone(r.Payload)
		sends = append(sends, r)
	}
	slices.SortFunc(sends, func(a, b db.RelayLaterSendRow) int {
		return strings.Compare(a.CarryKey, b.CarryKey)
	})
	return items, sends, nil
}

func (m *memLaterStore) AppendRelayLater(_ context.Context, row db.RelayLaterRow, evictIDs []int64) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failAppend != nil {
		return 0, m.failAppend
	}
	for _, id := range evictIDs {
		if cur, ok := m.items[id]; ok && cur.ConversationID == row.ConversationID {
			delete(m.items, id)
		}
	}
	m.nextID++
	row.ID = m.nextID
	row.Payload = slices.Clone(row.Payload)
	m.items[row.ID] = row
	m.appendCalls++
	m.lastWriteBytes = len(row.Payload)
	m.totalWriteBytes += len(row.Payload)
	m.lastTouchedConv = []string{row.ConversationID}
	return row.ID, nil
}

func (m *memLaterStore) PutRelayLaterSend(_ context.Context, row db.RelayLaterSendRow) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failSend != nil {
		return m.failSend
	}
	row.Payload = slices.Clone(row.Payload)
	m.sends[row.CarryKey] = row
	m.sendCalls++
	m.lastWriteBytes = len(row.Payload)
	m.totalWriteBytes += len(row.Payload)
	m.lastTouchedConv = []string{row.ConversationID}
	return nil
}

func (m *memLaterStore) SettleRelayLater(_ context.Context, conversationID string, deleteItemIDs []int64, dropCarryKey string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failSettle != nil {
		return m.failSettle
	}
	for _, id := range deleteItemIDs {
		if cur, ok := m.items[id]; ok && cur.ConversationID == conversationID {
			delete(m.items, id)
		}
	}
	if dropCarryKey != "" {
		delete(m.sends, dropCarryKey)
	}
	m.settleCalls++
	m.lastWriteBytes = 0
	m.lastTouchedConv = []string{conversationID}
	return nil
}

func (m *memLaterStore) UpdateRelayLaterItems(_ context.Context, updates []db.RelayLaterRow) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failUpdate != nil {
		return m.failUpdate
	}
	bytes := 0
	var convs []string
	for _, u := range updates {
		if cur, ok := m.items[u.ID]; ok && cur.ConversationID == u.ConversationID {
			cur.DeferredWake = u.DeferredWake
			cur.LookBy = u.LookBy
			cur.LookByTold = u.LookByTold
			cur.Payload = slices.Clone(u.Payload)
			m.items[u.ID] = cur
			bytes += len(u.Payload)
			convs = append(convs, u.ConversationID)
		}
	}
	m.updateCalls++
	m.lastWriteBytes = bytes
	m.totalWriteBytes += bytes
	m.lastTouchedConv = convs
	return nil
}

func (m *memLaterStore) DeleteRelayLaterItems(_ context.Context, deleteItemIDs []int64, dropCarryKeys []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failDelete != nil {
		return m.failDelete
	}
	for _, id := range deleteItemIDs {
		delete(m.items, id)
	}
	for _, key := range dropCarryKeys {
		delete(m.sends, key)
	}
	m.deleteCalls++
	return nil
}

func decodeTestItem(r db.RelayLaterRow) (testItem, error) {
	var m testItem
	if err := json.Unmarshal(r.Payload, &m); err != nil {
		return testItem{}, err
	}
	m.ID, m.DeferredWake, m.LookBy, m.LookByTold = r.ID, r.DeferredWake, r.LookBy, r.LookByTold
	return m, nil
}

func encodeTestItem(conv string, m testItem) (db.RelayLaterRow, error) {
	return EncodeLaterRow(m.ID, conv, m.Tool, m.OnceID, m.DeferredWake, m.QueuedAt, m.LookBy, m.LookByTold, m)
}

func TestLoad(t *testing.T) {
	ctx, now := context.Background(), time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	ms := newMemLaterStore()
	load := func() (map[string][]testItem, map[string]testSend, bool) {
		return Load[testItem, testSend](ctx, ms, decodeTestItem, t.Logf)
	}
	if later, sends, ok := load(); !ok || later != nil || sends != nil {
		t.Fatalf("empty tables: %v, %v, %v", later, sends, ok)
	}
	for _, text := range []string{"first", "second"} {
		row, err := encodeTestItem("conv1", testItem{From: "lead", Text: text, QueuedAt: now, DeferredWake: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ms.AppendRelayLater(ctx, row, nil); err != nil {
			t.Fatal(err)
		}
	}
	key := CarryKey("conv1", OwnerOnce("msg-99"))
	row, err := EncodeSendWithTTL(key, testSend{At: now, Text: "carry"}, now, 24*time.Hour, 7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := ms.PutRelayLaterSend(ctx, row); err != nil {
		t.Fatal(err)
	}
	later, sends, ok := load()
	if q := later["conv1"]; !ok || len(q) != 2 || q[0].Text != "first" || q[1].Text != "second" || q[0].ID <= 0 || !q[1].DeferredWake || sends[key].Text != "carry" {
		t.Fatalf("%+v, %+v, %v", later, sends, ok)
	}
	for id, item := range ms.items {
		item.Payload = []byte("{")
		ms.items[id] = item
	}
	if _, _, ok := load(); ok {
		t.Fatal("a row nobody can read is no reason to go on without it")
	}
}

func TestApplyQuotaExternalSubQuotaIsolationAndOverflow(t *testing.T) {
	isExt := func(m testItem) bool { return m.Tool == "external_quiet_note" }
	idOf := func(m testItem) int64 { return m.ID }

	var q []testItem
	// Seed 10 internal items (IDs 1..10) and 10 external items (IDs 11..20).
	for i := 1; i <= 10; i++ {
		q = append(q, testItem{ID: int64(i), Tool: "conversation_send", Text: fmt.Sprintf("int-%d", i)})
	}
	for i := 11; i <= 20; i++ {
		q = append(q, testItem{ID: int64(i), Tool: "external_quiet_note", Text: fmt.Sprintf("ext-%d", i)})
	}

	// Appending an 11th external item evicts only the oldest external item (ID 11), never an internal item.
	next, evicted, full := ApplyQuota(q, testItem{Tool: "external_quiet_note", Text: "ext-21"}, 20, 10, isExt, idOf, nil)
	if full || len(next) != 20 || !slices.Equal(evicted, []int64{11}) {
		t.Fatalf("external sub-quota eviction: full=%v len=%d evicted=%v", full, len(next), evicted)
	}

	// Appending an internal item when full evicts the oldest external item (ID 12) before FIFO.
	overflowed := 0
	next2, evicted2, full2 := ApplyQuota(next, testItem{Tool: "conversation_send", Text: "int-11"}, 20, 10, isExt, idOf, func(testItem) {
		overflowed++
	})
	if full2 || len(next2) != 20 || !slices.Equal(evicted2, []int64{12}) || overflowed != 0 {
		t.Fatalf("internal eviction should evict external before FIFO: full=%v len=%d evicted=%v overflow=%d",
			full2, len(next2), evicted2, overflowed)
	}

	// When all 20 slots are internal, an external append returns full=true without evicting any internal item.
	allInternal := make([]testItem, 20)
	for i := range 20 {
		allInternal[i] = testItem{ID: int64(i + 1), Tool: "conversation_send", Text: fmt.Sprintf("int-%d", i+1)}
	}
	_, evicted3, full3 := ApplyQuota(allInternal, testItem{Tool: "external_quiet_note", Text: "blocked"}, 20, 10, isExt, idOf, nil)
	if !full3 || len(evicted3) != 0 {
		t.Fatalf("external append on full internal queue: full=%v evicted=%v", full3, evicted3)
	}

	// Appending an internal item to a full internal queue evicts FIFO oldest (ID 1) and fires onOverflow.
	var dropped []int64
	next4, evicted4, full4 := ApplyQuota(allInternal, testItem{Tool: "conversation_send", Text: "int-21"}, 20, 10, isExt, idOf, func(m testItem) {
		dropped = append(dropped, m.ID)
	})
	if full4 || len(next4) != 20 || !slices.Equal(evicted4, []int64{1}) || !slices.Equal(dropped, []int64{1}) {
		t.Fatalf("internal FIFO overflow: full=%v len=%d evicted=%v dropped=%v", full4, len(next4), evicted4, dropped)
	}
}

func TestPruneTTLAndPerConversationIsolation(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	later := map[string][]testItem{
		"conv1": {
			{ID: 1, QueuedAt: now.Add(-8 * 24 * time.Hour), Text: "expired-conv1"},
			{ID: 2, QueuedAt: now.Add(-time.Hour), Text: "fresh-conv1"},
		},
		"conv2": {
			{ID: 3, QueuedAt: now.Add(-8 * 24 * time.Hour), Text: "expired-conv2"},
		},
	}
	// Pruning conv1 only must not touch conv2.
	ids, noted := PruneConv(later, "conv1", now, 7*24*time.Hour,
		func(m testItem) time.Time { return m.QueuedAt },
		func(m testItem) int64 { return m.ID },
		func(testItem) bool { return true })
	if !slices.Equal(ids, []int64{1}) || !noted {
		t.Fatalf("PruneConv(conv1): ids=%v noted=%v", ids, noted)
	}
	if len(later["conv1"]) != 1 || len(later["conv2"]) != 1 {
		t.Fatalf("PruneConv touched unrelated conversation: %+v", later)
	}

	ownerStale := CarryKey("conv1", OwnerOnce("stale"))
	ownerFresh := CarryKey("conv1", OwnerOnce("fresh"))
	managerOld := CarryKey("conv1", "mgr-old")
	sends := map[string]testSend{
		ownerStale: {At: now.Add(-25 * time.Hour)},
		ownerFresh: {At: now.Add(-23 * time.Hour)},
		managerOld: {At: now.Add(-25 * time.Hour)},
	}
	allIDs, allKeys, _ := PruneAll(later, sends, now, 7*24*time.Hour, 24*time.Hour, 7*24*time.Hour,
		func(m testItem) time.Time { return m.QueuedAt },
		func(m testItem) int64 { return m.ID },
		func(s testSend) time.Time { return s.At },
		nil)
	if !slices.Equal(allIDs, []int64{3}) || !slices.Equal(allKeys, []string{ownerStale}) {
		t.Fatalf("PruneAll: ids=%v keys=%v", allIDs, allKeys)
	}
	if _, ok := sends[ownerFresh]; !ok {
		t.Fatal("fresh owner carry expired early")
	}
	if _, ok := sends[managerOld]; !ok {
		t.Fatal("manager once_id carry expired before 7d")
	}
}

func TestMemLaterStoreConcurrentRaceAndIsolation(t *testing.T) {
	ctx := context.Background()
	ms := newMemLaterStore()
	now := time.Now().UTC()

	const workers = 16
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			conv := fmt.Sprintf("conv-%d", idx)
			carryKey := CarryKey(conv, OwnerOnce(fmt.Sprintf("msg-%d", idx)))
			for j := range 20 {
				row, err := EncodeLaterRow(0, conv, "external_quiet_note", fmt.Sprintf("k-%d-%d", idx, j),
					false, now, time.Time{}, false, testItem{Text: "note"})
				if err != nil {
					t.Errorf("encode later: %v", err)
					return
				}
				id, err := ms.AppendRelayLater(ctx, row, nil)
				if err != nil {
					t.Errorf("append: %v", err)
					return
				}
				srow, err := EncodeSendWithTTL(carryKey, testSend{At: now, Text: "carry"}, now, 24*time.Hour, 7*24*time.Hour)
				if err != nil {
					t.Errorf("encode send: %v", err)
					return
				}
				if err := ms.PutRelayLaterSend(ctx, srow); err != nil {
					t.Errorf("put send: %v", err)
					return
				}
				if err := ms.SettleRelayLater(ctx, conv, []int64{id}, carryKey); err != nil {
					t.Errorf("settle: %v", err)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	items, sends, err := ms.LoadRelayLater(ctx)
	if err != nil {
		t.Fatalf("LoadRelayLater: %v", err)
	}
	if len(items) != 0 || len(sends) != 0 {
		t.Fatalf("expected all settled items/sends cleared, got items=%d sends=%d", len(items), len(sends))
	}
}
