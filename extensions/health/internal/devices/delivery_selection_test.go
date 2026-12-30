package devices

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type failingDeviceSelection struct {
	*MemoryStore
	loadErr   error
	saveErr   error
	saveCalls int
}

func (s *failingDeviceSelection) LoadSelectedDevice(ctx context.Context) (string, error) {
	if s.loadErr != nil {
		return "", s.loadErr
	}
	return s.MemoryStore.LoadSelectedDevice(ctx)
}

func (s *failingDeviceSelection) SaveSelectedDevice(ctx context.Context, deviceID string) error {
	s.saveCalls++
	if s.saveErr != nil {
		return s.saveErr
	}
	return s.MemoryStore.SaveSelectedDevice(ctx, deviceID)
}

func selectionTestDevices() []Device {
	return []Device{
		testDevice("phone-a", true, PermissionGranted),
		testDevice("phone-b", true, PermissionGranted),
	}
}

func TestDeviceSelectionRestartsAndFailedSaveKeepsOldBinding(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	transport := NewMemoryTransport(selectionTestDevices()...)
	if err := store.SaveSelectedDevice(ctx, "phone-a"); err != nil {
		t.Fatal(err)
	}
	selection := &failingDeviceSelection{MemoryStore: store, saveErr: errors.New("save unavailable")}
	service, err := New(Options{
		Store: store, Selection: selection, Transport: transport, DeviceID: "",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.LoadSelection(ctx); err != nil {
		t.Fatal(err)
	}
	if got := service.SelectedDevice(); got != "phone-a" {
		t.Fatalf("loaded selection = %q, want phone-a", got)
	}

	if _, err := service.SelectDevice(ctx, readyAccess(), "missing-phone"); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("missing device error = %v", err)
	}
	if selection.saveCalls != 0 {
		t.Fatalf("save called before transport validation: %d", selection.saveCalls)
	}
	if _, err := service.SelectDevice(ctx, readyAccess(), "phone-b"); err == nil {
		t.Fatal("failed selection save reported success")
	}
	if got := service.SelectedDevice(); got != "phone-a" {
		t.Fatalf("selection changed after failed save: %q", got)
	}
	persisted, err := store.LoadSelectedDevice(ctx)
	if err != nil || persisted != "phone-a" {
		t.Fatalf("persisted selection = %q, %v", persisted, err)
	}

	selection.saveErr = nil
	if _, err := service.SelectDevice(ctx, readyAccess(), "phone-b"); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(Options{Store: store, Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	overview, err := restarted.Overview(ctx) // the lazy load must restore phone-b.
	if err != nil {
		t.Fatal(err)
	}
	if overview.SelectedID != "phone-b" {
		t.Fatalf("restarted selection = %q, want phone-b", overview.SelectedID)
	}
}

func TestDeviceSelectionLoadFailureDoesNotChooseAnotherPhone(t *testing.T) {
	store := NewMemoryStore()
	selection := &failingDeviceSelection{MemoryStore: store, loadErr: errors.New("load unavailable")}
	service, err := New(Options{
		Store: store, Selection: selection,
		Transport: NewMemoryTransport(selectionTestDevices()...),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.LoadSelection(context.Background()); err == nil {
		t.Fatal("expected load failure")
	}
	if got := service.SelectedDevice(); got != "" {
		t.Fatalf("load failure selected %q", got)
	}
	if _, err := service.Overview(context.Background()); err == nil {
		t.Fatal("overview hid the selection load failure")
	}
	if got := service.SelectedDevice(); got != "" {
		t.Fatalf("overview fallback selected %q", got)
	}
}

func TestRecordStoreDeviceSelectionUsesReservedClientKey(t *testing.T) {
	ctx := context.Background()
	store, hub := newDevicesRecordStoreHub(t)
	if got, err := store.LoadSelectedDevice(ctx); err != nil || got != "" {
		t.Fatalf("initial selection = %q, %v", got, err)
	}
	if err := store.SaveSelectedDevice(ctx, "phone-a"); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveSelectedDevice(ctx, "phone-b"); err != nil {
		t.Fatal(err)
	}
	if got, err := store.LoadSelectedDevice(ctx); err != nil || got != "phone-b" {
		t.Fatalf("saved selection = %q, %v", got, err)
	}
	if selectedDeviceKey == tellIdempotencyKey("install-a", "client-12345678") {
		t.Fatal("reserved selection key collides with tell client keys")
	}
	hub.mu.Lock()
	_, exists := hub.records[recordCollectionClients][selectedDeviceKey]
	hub.mu.Unlock()
	if !exists {
		t.Fatal("selection was not saved in devices_clients")
	}

	restarted := NewRecordStore(store.hub)
	if got, err := restarted.LoadSelectedDevice(ctx); err != nil || got != "phone-b" {
		t.Fatalf("selection after reopening store = %q, %v", got, err)
	}
}

func seedRecordScanRegression(t *testing.T, store *RecordStore, hub *devicesRecordHub, total int) {
	t.Helper()
	now := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	hub.mu.Lock()
	defer hub.mu.Unlock()
	hub.records[recordCollectionTells] = map[string]wire.StorageRecord{}
	hub.records[recordCollectionWorkouts] = map[string]wire.StorageRecord{}
	for i := 0; i < total; i++ {
		id := fmt.Sprintf("tell-large-%04d", i)
		dto := tellDTO{
			ID: id, InstallationID: "install-a", ClientID: fmt.Sprintf("client-%04d", i),
			State: TellReceived, ReceivedAt: now, Order: int64(i + 1),
		}
		data, err := json.Marshal(dto)
		if err != nil {
			t.Fatal(err)
		}
		seq := int64(i + 1)
		hub.records[recordCollectionTells][id] = wire.StorageRecord{
			Key: id, Seq: ext.RecordSequence(seq), Revision: ext.RecordSequence(seq),
			SortKeyB64: base64.StdEncoding.EncodeToString(tellSortKey(dto.Order, id)),
			DataB64:    base64.StdEncoding.EncodeToString(data),
		}

		key := fmt.Sprintf("workout:large-%04d", i)
		receipt := workoutReceiptDTO{Key: key, WorkoutID: fmt.Sprintf("large-%04d", i), AcceptedAt: now}
		data, err = json.Marshal(receipt)
		if err != nil {
			t.Fatal(err)
		}
		hub.records[recordCollectionWorkouts][key] = wire.StorageRecord{
			Key: key, Seq: ext.RecordSequence(seq), Revision: ext.RecordSequence(seq),
			SortKeyB64: base64.StdEncoding.EncodeToString([]byte(key)),
			DataB64:    base64.StdEncoding.EncodeToString(data),
		}
	}
	hub.seq[recordCollectionTells] = int64(total)
	hub.seq[recordCollectionWorkouts] = int64(total)
}

func TestRecordStoreListAndCountsFollowAllCursorsBeyond256(t *testing.T) {
	ctx := context.Background()
	store, hub := newDevicesRecordStoreHub(t)
	const total = 257
	seedRecordScanRegression(t, store, hub, total)

	tells, err := store.allTells(ctx)
	if err != nil || len(tells) != total {
		t.Fatalf("allTells returned %d, err=%v; want %d", len(tells), err, total)
	}
	counts, err := store.TellCounts(ctx)
	if err != nil || counts.Received != total {
		t.Fatalf("counts = %+v, err=%v", counts, err)
	}
	page, err := store.ListTells(ctx, TellQuery{Limit: MaxQueryLimit})
	if err != nil || len(page.Items) != MaxQueryLimit || !page.HasMore {
		t.Fatalf("first tell page len=%d hasMore=%v err=%v", len(page.Items), page.HasMore, err)
	}
	if page.Items[0].ID != "tell-large-0000" {
		t.Fatalf("oldest tell = %q", page.Items[0].ID)
	}
	receipts, err := store.ListWorkoutReceipts(ctx, WorkoutReceiptQuery{Limit: MaxQueryLimit})
	if err != nil || receipts.Total != total || len(receipts.Items) != MaxQueryLimit || !receipts.HasMore {
		t.Fatalf("workout page total=%d len=%d hasMore=%v err=%v",
			receipts.Total, len(receipts.Items), receipts.HasMore, err)
	}
	if receipts.Items[0].Key != "workout:large-0256" {
		t.Fatalf("newest workout = %q", receipts.Items[0].Key)
	}
}

func TestTellRetrySpacingAndStrictHeadOfLine(t *testing.T) {
	ctx := context.Background()
	var sent []string
	failDelivery := true
	delivery := TellDeliveryFunc(func(_ context.Context, cmd TellDeliveryCommand) (TellDeliveryResult, error) {
		sent = append(sent, cmd.TellID)
		if failDelivery {
			return TellDeliveryResult{}, ErrOffline
		}
		return TellDeliveryResult{DeliveryID: "delivery-" + cmd.TellID, Accepted: true}, nil
	})
	env := newTestEnv(t, func(options *Options) { options.Delivery = delivery })
	caller := testCaller(t)
	first, err := env.devices.tells.Receive(ctx, caller, TellRequest{ClientID: "client-retry-1", Text: "first"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := env.devices.tells.Receive(ctx, caller, TellRequest{ClientID: "client-retry-2", Text: "second"})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := env.devices.tells.DeliverPending(ctx, 10); !errors.Is(err, ErrOffline) {
		t.Fatalf("first delivery error = %v", err)
	}
	blocked, err := env.devices.tells.DeliverPending(ctx, 10)
	if err != nil || blocked.Attempted != 0 {
		t.Fatalf("retry before 30s = %+v, %v", blocked, err)
	}
	env.clock.Set(testNow.Add(29 * time.Second))
	if _, err := env.devices.tells.DeliverPending(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 || sent[0] != first.Tell.ID {
		t.Fatalf("later row overtook retry backoff: %v", sent)
	}

	env.clock.Set(testNow.Add(30 * time.Second))
	failDelivery = false
	round, err := env.devices.tells.DeliverPending(ctx, 10)
	if err != nil || round.Attempted != 2 || round.Delivered != 2 {
		t.Fatalf("retry round = %+v, %v", round, err)
	}
	want := []string{first.Tell.ID, first.Tell.ID, second.Tell.ID}
	if fmt.Sprint(sent) != fmt.Sprint(want) {
		t.Fatalf("send order = %v, want %v", sent, want)
	}
	stored, _, err := env.store.GetTell(ctx, first.Tell.ID)
	if err != nil || !stored.LastAttemptAt.Equal(testNow) {
		t.Fatalf("last attempt = %+v, %v", stored.LastAttemptAt, err)
	}
}

func TestTellTerminalFailureAfterFiveAttemptsAnd24Hours(t *testing.T) {
	ctx := context.Background()
	var calls atomic.Int32
	delivery := TellDeliveryFunc(func(context.Context, TellDeliveryCommand) (TellDeliveryResult, error) {
		calls.Add(1)
		return TellDeliveryResult{}, ErrOffline
	})
	env := newTestEnv(t, func(options *Options) { options.Delivery = delivery })
	received, err := env.devices.tells.Receive(ctx, testCaller(t), TellRequest{
		ClientID: "client-terminal-1", Text: "retry until terminal",
	})
	if err != nil {
		t.Fatal(err)
	}
	expiring, err := env.devices.tells.Receive(ctx, testCaller(t), TellRequest{
		ClientID: "client-expiring-1", Text: "expire unresolved",
	})
	if err != nil {
		t.Fatal(err)
	}

	for attempt := 1; attempt <= 5; attempt++ {
		env.clock.Set(testNow.Add(time.Duration(attempt-1) * 30 * time.Second))
		if _, err := env.devices.tells.DeliverOne(ctx, received.Tell.ID); !errors.Is(err, ErrOffline) {
			t.Fatalf("attempt %d error = %v", attempt, err)
		}
	}
	// The fifth answer may only have been lost: one look-up, no sixth send, ends the row unconfirmed.
	env.clock.Set(testNow.Add(5 * 30 * time.Second))
	if _, err := env.devices.tells.DeliverOne(ctx, received.Tell.ID); err != nil {
		t.Fatal(err)
	}
	stored, _, err := env.store.GetTell(ctx, received.Tell.ID)
	if err != nil || stored.State != TellFailed || stored.Attempts != 5 {
		t.Fatalf("exhausted tell = %+v, %v", stored, err)
	}
	if stored.LastFailure != tellFailureUnknown {
		t.Fatalf("terminal failure = %q", stored.LastFailure)
	}
	env.clock.Set(testNow.Add(24 * time.Hour))
	round, err := env.devices.tells.DeliverPending(ctx, 10)
	if err != nil || round.Attempted != 0 {
		t.Fatalf("expiration round = %+v, %v", round, err)
	}
	expired, _, err := env.store.GetTell(ctx, expiring.Tell.ID)
	if err != nil || expired.State != TellFailed || expired.LastFailure != tellFailureExpired {
		t.Fatalf("expired tell = %+v, %v", expired, err)
	}
	if got := calls.Load(); got != 5 {
		t.Fatalf("delivery calls = %d, want 5", got)
	}
}

func TestTellDeliveryMutexPreventsConcurrentDuplicateSend(t *testing.T) {
	ctx := context.Background()
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	delivery := TellDeliveryFunc(func(ctx context.Context, _ TellDeliveryCommand) (TellDeliveryResult, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
			return TellDeliveryResult{DeliveryID: "delivery-once", Accepted: true}, nil
		case <-ctx.Done():
			return TellDeliveryResult{}, ctx.Err()
		}
	})
	env := newTestEnv(t, func(options *Options) { options.Delivery = delivery })
	received, err := env.devices.tells.Receive(ctx, testCaller(t), TellRequest{
		ClientID: "client-concurrent-1", Text: "send once",
	})
	if err != nil {
		t.Fatal(err)
	}

	type deliverResult struct {
		tell Tell
		err  error
	}
	first := make(chan deliverResult, 1)
	go func() {
		tell, err := env.devices.tells.DeliverOne(ctx, received.Tell.ID)
		first <- deliverResult{tell: tell, err: err}
	}()
	<-started
	second := make(chan deliverResult, 1)
	go func() {
		tell, err := env.devices.tells.DeliverOne(ctx, received.Tell.ID)
		second <- deliverResult{tell: tell, err: err}
	}()
	early := false
	select {
	case result := <-second:
		early = true
		t.Logf("second delivery returned before release: %+v, %v", result.tell, result.err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	for name, resultCh := range map[string]<-chan deliverResult{"first": first, "second": second} {
		select {
		case result := <-resultCh:
			if result.err != nil {
				t.Fatalf("%s delivery: %v", name, result.err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s delivery did not finish", name)
		}
	}
	if early {
		t.Fatal("concurrent delivery entered before the first send completed")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("delivery calls = %d, want 1", got)
	}
}

func TestTellAndWorkoutCommandsCarryUserTimezone(t *testing.T) {
	ctx := context.Background()
	var tellCommand TellDeliveryCommand
	var workoutTask WorkoutTask
	env := newTestEnv(t, func(options *Options) {
		options.UserTimezone = "Asia/Tokyo"
		options.Delivery = TellDeliveryFunc(func(_ context.Context, cmd TellDeliveryCommand) (TellDeliveryResult, error) {
			tellCommand = cmd
			return TellDeliveryResult{DeliveryID: "delivery-1", Accepted: true}, nil
		})
		options.Tasks = WorkoutTaskFunc(func(_ context.Context, task WorkoutTask) (WorkoutTaskConfirmation, error) {
			workoutTask = task
			return WorkoutTaskConfirmation{TaskID: task.ID, Created: true}, nil
		})
	})
	received, err := env.devices.tells.Receive(ctx, testCaller(t), TellRequest{
		ClientID: "client-timezone-1", Text: "good morning",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.devices.tells.DeliverOne(ctx, received.Tell.ID); err != nil {
		t.Fatal(err)
	}
	if tellCommand.UserTimezone != "Asia/Tokyo" || !tellCommand.ReceivedAt.Equal(testNow) {
		t.Fatalf("tell continuity fields = timezone %q received %s",
			tellCommand.UserTimezone, tellCommand.ReceivedAt)
	}

	report := testWorkoutReport("workout-timezone-1")
	report.Timezone = ""
	report.Start = testNow.Add(3*time.Hour + 30*time.Minute)
	report.End = report.Start.Add(time.Hour)
	report.Duration = 3600
	result, err := env.devices.workouts.Submit(ctx, report)
	if err != nil {
		t.Fatal(err)
	}
	if workoutTask.TrainingDay.Date != "2026-12-24" || workoutTask.TrainingDay.Basis != DayFromUser {
		t.Fatalf("workout training day = %+v", workoutTask.TrainingDay)
	}
	if result.Receipt.TrainingDay.Date != workoutTask.TrainingDay.Date {
		t.Fatalf("receipt day = %+v, task day = %+v", result.Receipt.TrainingDay, workoutTask.TrainingDay)
	}
}
