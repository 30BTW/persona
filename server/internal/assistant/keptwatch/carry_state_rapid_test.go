package keptwatch

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func sameTestKept(a, b testItem) bool {
	if a.ID > 0 && b.ID > 0 {
		return a.ID == b.ID
	}
	return a.From == b.From &&
		a.Tool == b.Tool &&
		a.OnceID == b.OnceID &&
		a.Text == b.Text &&
		a.DeferredWake == b.DeferredWake &&
		a.QueuedAt.UTC().Equal(b.QueuedAt.UTC()) &&
		SameLookBy(a.LookBy, b.LookBy)
}

func testItemID(m testItem) int64 { return m.ID }

func testItemWakeSender(m testItem) string {
	if m.DeferredWake {
		return m.From
	}
	return ""
}

func TestSameLookByMicrosecondPrecision(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		baseSec := rapid.Int64Range(1_700_000_000, 1_900_000_000).Draw(t, "baseSec")
		usec := rapid.Int64Range(0, 999_999).Draw(t, "usec")
		nsec := rapid.Int64Range(0, 999).Draw(t, "nsec")
		orig := time.Unix(baseSec, usec*1000+nsec).UTC()
		truncated := orig.Truncate(time.Microsecond)
		rounded := orig.Round(time.Microsecond)

		if !SameLookBy(orig, truncated) || !SameLookBy(truncated, orig) {
			t.Fatalf("SameLookBy missed truncated timestamp: orig=%v truncated=%v", orig, truncated)
		}
		if !SameLookBy(orig, rounded) || !SameLookBy(rounded, orig) {
			t.Fatalf("SameLookBy missed rounded timestamp: orig=%v rounded=%v", orig, rounded)
		}
		distinct := orig.Add(time.Microsecond)
		if SameLookBy(orig, distinct) || SameLookBy(distinct, orig) {
			t.Fatalf("SameLookBy conflated timestamps 1us apart: %v vs %v", orig, distinct)
		}
		if SameLookBy(orig, time.Time{}) || SameLookBy(time.Time{}, orig) {
			t.Fatalf("SameLookBy matched non-zero with zero: %v", orig)
		}
		if !SameLookBy(time.Time{}, time.Time{}) {
			t.Fatal("SameLookBy rejected two zero timestamps")
		}
	})
}

func TestPendingCarryAndSettleQueueMultiset(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 123_456_789, time.UTC)
	first := testItem{ID: 1, From: "lead", Tool: "conversation_send", Text: "same", QueuedAt: now, LookBy: now.Add(LookBy).Truncate(time.Microsecond)}
	second := testItem{ID: 2, From: "lead", Tool: "conversation_send", Text: "same", QueuedAt: now, LookBy: now.Add(LookBy).Truncate(time.Microsecond)}
	carried := testItem{From: "lead", Tool: "conversation_send", Text: "same", QueuedAt: now, LookBy: now.Add(LookBy)}

	pending := PendingCarry([]testItem{first, second}, []testItem{carried}, sameTestKept)
	if len(pending) != 1 {
		t.Fatalf("PendingCarry len = %d, want 1", len(pending))
	}
	rest, taken, deleteIDs, _, changed := SettleQueue([]testItem{first, second}, pending, sameTestKept, testItemID, testItemWakeSender)
	if !changed || len(taken) != 1 || len(rest) != 1 || rest[0].ID != 2 || !slices.Equal(deleteIDs, []int64{1}) {
		t.Fatalf("SettleQueue multiset mismatch: changed=%v taken=%+v rest=%+v deleteIDs=%v", changed, taken, rest, deleteIDs)
	}
}

func TestOverlappingCarriesPreserveIdenticalLaterArrivalByRowID(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 123_456_789, time.UTC)
	item1 := testItem{ID: 1, From: "sender-1", Tool: "conversation_send", Text: "quiet-1", QueuedAt: now}
	item2 := testItem{ID: 2, From: "sender-1", Tool: "conversation_send", Text: "quiet-1", QueuedAt: now}

	// Both relay-1 and relay-2 freeze item1 before item2 arrives with the same payload/timestamp.
	raw1, err := json.Marshal(testCarrySend{At: now, Text: "carry-1", Items: []testItem{item1}, ItemIDs: CollectLaterIDs([]testItem{item1}, testItemID)})
	if err != nil {
		t.Fatal(err)
	}
	raw2, err := json.Marshal(testCarrySend{At: now, Text: "carry-2", Items: []testItem{item1}, ItemIDs: CollectLaterIDs([]testItem{item1}, testItemID)})
	if err != nil {
		t.Fatal(err)
	}
	var carry1, carry2 testCarrySend
	if err := json.Unmarshal(raw1, &carry1); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw2, &carry2); err != nil {
		t.Fatal(err)
	}

	// Settling relay-1 removes item1 and keeps item2; settling relay-2 must not touch item2.
	later := []testItem{item1, item2}
	rest, _, del1, _, changed1 := SettleQueue(later, PendingCarry(later, carry1.Items, sameTestKept), sameTestKept, testItemID, testItemWakeSender)
	if !changed1 || len(rest) != 1 || rest[0].ID != 2 || !slices.Equal(del1, []int64{1}) {
		t.Fatalf("relay-1 settle: changed=%v rest=%+v del=%v", changed1, rest, del1)
	}
	rest2, _, del2, _, changed2 := SettleQueue(rest, PendingCarry(rest, carry2.Items, sameTestKept), sameTestKept, testItemID, testItemWakeSender)
	if changed2 || len(rest2) != 1 || rest2[0].ID != 2 || len(del2) != 0 {
		t.Fatalf("relay-2 settle disturbed newer identical item2: changed=%v rest=%+v del=%v", changed2, rest2, del2)
	}
}

type testCarrySend struct {
	At      time.Time  `json:"at"`
	Text    string     `json:"text,omitempty"`
	Items   []testItem `json:"items,omitempty"`
	ItemIDs []int64    `json:"item_ids,omitempty"`
}

func (c *testCarrySend) UnmarshalJSON(data []byte) error {
	type alias testCarrySend
	var raw alias
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	raw.Items = BindLaterIDs(raw.Items, raw.ItemIDs, func(m *testItem, id int64) { m.ID = id })
	*c = testCarrySend(raw)
	return nil
}

type relayCarryModel struct {
	store *memLaterStore
	later map[string][]testItem
	sends map[string]testCarrySend
	track CarryTrack

	now       time.Time
	seq       int
	onceSeq   int
	delivered map[int64]int            // item ID -> delivery count into transcript
	inFlight  map[string]inFlightRelay // carryKey -> active relay
	settled   map[int64]bool           // item IDs confirmed delivered via relayDelivered
	evicted   map[int64]bool           // item IDs evicted by quota
	allItems  map[int64]string         // item ID -> conversation
}

type inFlightRelay struct {
	conv     string
	onceID   string
	items    []testItem
	itemIDs  []int64
	written  bool
	callDone bool
}

func newRelayCarryModel() *relayCarryModel {
	return &relayCarryModel{
		store:     newMemLaterStore(),
		later:     map[string][]testItem{},
		sends:     map[string]testCarrySend{},
		now:       time.Date(2026, 12, 25, 10, 0, 0, 123_456_789, time.UTC),
		delivered: map[int64]int{},
		inFlight:  map[string]inFlightRelay{},
		settled:   map[int64]bool{},
		evicted:   map[int64]bool{},
		allItems:  map[int64]string{},
	}
}

var carryConvs = []string{"conv-a", "conv-b"}

func (m *relayCarryModel) EnqueueQuiet(t *rapid.T) {
	conv := rapid.SampledFrom(carryConvs).Draw(t, "conv")
	kind := rapid.IntRange(0, 3).Draw(t, "kind")
	m.seq++
	// Reuse timestamp occasionally to stress multiset settlement of identical payloads.
	reuseTime := kind == 3 && len(m.later[conv]) > 0
	if !reuseTime {
		m.now = m.now.Add(137 * time.Nanosecond)
	}
	item := testItem{
		From:     "sender-1",
		Tool:     "conversation_send",
		Text:     fmt.Sprintf("quiet-%d", m.seq),
		QueuedAt: m.now,
	}
	switch kind {
	case 1:
		item.DeferredWake = true
		item.LookBy = LookByFor(item.QueuedAt, time.Time{})
	case 2:
		item.Tool = "external_quiet_note"
		item.OnceID = fmt.Sprintf("ext-%d", m.seq)
	case 3:
		if len(m.later[conv]) > 0 {
			dup := m.later[conv][len(m.later[conv])-1]
			item = dup
			item.ID = 0
		}
	}
	isExt := func(x testItem) bool { return x.Tool == "external_quiet_note" }
	next, evictIDs, full := ApplyQuota(m.later[conv], item, 6, 3, isExt, testItemID, nil)
	if full {
		return
	}
	row, err := encodeTestItem(conv, item)
	if err != nil {
		t.Fatalf("encodeTestItem: %v", err)
	}
	// Simulate PostgreSQL TIMESTAMPTZ microsecond precision on stored LookBy.
	if !row.LookBy.IsZero() {
		row.LookBy = row.LookBy.Truncate(time.Microsecond)
	}
	id, err := m.store.AppendRelayLater(context.Background(), row, evictIDs)
	if err != nil {
		t.Fatalf("AppendRelayLater: %v", err)
	}
	for _, eid := range evictIDs {
		m.evicted[eid] = true
	}
	next[len(next)-1].ID = id
	m.later[conv] = next
	m.allItems[id] = conv
}

func (m *relayCarryModel) StartCarry(t *rapid.T) {
	conv := rapid.SampledFrom(carryConvs).Draw(t, "conv")
	m.onceSeq++
	onceID := fmt.Sprintf("relay-%d", m.onceSeq)
	key := CarryKey(conv, onceID)
	m.now = m.now.Add(time.Millisecond)
	carry := testCarrySend{
		At:      m.now,
		Text:    fmt.Sprintf("carry-%d", m.onceSeq),
		Items:   slices.Clone(m.later[conv]),
		ItemIDs: CollectLaterIDs(m.later[conv], testItemID),
	}
	if err := PersistSend(context.Background(), m.store, &m.sends, key, carry, carry.At, 24*time.Hour, 7*24*time.Hour, nil, nil); err != nil {
		t.Fatalf("PersistSend: %v", err)
	}
	ids := make([]int64, 0, len(carry.Items))
	for _, it := range carry.Items {
		if m.settled[it.ID] {
			t.Fatalf("already-settled quiet item %d was carried again by %s", it.ID, onceID)
		}
		ids = append(ids, it.ID)
	}
	m.inFlight[key] = inFlightRelay{conv: conv, onceID: onceID, items: carry.Items, itemIDs: ids}
}

func (m *relayCarryModel) RetryCarry(t *rapid.T) {
	keys := slices.Sorted(maps.Keys(m.inFlight))
	if len(keys) == 0 {
		t.Skip("no in-flight relay")
	}
	key := rapid.SampledFrom(keys).Draw(t, "key")
	rel := m.inFlight[key]
	// Reusing the same once_id must return the frozen reservation without absorbing newer Later items.
	carry, ok := m.sends[key]
	if !ok {
		t.Fatalf("missing LaterSends reservation for unconfirmed relay %s", key)
	}
	if len(carry.Items) != len(rel.items) {
		t.Fatalf("frozen carry item count changed on retry: got %d want %d", len(carry.Items), len(rel.items))
	}
	for i := range carry.Items {
		if !sameTestKept(carry.Items[i], rel.items[i]) {
			t.Fatalf("frozen carry item %d mutated on retry: got %+v want %+v", i, carry.Items[i], rel.items[i])
		}
	}
}

func (m *relayCarryModel) CallSucceed(t *rapid.T) {
	var eligible []string
	for _, key := range slices.Sorted(maps.Keys(m.inFlight)) {
		if !m.inFlight[key].callDone {
			eligible = append(eligible, key)
		}
	}
	if len(eligible) == 0 {
		t.Skip("no pending RPC")
	}
	key := rapid.SampledFrom(eligible).Draw(t, "key")
	rel := m.inFlight[key]
	rel.callDone = true
	rel.written = true
	for _, id := range rel.itemIDs {
		m.delivered[id]++
	}
	// Mirrors Service.call laterTaken(true): settle Later items, mark CarryTrack, keep LaterSends[key].
	rest, _, deleteIDs, _, changed := SettleQueue(m.later[rel.conv], rel.items, sameTestKept, testItemID, testItemWakeSender)
	if changed {
		if err := m.store.SettleRelayLater(context.Background(), rel.conv, deleteIDs, ""); err != nil {
			t.Fatalf("SettleRelayLater on call ok: %v", err)
		}
		if len(rest) == 0 {
			delete(m.later, rel.conv)
		} else {
			m.later[rel.conv] = rest
		}
	}
	m.track.MarkCarrySettled(key, m.now)
	m.inFlight[key] = rel
}

func (m *relayCarryModel) CallReplyLost(t *rapid.T) {
	var eligible []string
	for _, key := range slices.Sorted(maps.Keys(m.inFlight)) {
		if !m.inFlight[key].callDone {
			eligible = append(eligible, key)
		}
	}
	if len(eligible) == 0 {
		t.Skip("no pending RPC")
	}
	key := rapid.SampledFrom(eligible).Draw(t, "key")
	rel := m.inFlight[key]
	rel.callDone = true
	rel.written = true
	for _, id := range rel.itemIDs {
		m.delivered[id]++
	}
	// Reply lost: Service.call invokes laterTaken(false), leaving Later and LaterSends untouched.
	m.inFlight[key] = rel
}

func (m *relayCarryModel) CallNeverReceived(t *rapid.T) {
	var eligible []string
	for _, key := range slices.Sorted(maps.Keys(m.inFlight)) {
		if !m.inFlight[key].callDone {
			eligible = append(eligible, key)
		}
	}
	if len(eligible) == 0 {
		t.Skip("no pending RPC")
	}
	key := rapid.SampledFrom(eligible).Draw(t, "key")
	rel := m.inFlight[key]
	rel.callDone = true
	rel.written = false
	m.inFlight[key] = rel
}

func (m *relayCarryModel) ConfirmDelivered(t *rapid.T) {
	var eligible []string
	for _, key := range slices.Sorted(maps.Keys(m.inFlight)) {
		if m.inFlight[key].written {
			eligible = append(eligible, key)
		}
	}
	if len(eligible) == 0 {
		t.Skip("no written relay awaiting confirmation")
	}
	key := rapid.SampledFrom(eligible).Draw(t, "key")
	rel := m.inFlight[key]
	// Mirrors relayDelivered -> settleRelayLaterCarry(ctx, to, key, true).
	carry, ok := m.sends[key]
	if !ok {
		t.Fatalf("missing LaterSends[%s] on relayDelivered", key)
	}
	alreadySettled := m.track.TakeCarrySettled(key, m.now)
	var pending []testItem
	if !alreadySettled {
		pending = PendingCarry(m.later[rel.conv], carry.Items, sameTestKept)
	}
	rest, _, deleteIDs, _, changed := SettleQueue(m.later[rel.conv], pending, sameTestKept, testItemID, testItemWakeSender)
	if err := m.store.SettleRelayLater(context.Background(), rel.conv, deleteIDs, key); err != nil {
		t.Fatalf("SettleRelayLater on confirm: %v", err)
	}
	if changed {
		if len(rest) == 0 {
			delete(m.later, rel.conv)
		} else {
			m.later[rel.conv] = rest
		}
	}
	delete(m.sends, key)
	for _, id := range rel.itemIDs {
		m.settled[id] = true
	}
	delete(m.inFlight, key)
}

func (m *relayCarryModel) DeliverInTurn(t *rapid.T) {
	var eligible []string
	for _, key := range slices.Sorted(maps.Keys(m.inFlight)) {
		if m.inFlight[key].callDone && !m.inFlight[key].written {
			eligible = append(eligible, key)
		}
	}
	if len(eligible) == 0 {
		t.Skip("no unwritten relay eligible for in-turn delivery")
	}
	key := rapid.SampledFrom(eligible).Draw(t, "key")
	rel := m.inFlight[key]
	// Mirrors DeliverInTurn -> relayDeliveredWithLater(..., false): drop only stale LaterSends[key].
	m.track.TakeCarrySettled(key, m.now)
	if err := m.store.SettleRelayLater(context.Background(), rel.conv, nil, key); err != nil {
		t.Fatalf("SettleRelayLater on in-turn delivery: %v", err)
	}
	delete(m.sends, key)
	delete(m.inFlight, key)
}

func (m *relayCarryModel) Restart(t *rapid.T) {
	rows, sendRows, err := m.store.LoadRelayLater(context.Background())
	if err != nil {
		t.Fatalf("LoadRelayLater on restart: %v", err)
	}
	nextLater := map[string][]testItem{}
	for _, r := range rows {
		item, err := decodeTestItem(r)
		if err != nil {
			t.Fatalf("decodeTestItem: %v", err)
		}
		nextLater[r.ConversationID] = append(nextLater[r.ConversationID], item)
	}
	nextSends := map[string]testCarrySend{}
	for _, sr := range sendRows {
		var send testCarrySend
		if err := json.Unmarshal(sr.Payload, &send); err != nil {
			t.Fatalf("unmarshal send: %v", err)
		}
		nextSends[sr.CarryKey] = send
	}
	m.later = nextLater
	m.sends = nextSends
	m.track = CarryTrack{}
}

func (m *relayCarryModel) Check(t *rapid.T) {
	// 1. Store and in-memory state stay in exact 1-to-1 parity.
	rows, sendRows, err := m.store.LoadRelayLater(context.Background())
	if err != nil {
		t.Fatalf("LoadRelayLater in Check: %v", err)
	}
	storeByConv := map[string][]int64{}
	for _, r := range rows {
		storeByConv[r.ConversationID] = append(storeByConv[r.ConversationID], r.ID)
	}
	for _, conv := range carryConvs {
		memIDs := make([]int64, 0, len(m.later[conv]))
		for _, it := range m.later[conv] {
			memIDs = append(memIDs, it.ID)
		}
		if !slices.Equal(memIDs, storeByConv[conv]) {
			t.Fatalf("conv %s memory/store Later IDs diverged: mem=%v store=%v", conv, memIDs, storeByConv[conv])
		}
	}
	if len(sendRows) != len(m.sends) {
		t.Fatalf("LaterSends count diverged: mem=%d store=%d", len(m.sends), len(sendRows))
	}
	for _, sr := range sendRows {
		if _, ok := m.sends[sr.CarryKey]; !ok {
			t.Fatalf("store has extra LaterSends key %s absent from memory", sr.CarryKey)
		}
	}

	// 2. Every live item that has never been delivered or evicted stays present in Later,
	// and every settled item is absent from Later.
	present := map[int64]bool{}
	for _, conv := range carryConvs {
		for _, it := range m.later[conv] {
			present[it.ID] = true
		}
	}
	for id := range m.allItems {
		if m.evicted[id] {
			continue
		}
		if m.settled[id] && present[id] {
			t.Fatalf("settled quiet item %d still lingers in Later", id)
		}
		if m.delivered[id] == 0 && !present[id] {
			t.Fatalf("undelivered quiet item %d was dropped prematurely", id)
		}
	}
}

func TestRelayCarrySettlementStateMachine(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		t.Repeat(rapid.StateMachineActions(newRelayCarryModel()))
	})
}
