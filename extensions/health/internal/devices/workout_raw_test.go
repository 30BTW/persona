package devices

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
)

func TestRecordStoreWorkoutRawChunksAndReplaysExactly(t *testing.T) {
	ctx := context.Background()
	store, hub := newDevicesRecordStoreHub(t)
	raw := json.RawMessage(`{"id":"00000000-0000-4000-8000-000000000012","future":"` +
		strings.Repeat("x", 200<<10) + `"}`)
	receipt := WorkoutReceipt{
		Key: "workout-large-raw", WorkoutID: "00000000-0000-4000-8000-000000000012",
		TaskID: "workout-00000000-0000-4000-8000-000000000012", CompatRaw: raw,
	}
	saved, created, err := store.SaveWorkoutReceipt(ctx, receipt)
	if err != nil || !created {
		t.Fatalf("save large receipt: created=%v err=%v", created, err)
	}

	hub.mu.Lock()
	partCount := len(hub.records[recordCollectionWorkoutParts])
	for _, collection := range []string{recordCollectionWorkouts, recordCollectionWorkoutParts} {
		for key, record := range hub.records[collection] {
			data, err := base64.StdEncoding.DecodeString(record.DataB64)
			if err != nil {
				hub.mu.Unlock()
				t.Fatal(err)
			}
			if len(data) > ext.RecordValueBytes {
				hub.mu.Unlock()
				t.Fatalf("%s/%s value = %d bytes, cap %d", collection, key, len(data), ext.RecordValueBytes)
			}
		}
	}
	hub.mu.Unlock()
	if partCount < 3 {
		t.Fatalf("large raw produced %d chunks, want multiple", partCount)
	}

	got, found, err := store.GetWorkoutReceipt(ctx, receipt.Key)
	if err != nil || !found || string(got.CompatRaw) != string(raw) {
		t.Fatalf("restored raw differs: found=%v err=%v got=%d want=%d", found, err, len(got.CompatRaw), len(raw))
	}
	replay, created, err := store.SaveWorkoutReceipt(ctx, receipt)
	if err != nil || created || string(replay.CompatRaw) != string(raw) {
		t.Fatalf("idempotent replay: created=%v err=%v raw=%d", created, err, len(replay.CompatRaw))
	}
	if saved.TaskID != receipt.TaskID {
		t.Fatalf("saved task = %q, want %q", saved.TaskID, receipt.TaskID)
	}
}
