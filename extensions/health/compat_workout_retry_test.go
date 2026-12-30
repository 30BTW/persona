package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
	"github.com/nwverse/persona-extensions/extensions/health/internal/healthtest"
)

// The phone drops a report for good on 400, so only a report that arrived whole and is wrong gets it. Trouble of the
// server's own is 503: nothing is kept, no task is asked for, and the phone sends the report again.
func TestCompatWorkoutRefusesOnlyABadReport(t *testing.T) {
	broken := io.MultiReader(strings.NewReader(compatValidWorkoutBody()[:40]), iotest.ErrReader(io.ErrUnexpectedEOF))
	for name, tc := range map[string]struct {
		body   io.Reader
		lookUp error
		want   int
	}{
		"breaks off":      {body: broken, want: http.StatusServiceUnavailable},
		"receipts unread": {body: strings.NewReader(compatValidWorkoutBody()), lookUp: errors.New("store is away"), want: http.StatusServiceUnavailable},
		"too large":       {body: strings.NewReader(strings.Repeat(" ", compatWorkoutMaxBody+1)), want: http.StatusBadRequest},
		"wrong":           {body: strings.NewReader(`{"id":"bad"}`), want: http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			store, tasks := &unreadWorkoutStore{WorkoutStore: devices.NewMemoryStore(), err: tc.lookUp}, &compatTasks{}
			tasks.hook = func(devices.WorkoutTask) error { t.Error("asked for a task"); return nil }
			if code := uploadWorkoutTo(t, devices.Options{WorkoutStore: store, Tasks: tasks}, tc.body); code != tc.want {
				t.Fatalf("status %d, want %d", code, tc.want)
			}
			if page, err := store.ListWorkoutReceipts(t.Context(), devices.WorkoutReceiptQuery{Limit: 10}); err != nil || page.Total != 0 {
				t.Fatalf("receipts %+v err=%v", page, err)
			}
		})
	}
}

// unreadWorkoutStore cannot say whether a workout already has its receipt.
type unreadWorkoutStore struct {
	devices.WorkoutStore
	err error
}

func (s *unreadWorkoutStore) GetWorkoutReceipt(ctx context.Context, key string) (devices.WorkoutReceipt, bool, error) {
	if s.err != nil {
		return devices.WorkoutReceipt{}, false, s.err
	}
	return s.WorkoutStore.GetWorkoutReceipt(ctx, key)
}

func uploadWorkoutTo(t *testing.T, options devices.Options, body io.Reader) int {
	t.Helper()
	options.Clock = healthtest.NewClock(fixedNow)
	d, err := devices.New(options)
	if err != nil {
		t.Fatal(err)
	}
	return postWorkout(newService(Options{Clock: options.Clock, Devices: d}).compatHTTP(), body)
}

func postWorkout(handler http.Handler, body io.Reader) int {
	req := httptest.NewRequest(http.MethodPost, compatWorkoutsPath, body)
	req.Header.Set(compatMarker, "1")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec.Code
}

// The owner's time zone loaded when the extension started and does not now, as while its files are replaced. That is no
// fault of the report. Go reads ZONEINFO once per process, so the test runs itself again with it set.
func TestCompatWorkoutSurvivesAMissingUserZone(t *testing.T) {
	const child = "HEALTH_TEST_ZONE_CHILD"
	if os.Getenv(child) == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
		cmd.Env = append(os.Environ(), child+"=1", "ZONEINFO="+t.TempDir())
		if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "--- PASS: "+t.Name()) {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	// One zone at UTC: six counts (the last two are types and abbreviation bytes), its offset, and its name.
	zone := "TZif" + strings.Repeat("\x00", 16+16) + "\x00\x00\x00\x01\x00\x00\x00\x04" + "\x00\x00\x00\x00\x00\x00" + "TST\x00"
	path := filepath.Join(os.Getenv("ZONEINFO"), "Test_Zone")
	if err := os.WriteFile(path, []byte(zone), 0o600); err != nil {
		t.Fatal(err)
	}
	clock := healthtest.NewClock(fixedNow)
	d, err := devices.New(devices.Options{WorkoutStore: devices.NewMemoryStore(), Tasks: &compatTasks{}, Clock: clock, UserTimezone: "Test_Zone"})
	if err != nil {
		t.Fatal(err)
	}
	handler := newService(Options{Clock: clock, Devices: d}).compatHTTP()
	if err := os.Rename(path, path+".away"); err != nil {
		t.Fatal(err)
	}
	if code := postWorkout(handler, strings.NewReader(compatValidWorkoutBody())); code != http.StatusServiceUnavailable {
		t.Fatalf("without the zone = %d, want 503", code)
	}
	if err := os.Rename(path+".away", path); err != nil {
		t.Fatal(err)
	}
	if code := postWorkout(handler, strings.NewReader(compatValidWorkoutBody())); code != http.StatusOK {
		t.Fatalf("with the zone back = %d", code)
	}
}
