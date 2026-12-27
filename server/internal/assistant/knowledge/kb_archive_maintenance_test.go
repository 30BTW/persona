package knowledge

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestParseKBArchiveMaintenance(t *testing.T) {
	cases := []struct {
		raw      string
		wantMode string
		paused   bool
		interval time.Duration
		wantErr  bool
	}{
		{raw: "", wantMode: "normal"},
		{raw: "normal", wantMode: "normal"},
		{raw: "ON", wantMode: "normal"},
		{raw: "true", wantMode: "normal"},
		{raw: "1", wantMode: "normal"},
		{raw: "pause", wantMode: "pause", paused: true},
		{raw: " PAUSED ", wantMode: "pause", paused: true},
		{raw: "off", wantMode: "pause", paused: true},
		{raw: "false", wantMode: "pause", paused: true},
		{raw: "0", wantMode: "pause", paused: true},
		{raw: "15m", wantMode: "15m0s", interval: 15 * time.Minute},
		{raw: "1h30m", wantMode: "1h30m0s", interval: 90 * time.Minute},
		{raw: "0s", wantMode: "normal", wantErr: true},
		{raw: "-5m", wantMode: "normal", wantErr: true},
		{raw: "invalid-mode", wantMode: "normal", wantErr: true},
	}
	for _, tc := range cases {
		got, err := parseKBArchiveMaintenance(tc.raw)
		if (err != nil) != tc.wantErr {
			t.Fatalf("parseKBArchiveMaintenance(%q): err=%v, wantErr=%v", tc.raw, err, tc.wantErr)
		}
		if got.mode != tc.wantMode || got.paused != tc.paused || got.interval != tc.interval {
			t.Fatalf("parseKBArchiveMaintenance(%q) = %+v, want mode=%q paused=%v interval=%v",
				tc.raw, got, tc.wantMode, tc.paused, tc.interval)
		}
	}
}

func TestKBArchiveLaneMaintenancePauseKeepsChatIngestion(t *testing.T) {
	t.Setenv(kbArchiveMaintenanceEnv, "pause")

	f := newFakeHub()
	baseAt := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Minute)
	f.answerApp(assistantwire.AppConnectors, assistantwire.ConnectorsArchives, func(json.RawMessage) (any, error) {
		return assistantwire.Archives{Archives: []assistantwire.ArchiveSource{{ID: "example", PollMS: time.Minute.Milliseconds()}}}, nil
	})
	f.answerApp(assistantwire.AppConnectors, assistantwire.ConnectorsChanges, func(raw json.RawMessage) (any, error) {
		var p struct {
			Cursor string `json:"cursor"`
		}
		_ = json.Unmarshal(raw, &p)
		switch p.Cursor {
		case "":
			return assistantwire.ChangesResult{
				Batches: []connectorwire.ChatBatch{{
					Chat: kbwire.SourceChat{ID: "room-alpha", Name: "Alice", Kind: "dm"},
					Messages: []kbwire.SourceMessage{{
						ID: "msg-1", SenderID: "alice", SenderName: "Alice", Type: "TEXT",
						Text: "First message while maintenance is paused", At: baseAt,
					}},
				}},
				Next: "cur-1",
			}, nil
		case "cur-1":
			return assistantwire.ChangesResult{
				Batches: []connectorwire.ChatBatch{{
					Chat: kbwire.SourceChat{ID: "room-alpha", Name: "Alice", Kind: "dm"},
					Messages: []kbwire.SourceMessage{{
						ID: "msg-2", SenderID: "bob", SenderName: "Bob", Type: "TEXT",
						Text: "Second message while maintenance is paused", At: baseAt.Add(time.Minute),
					}},
				}},
				Next: "cur-2",
			}, nil
		default:
			return assistantwire.ChangesResult{Next: p.Cursor}, nil
		}
	})

	s := newKBService(t, f)
	e := kbEng(t, s)
	e.Model = lanesModel{}
	ctx := context.Background()

	old := time.Now().Add(-time.Hour)
	if err := e.Store.PutChat(&kb.Chat{ID: "due-chat", Name: "Due Chat", Pending: 1, Created: old, LastAt: old}); err != nil {
		t.Fatal(err)
	}

	r := &Rounds{}
	scans := &kbScanMaintenance{}
	s.kbArchiveLane(ctx, e, r)
	s.kbMaintainScans(ctx, e, scans)

	// Maintenance was paused: startup passes and compression scan did not run.
	if s.kb.passed {
		t.Fatal("startup passes ran while maintenance was paused")
	}
	if !scans.compression.last.IsZero() {
		t.Fatal("compression/project scan ran while maintenance was paused")
	}
	if due, ok := e.Store.Chat("due-chat"); !ok || due.Pending != 1 {
		t.Fatalf("due-chat compressed while maintenance was paused: ok=%v pending=%d", ok, due.Pending)
	}

	// Chat ingestion still ran and archived batch 1.
	alphaID := kb.ChatID("example", "room-alpha")
	c1, ok := e.Store.Chat(alphaID)
	if !ok || c1.Messages != 1 {
		t.Fatalf("round 1 chat ingestion failed under pause: ok=%v chat=%+v", ok, c1)
	}

	// Make connector due again and run a second round while still paused.
	s.kb.mu.Lock()
	s.kb.archivedAt["example"] = time.Now().Add(-2 * time.Minute)
	s.kb.mu.Unlock()
	s.kbArchiveLane(ctx, e, r)
	s.kbMaintainScans(ctx, e, scans)

	c2, ok := e.Store.Chat(alphaID)
	if !ok || c2.Messages != 2 {
		t.Fatalf("round 2 chat ingestion failed under pause: ok=%v chat=%+v", ok, c2)
	}
	archived := e.Store.Since(alphaID, time.Time{}, 10000)
	if !strings.Contains(archived, "First message while maintenance is paused") ||
		!strings.Contains(archived, "Second message while maintenance is paused") {
		t.Fatalf("archived chat missing messages ingested under pause:\n%s", archived)
	}
	if s.kb.passed || !scans.compression.last.IsZero() {
		t.Fatalf("maintenance ran during second paused round: passed=%v scan=%v", s.kb.passed, scans.compression.last)
	}

	// Resume normal maintenance: startup passes and compression scan now run.
	t.Setenv(kbArchiveMaintenanceEnv, "normal")
	s.kbArchiveLane(ctx, e, r)
	s.kbMaintainScans(ctx, e, scans)
	if !s.kb.passed {
		t.Fatal("startup passes did not run after resuming normal maintenance")
	}
	if scans.compression.last.IsZero() {
		t.Fatal("compression scan did not run after resuming normal maintenance")
	}
	if due, ok := e.Store.Chat("due-chat"); !ok || due.Pending != 0 {
		t.Fatalf("due-chat was not compressed after resuming normal maintenance: ok=%v pending=%d", ok, due.Pending)
	}
}

func TestKBArchiveLaneMaintenanceThrottleIntervalKeepsChatIngestion(t *testing.T) {
	t.Setenv(kbArchiveMaintenanceEnv, "15m")

	f := newFakeHub()
	baseAt := time.Now().UTC().Add(-3 * time.Minute).Truncate(time.Minute)
	f.answerApp(assistantwire.AppConnectors, assistantwire.ConnectorsArchives, func(json.RawMessage) (any, error) {
		return assistantwire.Archives{Archives: []assistantwire.ArchiveSource{{ID: "example", PollMS: time.Minute.Milliseconds()}}}, nil
	})
	f.answerApp(assistantwire.AppConnectors, assistantwire.ConnectorsChanges, func(raw json.RawMessage) (any, error) {
		var p struct {
			Cursor string `json:"cursor"`
		}
		_ = json.Unmarshal(raw, &p)
		switch p.Cursor {
		case "":
			return assistantwire.ChangesResult{
				Batches: []connectorwire.ChatBatch{{
					Chat:     kbwire.SourceChat{ID: "room-beta", Name: "Bob", Kind: "dm"},
					Messages: []kbwire.SourceMessage{{ID: "m1", SenderID: "alice", SenderName: "Alice", Type: "TEXT", Text: "Batch one", At: baseAt}},
				}},
				Next: "1",
			}, nil
		case "1":
			return assistantwire.ChangesResult{
				Batches: []connectorwire.ChatBatch{{
					Chat:     kbwire.SourceChat{ID: "room-beta", Name: "Bob", Kind: "dm"},
					Messages: []kbwire.SourceMessage{{ID: "m2", SenderID: "bob", SenderName: "Bob", Type: "TEXT", Text: "Batch two", At: baseAt.Add(time.Minute)}},
				}},
				Next: "2",
			}, nil
		case "2":
			return assistantwire.ChangesResult{
				Batches: []connectorwire.ChatBatch{{
					Chat:     kbwire.SourceChat{ID: "room-beta", Name: "Bob", Kind: "dm"},
					Messages: []kbwire.SourceMessage{{ID: "m3", SenderID: "carol", SenderName: "Carol", Type: "TEXT", Text: "Batch three", At: baseAt.Add(2 * time.Minute)}},
				}},
				Next: "3",
			}, nil
		default:
			return assistantwire.ChangesResult{Next: p.Cursor}, nil
		}
	})

	s := newKBService(t, f)
	e := kbEng(t, s)
	e.Model = lanesModel{}
	ctx := context.Background()

	old := time.Now().Add(-time.Hour)
	var ids []string
	for i := range kbCompressMax + 1 {
		id := fmt.Sprintf("throttled-c%02d", i)
		ids = append(ids, id)
		if err := e.Store.PutChat(&kb.Chat{ID: id, Name: id, Pending: 1, Created: old, LastAt: old}); err != nil {
			t.Fatal(err)
		}
	}
	pendingCount := func() int {
		n := 0
		for _, id := range ids {
			c, ok := e.Store.Chat(id)
			if !ok {
				t.Fatalf("chat %s missing", id)
			}
			n += c.Pending
		}
		return n
	}

	r := &Rounds{}
	scans := &kbScanMaintenance{}
	betaID := kb.ChatID("example", "room-beta")

	// First pass: maintenance runs up to cap (1 chat left, scans.compression.more=true) and batch 1 is ingested.
	s.kbArchiveLane(ctx, e, r)
	s.kbMaintainScans(ctx, e, scans)
	if left := pendingCount(); left != 1 || !scans.compression.more || r.maintenanceAt.IsZero() {
		t.Fatalf("round 1: left=%d more=%v maintenanceAt=%v; want 1, true, non-zero", left, scans.compression.more, r.maintenanceAt)
	}
	if c, ok := e.Store.Chat(betaID); !ok || c.Messages != 1 {
		t.Fatalf("round 1 ingestion: ok=%v chat=%+v", ok, c)
	}

	// Second pass (within 15m): even though scans.compression.more=true, maintenance stays throttled while batch 2 is ingested.
	s.kb.mu.Lock()
	s.kb.archivedAt["example"] = time.Now().Add(-2 * time.Minute)
	s.kb.mu.Unlock()
	s.kbArchiveLane(ctx, e, r)
	s.kbMaintainScans(ctx, e, scans)
	if left := pendingCount(); left != 1 {
		t.Fatalf("round 2 ran maintenance before throttle interval elapsed: left=%d, want 1", left)
	}
	if c, ok := e.Store.Chat(betaID); !ok || c.Messages != 2 {
		t.Fatalf("round 2 ingestion failed while maintenance throttled: ok=%v chat=%+v", ok, c)
	}

	// Third pass (after 15m): maintenance resumes, finishes the remaining due chat, and batch 3 is ingested.
	r.maintenanceAt = r.maintenanceAt.Add(-16 * time.Minute)
	scans.last = scans.last.Add(-16 * time.Minute)
	s.kb.mu.Lock()
	s.kb.archivedAt["example"] = time.Now().Add(-2 * time.Minute)
	s.kb.mu.Unlock()
	s.kbArchiveLane(ctx, e, r)
	s.kbMaintainScans(ctx, e, scans)
	if left := pendingCount(); left != 0 || scans.compression.more {
		t.Fatalf("round 3 did not resume maintenance after interval: left=%d more=%v; want 0, false", left, scans.compression.more)
	}
	if c, ok := e.Store.Chat(betaID); !ok || c.Messages != 3 {
		t.Fatalf("round 3 ingestion: ok=%v chat=%+v", ok, c)
	}
}

func TestKBArchiveLaneMaintenanceInvalidEnvFallsBackAndLogsOnce(t *testing.T) {
	t.Setenv(kbArchiveMaintenanceEnv, "not-a-duration")

	f := newFakeHub()
	var (
		mu   sync.Mutex
		logs []string
	)
	f.logf = func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		logs = append(logs, fmt.Sprintf(format, args...))
	}
	s := newKBService(t, f)
	e := kbEng(t, s)
	e.Model = lanesModel{}
	ctx := context.Background()

	old := time.Now().Add(-time.Hour)
	if err := e.Store.PutChat(&kb.Chat{ID: "fallback-chat", Name: "Fallback Chat", Pending: 1, Created: old, LastAt: old}); err != nil {
		t.Fatal(err)
	}

	r := &Rounds{}
	scans := &kbScanMaintenance{}
	s.kbArchiveLane(ctx, e, r)
	s.kbMaintainScans(ctx, e, scans)
	s.kbArchiveLane(ctx, e, r)
	s.kbMaintainScans(ctx, e, scans)

	if c, ok := e.Store.Chat("fallback-chat"); !ok || c.Pending != 0 {
		t.Fatalf("invalid env did not fall back to normal maintenance: ok=%v pending=%d", ok, c.Pending)
	}
	mu.Lock()
	invalidCount := 0
	for _, line := range logs {
		if strings.Contains(line, "ignoring invalid "+kbArchiveMaintenanceEnv) {
			invalidCount++
		}
	}
	mu.Unlock()
	if invalidCount != 1 {
		t.Fatalf("invalid env warning logged %d times, want 1", invalidCount)
	}
}
