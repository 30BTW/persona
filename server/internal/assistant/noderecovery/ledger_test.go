package noderecovery

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"
)

type memSettingStore struct {
	mu   sync.Mutex
	data map[string][]byte
	errs error
}

func newMemSettingStore() *memSettingStore {
	return &memSettingStore{data: map[string][]byte{}}
}

func (m *memSettingStore) load(_ context.Context, key string, dst any) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.errs != nil {
		return false, m.errs
	}
	raw, ok := m.data[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, dst)
}

func (m *memSettingStore) save(_ context.Context, key string, val any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	raw, err := json.Marshal(val)
	if err != nil {
		return err
	}
	m.data[key] = raw
	return nil
}

func TestLedgerColdStartHydrationAndMarkSwept(t *testing.T) {
	ctx := context.Background()
	st := newMemSettingStore()
	base := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)

	var l1 Ledger
	l1.Hydrate(ctx, func(s string) string { return s }, st.load, nil)
	_, rebooted, sweep, _ := l1.RecordConnect(ctx, "nas", base, base, base.Add(-time.Hour).Unix(), 10*time.Minute, st.save, nil)
	if rebooted || sweep {
		t.Fatalf("initial connect should not sweep: rebooted=%v sweep=%v", rebooted, sweep)
	}

	// Simulate hub cold restart reading from the durable store after a node reboot.
	var l2 Ledger
	l2.Hydrate(ctx, func(s string) string { return s }, st.load, nil)
	recon := base.Add(15 * time.Minute)
	newBoot := base.Add(5 * time.Minute).Unix()
	outage, rebooted, sweep, _ := l2.RecordConnect(ctx, "nas", recon, recon, newBoot, 10*time.Minute, st.save, nil)
	if !rebooted || !sweep || outage != 15*time.Minute {
		t.Fatalf("expected reboot sweep after cold start, got outage=%s rebooted=%v sweep=%v", outage, rebooted, sweep)
	}
	// Before MarkSwept, a retry on the same connection still qualifies for sweep; after MarkSwept, it skips.
	_, _, sweepRetry, _ := l2.RecordConnect(ctx, "nas", recon, recon, newBoot, 10*time.Minute, st.save, nil)
	if !sweepRetry {
		t.Fatal("unfinished sweep should stay eligible before MarkSwept")
	}
	l2.MarkSwept(ctx, "nas", recon, newBoot, recon, st.save, nil)
	_, _, sweepDone, _ := l2.RecordConnect(ctx, "nas", recon, recon, newBoot, 10*time.Minute, st.save, nil)
	if sweepDone {
		t.Fatal("completed sweep must not repeat on identical connection and boot")
	}
}

func TestLedgerLoadErrorRetriesAndPreservesInMemory(t *testing.T) {
	ctx := context.Background()
	st := newMemSettingStore()
	base := time.Date(2026, 12, 13, 1, 0, 0, 0, time.UTC)

	var l Ledger
	st.errs = errors.New("transient read error")
	l.Hydrate(ctx, func(s string) string { return s }, st.load, nil)
	st.errs = nil
	l.NoteOffline(ctx, "nas", base, st.save, nil)
	if since, ok := l.OfflineSince("nas"); !ok || !since.Equal(base) {
		t.Fatalf("OfflineSince = %v, %v", since, ok)
	}
	// Subsequent Hydrate retry succeeds without clobbering existing in-memory record.
	l.Hydrate(ctx, func(s string) string { return s }, st.load, nil)
	if since, ok := l.OfflineSince("nas"); !ok || !since.Equal(base) {
		t.Fatalf("OfflineSince after Hydrate = %v, %v", since, ok)
	}
}
