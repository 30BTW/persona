package devices

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/legacyio"
)

func convertDevices(t *rapid.T, input any) legacyio.DomainResult {
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	result, err := ConvertLegacy(raw)
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	return result
}

// convertReport sends one accepted workout as the Manager does, whose encoder writes <, > and & as six bytes each.
func convertReport(report []byte) (legacyio.DomainResult, error) {
	raw, err := json.Marshal(map[string]any{"installation_id": "install", "partial": true,
		"workouts": []map[string]any{{"workout_id": "w1", "accepted": true, "report": json.RawMessage(report)}}})
	if err != nil {
		return legacyio.DomainResult{}, err
	}
	return ConvertLegacy(raw)
}

// readImported puts converted records into the record store and reads the workout as the extension does.
func readImported(t *testing.T, result legacyio.DomainResult) WorkoutReceipt {
	t.Helper()
	store, hub := newDevicesRecordStoreHub(t)
	for _, op := range result.Ops {
		if len(op.Value) > ext.RecordValueBytes {
			t.Fatalf("%s/%s is %d bytes", op.Collection, op.Key, len(op.Value))
		}
		if hub.records[op.Collection] == nil {
			hub.records[op.Collection] = map[string]wire.StorageRecord{}
		}
		hub.records[op.Collection][op.Key] = wire.StorageRecord{Key: op.Key, Revision: "1", Seq: "1",
			SortKeyB64: base64.StdEncoding.EncodeToString(op.SortKey), DataB64: base64.StdEncoding.EncodeToString(op.Value)}
	}
	receipt, found, err := store.GetWorkoutReceipt(t.Context(), IdempotencyKey("w1"))
	if err != nil || !found {
		t.Fatalf("read the imported workout: found=%v err=%v", found, err)
	}
	return receipt
}

// A large report is read back byte for byte, up to the size the reader accepts, and is refused by name beyond it.
func TestLegacyLargeReportIsReadBack(t *testing.T) {
	sized := func(size int) []byte {
		const frame = `{"id":"w1","n":1.50e2,"t":""}`
		return []byte(frame[:len(frame)-2] + strings.Repeat("a", size-len(frame)) + `"}`)
	}
	for name, report := range map[string][]byte{
		// Six times its size in the request and in a record: too large for both limits unless it is put back first.
		"markup":           []byte(`{"id":"w1","t":"` + strings.Repeat("<&>\u2028", 60<<10) + `","k":"\\\u003c \\\\u003c"}`),
		"over one record":  sized(ext.RecordValueBytes + 1),
		"at the limit":     sized(1 << 20),
		"spaced at source": append(bytes.Replace(sized(1<<20), []byte(`,"n":`), []byte(" ,\n\t\"n\" : "), 1), ' '),
	} {
		t.Run(name, func(t *testing.T) {
			result, err := convertReport(report)
			if err != nil {
				t.Fatal(err)
			}
			var want bytes.Buffer
			if err := json.Compact(&want, bytes.Replace(report, []byte(`\\\u003c`), []byte(`\\<`), 1)); err != nil {
				t.Fatal(err)
			}
			if got := readImported(t, result).CompatRaw; !bytes.Equal(got, want.Bytes()) {
				t.Fatalf("report of %d bytes came back as %d", want.Len(), len(got))
			}
		})
	}
	// Around the size of one record the receipt holds the report itself, or its parts do, but never neither or both.
	for size := ext.RecordValueBytes - 400; size <= ext.RecordValueBytes; size += 25 {
		result, err := convertReport(sized(size))
		if err != nil {
			t.Fatal(err)
		}
		var receipt legacyWorkoutReceiptDTO
		for _, op := range result.Ops {
			if len(op.Value) > ext.RecordValueBytes {
				t.Fatalf("a report of %d bytes gave a record of %d", size, len(op.Value))
			}
			if op.Collection == recordCollectionWorkouts {
				if err := json.Unmarshal(op.Value, &receipt); err != nil {
					t.Fatal(err)
				}
			}
		}
		if inline := bytes.Equal(receipt.LegacyReport, sized(size)); inline != (receipt.RawParts == nil) || inline != (len(result.Ops) == 1) {
			t.Fatalf("a report of %d bytes: inline=%v parts=%v records=%d", size, inline, receipt.RawParts, len(result.Ops))
		}
	}
	result, err := convertReport(sized(1<<20 + 1))
	if !errors.Is(err, legacyio.ErrInvalidSource) || !strings.Contains(err.Error(), `"w1"`) || len(result.Ops) != 0 {
		t.Fatalf("a report over the limit gave %d records and %v", len(result.Ops), err)
	}
}

// Converting pages gives exactly the records of converting the whole domain at once.
func TestLegacyTellPagesEqualTheWholeDomain(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		count := rapid.IntRange(0, 12).Draw(t, "tells")
		at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		tells := make([]LegacyTell, count)
		for i := range tells {
			created := at.Add(time.Duration(rapid.IntRange(0, 3).Draw(t, "minute")) * time.Minute)
			tells[i] = LegacyTell{ID: fmt.Sprintf("tell_%02d", i), ClientID: fmt.Sprintf("client_%02d", i), CreatedAt: created,
				UpdatedAt: created, Status: rapid.SampledFrom([]string{"received", "delivered", "failed"}).Draw(t, "status"), Text: "x"}
		}
		whole := convertDevices(t, LegacyInput{InstallationID: "install", Tells: tells})

		ordered := append([]LegacyTell(nil), tells...)
		sortLegacyTells(ordered)
		order := map[string]int64{}
		for i, tell := range ordered {
			order[tell.ID] = int64(i + 1)
		}
		merged := map[string]legacyio.Op{}
		add := func(result legacyio.DomainResult) {
			for _, op := range result.Ops {
				merged[op.Collection+"/"+op.Key] = op
			}
		}
		for start := 0; start < count; {
			end := min(count, start+rapid.IntRange(1, 5).Draw(t, "page"))
			page := append([]LegacyTell(nil), tells[start:end]...)
			for i := range page {
				page[i].Order = order[page[i].ID]
			}
			add(convertDevices(t, LegacyInput{InstallationID: "install", Partial: true, Tells: page}))
			start = end
		}
		add(convertDevices(t, LegacyInput{InstallationID: "install", TellCount: int64(count)}))
		if len(merged) != len(whole.Ops) {
			t.Fatalf("pages gave %d records, the whole domain %d", len(merged), len(whole.Ops))
		}
		for _, op := range whole.Ops {
			if got := merged[op.Collection+"/"+op.Key]; !bytes.Equal(got.Value, op.Value) || !reflect.DeepEqual(got.SortKey, op.SortKey) {
				t.Fatalf("%s/%s differs between pages and the whole domain", op.Collection, op.Key)
			}
		}
	})
}
