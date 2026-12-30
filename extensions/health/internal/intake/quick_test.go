package intake

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"
)

func seedQuickOccurrence(t *testing.T, env *testEnv, now time.Time) ReminderOccurrence {
	t.Helper()
	settings := DefaultSettings()
	settings.Water.Remind = true
	items := ItemState{Revision: 7, Saved: true, Items: DefaultItemIDs()}
	env.store.mu.Lock()
	env.store.settings = settings
	env.store.items = items
	env.store.reminder = ReminderState{Installation: "installation-1"}
	env.store.mu.Unlock()
	occ := ReminderOccurrence{
		Ref: "occurrence-ref-0001", LegacyID: "water-1", Installation: "installation-1",
		IssuedAt: now, ExpiresAt: now.Add(time.Hour), SettingsHash: waterSettingsRevision(settings.Water),
		ItemsRevision: items.Revision, AllowedActions: []ReminderAction{ReminderDrink, ReminderLog, ReminderSnooze},
		PresetAmount: AmountFromTenths(2500), State: OccurrencePending,
	}
	env.store.mu.Lock()
	state := env.store.reminder
	state.Occurrences = map[string]ReminderOccurrence{occ.Ref: occ}
	env.store.reminder = state
	env.store.mu.Unlock()
	return occ
}

func TestReminderOccurrenceCompetingDevicesHaveOneEffect(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	env := newTestEnv(t, now, time.UTC)
	occ := seedQuickOccurrence(t, env, now)
	ctx := context.Background()

	type result struct {
		rec QuickReceiptRecord
		err error
	}
	start := make(chan struct{})
	results := make(chan result, 16)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		action := ReminderDrink
		amount := 0
		if i%2 == 1 {
			action, amount = ReminderLog, 300
		}
		op := fmt.Sprintf("operation-%s-%s", action, deviceID(i))
		inputHash := "hash-" + op
		wg.Add(1)
		go func(device, operation, hash string, act ReminderAction, ml int) {
			defer wg.Done()
			<-start
			rec, _, err := env.intake.ConsumeReminderQuick(ctx, ReminderQuickCommand{
				Ref: occ.Ref, Installation: "installation-1", DeviceID: device, Operation: operation,
				InputHash: hash, Action: act, AmountML: ml,
			})
			results <- result{rec: rec, err: err}
		}(deviceID(i), op, inputHash, action, amount)
	}
	close(start)
	wg.Wait()
	close(results)

	won, rejected := 0, 0
	var winner QuickReceiptRecord
	for res := range results {
		switch {
		case res.err == nil:
			won++
			winner = res.rec
		case errors.Is(res.err, ErrOccurrenceConsumed):
			rejected++
		default:
			t.Fatalf("unexpected consume error: %v", res.err)
		}
	}
	if won != 1 || rejected != 15 {
		t.Fatalf("won=%d rejected=%d, want one winner and 15 losers", won, rejected)
	}
	env.store.mu.Lock()
	entries := len(env.store.entries)
	env.store.mu.Unlock()
	if entries != 1 {
		t.Fatalf("water entries = %d, want exactly one", entries)
	}

	// The winner's lost response can be retried with the same input and gets the original receipt.
	retry, duplicate, err := env.intake.ConsumeReminderQuick(ctx, ReminderQuickCommand{
		Ref: occ.Ref, Installation: "installation-1", DeviceID: winner.DeviceID, Operation: winner.Operation,
		InputHash: winner.InputHash, Action: ReminderAction(winner.Action),
		AmountML: func() int {
			if winner.Action == string(ReminderLog) {
				return 300
			}
			return 0
		}(),
	})
	if err != nil || !duplicate || retry.ReceiptID != winner.ReceiptID {
		t.Fatalf("retry rec=%+v duplicate=%v err=%v", retry, duplicate, err)
	}
}

func deviceID(i int) string {
	return "device-" + string(rune('a'+i%16))
}

func TestQuickReceiptReplayConflictOwnershipAndRestart(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	env := newTestEnv(t, now, time.UTC)
	ctx := context.Background()
	rec, duplicate, err := env.intake.LogQuickWater(ctx, QuickWaterCommand{
		Operation: "operation-water-0001", DeviceID: "device-a", InputHash: "hash-a", AmountML: 250,
	})
	if err != nil || duplicate || rec.ReceiptID == "" {
		t.Fatalf("first rec=%+v duplicate=%v err=%v", rec, duplicate, err)
	}
	if _, duplicate, err := env.intake.LogQuickWater(ctx, QuickWaterCommand{
		Operation: "operation-water-0001", DeviceID: "device-a", InputHash: "hash-a", AmountML: 250,
	}); err != nil || !duplicate {
		t.Fatalf("same input replay duplicate=%v err=%v", duplicate, err)
	}
	if _, _, err := env.intake.LogQuickWater(ctx, QuickWaterCommand{
		Operation: "operation-water-0001", DeviceID: "device-a", InputHash: "hash-b", AmountML: 500,
	}); !errors.Is(err, ErrQuickConflict) {
		t.Fatalf("different input error = %v, want conflict", err)
	}
	if _, err := env.intake.QuickReceipt(ctx, "operation-water-0001", "device-b"); !errors.Is(err, ErrQuickReceiptOwner) {
		t.Fatalf("other device receipt error = %v, want owner rejection", err)
	}

	// A new Intake over the same Store is the process restart: the receipt survives and ownership still applies.
	restarted, err := New(Options{Store: env.store, Clock: env.clock, Location: time.UTC, Locale: "en"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := restarted.QuickReceipt(ctx, "operation-water-0001", "device-a")
	if err != nil || got.ReceiptID != rec.ReceiptID || got.Status != "committed" {
		t.Fatalf("restart receipt=%+v err=%v", got, err)
	}
}

func TestReminderOccurrenceRejectsExpiredRevokedSupersededAndSettingsChange(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		prepare func(*testEnv, ReminderOccurrence)
	}{
		{"expired", func(env *testEnv, occ ReminderOccurrence) {
			updateOccurrence(env, occ.Ref, func(o *ReminderOccurrence) { o.ExpiresAt = now.Add(-time.Minute) })
		}},
		{"superseded", func(env *testEnv, occ ReminderOccurrence) {
			updateOccurrence(env, occ.Ref, func(o *ReminderOccurrence) { o.State = OccurrenceSuperseded })
		}},
		{"revoked", func(env *testEnv, occ ReminderOccurrence) {
			updateOccurrence(env, occ.Ref, func(o *ReminderOccurrence) { o.State = OccurrenceRevoked })
		}},
		{"settings changed", func(env *testEnv, _ ReminderOccurrence) {
			env.store.mu.Lock()
			settings := env.store.settings
			settings.Water.Cup = 300
			env.store.settings = settings
			env.store.mu.Unlock()
		}},
		{"newer reminder state", func(env *testEnv, _ ReminderOccurrence) {
			env.store.mu.Lock()
			state := env.store.reminder
			state.Last = now.Add(time.Minute)
			env.store.reminder = state
			env.store.mu.Unlock()
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t, now, time.UTC)
			occ := seedQuickOccurrence(t, env, now)
			tc.prepare(env, occ)
			_, _, err := env.intake.ConsumeReminderQuick(context.Background(), ReminderQuickCommand{
				Ref: occ.Ref, Installation: "installation-1", DeviceID: "device-a", Operation: "operation-new-0001",
				InputHash: "new-hash", Action: ReminderDrink,
			})
			if !errors.Is(err, ErrOccurrenceInvalid) {
				t.Fatalf("error = %v, want invalid occurrence", err)
			}
		})
	}

	t.Run("reinstall generation", func(t *testing.T) {
		env := newTestEnv(t, now, time.UTC)
		occ := seedQuickOccurrence(t, env, now)
		if err := env.intake.BindQuickInstallation(context.Background(), "installation-2"); err != nil {
			t.Fatal(err)
		}
		_, _, err := env.intake.ConsumeReminderQuick(context.Background(), ReminderQuickCommand{
			Ref: occ.Ref, Installation: "installation-2", DeviceID: "device-a", Operation: "operation-new-0002",
			InputHash: "new-hash", Action: ReminderDrink,
		})
		if !errors.Is(err, ErrOccurrenceInvalid) {
			t.Fatalf("error = %v, want invalid after reinstall", err)
		}
	})
}

func updateOccurrence(env *testEnv, ref string, mutate func(*ReminderOccurrence)) {
	env.store.mu.Lock()
	defer env.store.mu.Unlock()
	state := env.store.reminder
	occ := state.Occurrences[ref]
	mutate(&occ)
	state.Occurrences[ref] = occ
	env.store.reminder = state
}

func TestIssuedReminderIsConsumableAfterFirstInstallationBind(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	env := newTestEnv(t, now, time.UTC)
	settings := DefaultSettings()
	settings.Water.Remind = true
	items := ItemState{Revision: 3, Saved: true, Items: DefaultItemIDs()}
	env.store.mu.Lock()
	env.store.settings = settings
	env.store.items = items
	env.store.reminder = ReminderState{}
	env.store.mu.Unlock()

	if err := env.intake.Due(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	issued, err := env.store.LoadReminder(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(issued.Occurrences) != 1 {
		t.Fatalf("occurrences=%d, want one", len(issued.Occurrences))
	}
	var ref string
	for id := range issued.Occurrences {
		ref = id
	}

	// The first authenticated generation binds after issuance; it must adopt rather than revoke this occurrence.
	if err := env.intake.BindQuickInstallation(context.Background(), "installation-1"); err != nil {
		t.Fatal(err)
	}
	rec, duplicate, err := env.intake.ConsumeReminderQuick(context.Background(), ReminderQuickCommand{
		Ref: ref, Installation: "installation-1", DeviceID: "watch-a", Operation: "operation-issued-0001",
		InputHash: "hash-issued", Action: ReminderDrink,
	})
	if err != nil || duplicate || rec.ReceiptID == "" {
		t.Fatalf("consume rec=%+v duplicate=%v err=%v", rec, duplicate, err)
	}
	env.store.mu.Lock()
	entries := len(env.store.entries)
	env.store.mu.Unlock()
	if entries != 1 {
		t.Fatalf("entries=%d, want one", entries)
	}
}

func TestWaterImportPreservesRevocationOccurrencesAndSnooze(t *testing.T) {
	run := func(t *testing.T, newStore func(*testClock) Store) {
		ctx := context.Background()
		now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
		clock := &testClock{now: now}
		store := newStore(clock)
		in, err := New(Options{Store: store, Clock: clock, Location: time.UTC, Locale: "en"})
		if err != nil {
			t.Fatal(err)
		}

		if err := in.BindQuickInstallation(ctx, "inst@1000"); err != nil {
			t.Fatal(err)
		}
		if err := in.BindQuickInstallation(ctx, "inst@2000"); err != nil {
			t.Fatal(err)
		}

		snoozeUntil := now.Add(45 * time.Minute)
		occ := ReminderOccurrence{
			Ref:            "occ-active-1",
			Installation:   "inst@2000",
			State:          OccurrencePending,
			AllowedActions: []ReminderAction{ReminderDrink, ReminderLog, ReminderSnooze},
			PresetAmount:   AmountFromTenths(2500),
			IssuedAt:       now,
			ExpiresAt:      now.Add(2 * time.Hour),
		}
		quickRec := QuickReceiptRecord{
			Operation:    "op-quick-preserve-1",
			DeviceID:     "watch-a",
			Installation: "inst@2000",
			InputHash:    "hash-1",
			Action:       "water_drink",
			ReceiptID:    "entry-1",
			Status:       "committed",
			ConfirmedAt:  now,
		}
		if err := in.updateReminder(ctx, func(r *ReminderState) bool {
			r.Last = now.Add(-2 * time.Hour)
			r.Snooze = snoozeUntil
			if r.Occurrences == nil {
				r.Occurrences = map[string]ReminderOccurrence{}
			}
			r.Occurrences[occ.Ref] = occ
			if r.QuickReceipts == nil {
				r.QuickReceipts = map[string]QuickReceiptRecord{}
			}
			r.QuickReceipts[quickRec.Operation] = quickRec
			return true
		}); err != nil {
			t.Fatal(err)
		}

		snapshot := LegacyWaterSnapshot{
			StorageKey: "water-preserve-key",
			Version:    "0.4.0",
			Enabled:    true,
			State:      []byte(`{"records":[{"id":"old-1","at":"2026-12-25T09:30:00Z","ml":250}],"last_reminder":"2026-12-25T09:45:00Z"}`),
			Config:     []byte(`{"goal_ml":2200}`),
		}
		if _, err := in.ImportStoppedWaterSnapshot(ctx, snapshot, true); err != nil {
			t.Fatalf("ImportStoppedWaterSnapshot failed: %v", err)
		}

		after, err := store.LoadReminder(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if after.Installation != "inst@2000" {
			t.Fatalf("Installation wiped: got %q, want inst@2000", after.Installation)
		}
		if !slices.Contains(after.RevokedInstallations, "inst@1000") {
			t.Fatalf("RevokedInstallations wiped: got %v, want inst@1000 present", after.RevokedInstallations)
		}
		if _, ok := after.Occurrences[occ.Ref]; !ok {
			t.Fatalf("Occurrences wiped: missing %q", occ.Ref)
		}
		if _, ok := after.QuickReceipts[quickRec.Operation]; !ok {
			t.Fatalf("QuickReceipts wiped: missing %q", quickRec.Operation)
		}
		if !after.Snooze.Equal(snoozeUntil) {
			t.Fatalf("Snooze dropped: got %v, want %v", after.Snooze, snoozeUntil)
		}
		if err := in.BindQuickInstallation(ctx, "inst@1000"); !errors.Is(err, ErrOccurrenceInvalid) {
			t.Fatalf("revoked installation re-bind err = %v, want ErrOccurrenceInvalid", err)
		}
	}

	t.Run("fake_store", func(t *testing.T) {
		run(t, func(c *testClock) Store { return newFakeStore(c) })
	})
	t.Run("record_store", func(t *testing.T) {
		run(t, func(*testClock) Store { return newRecordTestHub(t) })
	})
}

func TestConsumeReminderQuickDoesNotResurrectRevokedConsumingOccurrence(t *testing.T) {
	run := func(t *testing.T, newStore func(*testClock) Store) {
		ctx := context.Background()
		now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
		clock := &testClock{now: now}
		store := newStore(clock)
		in, err := New(Options{Store: store, Clock: clock, Location: time.UTC, Locale: "en"})
		if err != nil {
			t.Fatal(err)
		}
		if err := in.BindQuickInstallation(ctx, "inst@1000"); err != nil {
			t.Fatal(err)
		}
		if err := in.updateReminder(ctx, func(r *ReminderState) bool {
			r.Occurrences = map[string]ReminderOccurrence{
				"occ-consuming-1": {
					Ref:              "occ-consuming-1",
					Installation:     "inst@1000",
					State:            OccurrenceConsuming,
					AllowedActions:   []ReminderAction{ReminderDrink, ReminderLog, ReminderSnooze},
					WinningOperation: "op-crash-1",
					WinningAction:    ReminderDrink,
					PresetAmount:     AmountFromTenths(2500),
					IssuedAt:         now,
					ExpiresAt:        now.Add(2 * time.Hour),
				},
			}
			return true
		}); err != nil {
			t.Fatal(err)
		}

		if err := in.BindQuickInstallation(ctx, "inst@2000"); err != nil {
			t.Fatal(err)
		}

		for _, inst := range []string{"inst@1000", "inst@2000"} {
			if rec, dup, err := in.ConsumeReminderQuick(ctx, ReminderQuickCommand{
				Ref: "occ-consuming-1", Installation: inst, DeviceID: "watch-a",
				Operation: "op-crash-1", InputHash: "hash-1", Action: ReminderDrink,
			}); !errors.Is(err, ErrOccurrenceInvalid) {
				t.Fatalf("ConsumeReminderQuick(%s) = (%+v, %v, %v), want ErrOccurrenceInvalid", inst, rec, dup, err)
			}
		}

		after, err := store.LoadReminder(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if after.Occurrences["occ-consuming-1"].State != OccurrenceRevoked {
			t.Fatalf("occurrence state mutated to %q, want revoked", after.Occurrences["occ-consuming-1"].State)
		}
		entries, err := in.ListEntries(ctx, now.Add(-time.Hour), now.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("revoked occurrence wrote %d entries", len(entries))
		}
	}

	t.Run("fake_store", func(t *testing.T) {
		run(t, func(c *testClock) Store { return newFakeStore(c) })
	})
	t.Run("record_store", func(t *testing.T) {
		run(t, func(*testClock) Store { return newRecordTestHub(t) })
	})
}

func TestConsumeReminderQuickLegacyInvalidAmountDoesNotBrickOccurrence(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	clock := &testClock{now: now}
	store := newFakeStore(clock)
	in, err := New(Options{Store: store, Clock: clock, Location: time.UTC, Locale: "en"})
	if err != nil {
		t.Fatal(err)
	}
	if err := in.BindQuickInstallation(ctx, "inst@1000"); err != nil {
		t.Fatal(err)
	}
	settings, err := in.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.Water.Remind = true
	if err := in.SaveSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	items, err := in.Items(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := in.updateReminder(ctx, func(r *ReminderState) bool {
		r.Occurrences = map[string]ReminderOccurrence{
			"occ-invalid-amt": {
				Ref:            "occ-invalid-amt",
				Installation:   "inst@1000",
				State:          OccurrencePending,
				AllowedActions: []ReminderAction{ReminderDrink, ReminderLog, ReminderSnooze},
				PresetAmount:   AmountFromTenths(2500),
				SettingsHash:   waterSettingsRevision(settings.Water),
				ItemsRevision:  items.Revision,
				IssuedAt:       now,
				ExpiresAt:      now.Add(2 * time.Hour),
			},
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}

	if _, _, err := in.ConsumeReminderQuick(ctx, ReminderQuickCommand{
		Ref: "occ-invalid-amt", Installation: "inst@1000", DeviceID: "watch-a",
		Operation: "op-bad-1", InputHash: "hash-bad", Action: ReminderLog, AmountML: 0,
	}); !errors.Is(err, ErrInvalidEntry) {
		t.Fatalf("invalid amount err = %v, want ErrInvalidEntry", err)
	}

	if _, _, err := in.ConsumeReminderQuick(ctx, ReminderQuickCommand{
		Ref: "occ-invalid-amt", Installation: "inst@1000", DeviceID: "watch-a",
		Operation: "op-good-1", InputHash: "hash-good", Action: ReminderLog, AmountML: 300,
	}); err != nil {
		t.Fatalf("valid follow-up after invalid amount failed: %v", err)
	}
}
