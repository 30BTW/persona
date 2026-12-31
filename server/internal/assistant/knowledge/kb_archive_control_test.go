package knowledge

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

const (
	maintenancePath = "/api/v1/kb/archive-maintenance"
	pauseBody       = `{"action":"pause","ttl_seconds":60,"reason":"disk pressure"}`
	resumeBody      = `{"action":"resume","reason":"pressure cleared"}`
)

type archiveFakeTimer struct {
	clock   *archiveFakeClock
	at      time.Time
	fn      func()
	stopped bool
}

func (t *archiveFakeTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	if t.stopped {
		return false
	}
	t.stopped = true
	return true
}

type archiveFakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*archiveFakeTimer
}

func (c *archiveFakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *archiveFakeClock) AfterFunc(d time.Duration, fn func()) archiveTimer {
	c.mu.Lock()
	defer c.mu.Unlock()
	timer := &archiveFakeTimer{clock: c, at: c.now.Add(d), fn: fn}
	c.timers = append(c.timers, timer)
	return timer
}

// Advance fires the timers due at the new time without a status request, so
// expiry is tested as an automatic transition rather than a lazy read cleanup.
func (c *archiveFakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var due []*archiveFakeTimer
	for _, timer := range c.timers {
		if !timer.stopped && !timer.at.After(c.now) {
			timer.stopped = true
			due = append(due, timer)
		}
	}
	c.mu.Unlock()
	for _, timer := range due {
		timer.fn()
	}
}

func maintenanceCall(c *Component, body string) *httptest.ResponseRecorder {
	method := http.MethodPost
	if body == "" {
		method = http.MethodGet
	}
	return selectionCall(c, method, maintenancePath, body, "full")
}

func maintenanceResult(t *testing.T, c *Component, body string) archiveStatus {
	t.Helper()
	w := maintenanceCall(c, body)
	var status archiveStatus
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &status) != nil {
		t.Fatalf("maintenance response: %d %s", w.Code, w.Body)
	}
	return status
}

func TestArchiveControlExpiresAndRenews(t *testing.T) {
	t.Setenv(kbArchiveMaintenanceEnv, "")
	f := newFakeHub()
	var logs strings.Builder
	f.logf = func(format string, args ...any) { fmt.Fprintf(&logs, format+"\n", args...) }
	c := newKBService(t, f)
	clock := &archiveFakeClock{now: time.Date(2026, time.December, 31, 12, 0, 0, 0, time.UTC)}
	c.archiveControl.now = clock.Now
	c.archiveControl.afterFunc = clock.AfterFunc
	t.Cleanup(c.archiveControl.stop)
	if got := maintenanceResult(t, c, ""); got.Paused || got.Source != "none" || got.Environment != "normal" || got.Action != "" {
		t.Fatalf("initial status: %+v", got)
	}
	start := clock.Now()
	end := start.Add(time.Minute).Format(time.RFC3339Nano)
	got := maintenanceResult(t, c, pauseBody)
	if !got.Paused || !got.RuntimePaused || got.Source != "runtime" || got.Remaining != 60 ||
		got.Expires != end || got.PausedAt != start.Format(time.RFC3339Nano) || got.Reason != "disk pressure" ||
		got.Action != "pause" || got.Actor != "hub" || got.LastActionAt != start.Format(time.RFC3339Nano) {
		t.Fatalf("pause: %+v", got)
	}
	clock.Advance(59500 * time.Millisecond)
	if got := maintenanceResult(t, c, ""); !got.Paused || got.Remaining != 1 {
		t.Fatalf("partial second: %+v", got)
	}
	renewedAt := clock.Now()
	maintenanceResult(t, c, `{"action":"pause","ttl_seconds":2,"reason":"renewed"}`)
	clock.Advance(time.Second)
	if got := maintenanceResult(t, c, ""); !got.Paused || got.Reason != "renewed" || got.Remaining != 1 ||
		got.PausedAt != renewedAt.Format(time.RFC3339Nano) || len(c.archiveControl.resume) != 0 {
		t.Fatalf("old deadline affected replacement: %+v", got)
	}
	clock.Advance(time.Second)
	if c.archiveControl.paused() || len(c.archiveControl.resume) != 1 {
		t.Fatal("expiry did not wake the loop without a status request")
	}
	expiredAt := clock.Now().Format(time.RFC3339Nano)
	if got := maintenanceResult(t, c, ""); got.Paused || got.Source != "none" || got.Action != "expire" ||
		got.Reason != "renewed" || got.PausedAt != "" || got.Expires != "" || got.Remaining != 0 ||
		got.LastActionAt != expiredAt {
		t.Fatalf("expired status: %+v", got)
	}
	<-c.archiveControl.resume
	maintenanceResult(t, c, pauseBody)
	if got := maintenanceResult(t, c, resumeBody); got.Paused || got.RuntimePaused || got.Source != "none" ||
		got.Remaining != 0 || got.PausedAt != "" || got.Expires != "" || got.Reason != "pressure cleared" ||
		got.Action != "resume" {
		t.Fatalf("early resume: %+v", got)
	}
	if got := maintenanceResult(t, c, resumeBody); got.Paused || got.Action != "resume" {
		t.Fatalf("idempotent resume: %+v", got)
	}
	clock.Advance(time.Minute)
	if got := maintenanceResult(t, c, ""); got.Action != "resume" || got.Paused {
		t.Fatalf("stale timer after resume: %+v", got)
	}
	if text := logs.String(); strings.Count(text, "event=archive_maintenance action=expire") != 1 ||
		!strings.Contains(text, `action=pause actor=hub ttl_seconds=60 reason="disk pressure"`) ||
		!strings.Contains(text, `action=resume actor=hub ttl_seconds=0 reason="pressure cleared"`) {
		t.Fatalf("unexpected audit events: %s", text)
	}
	if c.Current() != nil {
		t.Fatal("control requests opened the archive")
	}
}

func TestArchiveControlRejectsUnauthorizedOrInvalidChanges(t *testing.T) {
	c := newKBService(t, newFakeHub())
	for _, method := range []string{"GET", "POST"} {
		for _, roles := range [][]string{nil, {""}, {"answer"}, {"extension"}, {"full", "answer"}, {"unknown"}} {
			r := httptest.NewRequest(method, maintenancePath, strings.NewReader(pauseBody))
			for _, role := range roles {
				r.Header.Add(assistantwire.RoleHeader, role)
			}
			w := httptest.NewRecorder()
			serveHTTP(c, w, r)
			if w.Code != http.StatusForbidden {
				t.Errorf("%s roles %v: HTTP %d", method, roles, w.Code)
			}
		}
	}
	r := httptest.NewRequest(http.MethodPost, maintenancePath, strings.NewReader(pauseBody))
	r.Header.Set(assistantwire.RoleHeader, "full")
	r.Header.Set(assistantwire.ExtensionHeader, "example")
	w := httptest.NewRecorder()
	serveHTTP(c, w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("mixed relay credentials: HTTP %d", w.Code)
	}
	for _, body := range []string{
		`{}`, `null`, `[]`, `{"action":"pause","reason":"missing"}`,
		`{"action":"pause","ttl_seconds":0,"reason":"zero"}`, `{"action":"pause","ttl_seconds":-1,"reason":"negative"}`,
		`{"action":"pause","ttl_seconds":3601,"reason":"too long"}`, `{"action":"pause","ttl_seconds":1.5,"reason":"fraction"}`,
		`{"action":"pause","ttl_seconds":999999999999999999999,"reason":"overflow"}`,
		`{"action":"pause","ttl_seconds":1,"ttl_seconds":2,"reason":"duplicate"}`,
		`{"action":"pause","ttl_seconds":1,"reason":"invalid\nlabel"}`,
		`{"action":"resume","ttl_seconds":null,"reason":"unexpected"}`, `{"action":"reset","reason":"unknown"}`,
		`{"action":"resume","reason":"done","extra":true}`, pauseBody + "{}", strings.Repeat(" ", 1025) + pauseBody,
	} {
		if w := maintenanceCall(c, body); w.Code != http.StatusBadRequest && w.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("invalid request returned %d: %q", w.Code, body)
		}
	}
	if got := maintenanceResult(t, c, ""); got.Action != "" {
		t.Fatalf("rejected request changed status: %+v", got)
	}
	if got := maintenanceResult(t, c, `{"action":"pause","ttl_seconds":30}`); !got.Paused || got.Reason != "" {
		t.Fatalf("omitted optional reason was rejected: %+v", got)
	}
	if got := maintenanceResult(t, c, `{"action":"resume"}`); got.Paused || got.Reason != "" {
		t.Fatalf("resume without a reason failed: %+v", got)
	}
	if got := maintenanceResult(t, c, `{"action":"pause","ttl_seconds":3600,"reason":"planned work"}`); !got.Paused || got.Remaining <= 0 {
		t.Fatalf("maximum TTL rejected: %+v", got)
	}
}

func TestArchiveControlEnvironmentAndScanIsolation(t *testing.T) {
	t.Setenv(kbArchiveMaintenanceEnv, "15m")
	c := newKBService(t, newFakeHub())
	e := kbEng(t, c)
	ctx := t.Context()
	scan, done := c.archiveControl.scan(ctx)
	defer done()
	r, scans := &Rounds{}, &kbScanMaintenance{}
	if got := maintenanceResult(t, c, pauseBody); !got.Paused || got.Environment != "15m0s" {
		t.Fatalf("throttled pause: %+v", got)
	}
	if scan.Err() != context.Canceled || ctx.Err() != nil {
		t.Fatal("only the registered scan should be canceled")
	}
	other := newKBService(t, newFakeHub())
	if maintenanceResult(t, other, "").Paused {
		t.Fatal("pause leaked to another manager")
	}
	c.kbArchiveLane(ctx, e, r)
	c.kbMaintainScans(ctx, e, scans)
	if c.kb.passed || !r.maintenanceAt.IsZero() || !scans.last.IsZero() || !scans.summaries.IsZero() {
		t.Fatal("a paused round consumed startup work or a throttle interval")
	}
	maintenanceResult(t, c, resumeBody)
	if len(c.archiveControl.resume) == 0 {
		t.Fatal("early resume did not wake the loop")
	}
	c.kbArchiveLane(ctx, e, r)
	c.kbMaintainScans(ctx, e, scans)
	if !c.kb.passed || r.maintenanceAt.IsZero() || scans.last.IsZero() || scans.summaries.IsZero() {
		t.Fatal("due work did not resume")
	}
	last := scans.last
	maintenanceResult(t, c, pauseBody)
	maintenanceResult(t, c, resumeBody)
	c.kbMaintainScans(ctx, e, scans)
	if scans.last != last || c.kbArchiveMaintenanceAllowed(r, time.Now()) {
		t.Fatal("resume bypassed the original throttle")
	}
	t.Setenv(kbArchiveMaintenanceEnv, " OFF ")
	if got := maintenanceResult(t, c, pauseBody); !got.Paused || got.Source != "both" ||
		!got.RuntimePaused || !got.EnvironmentPaused || got.Environment != "pause" {
		t.Fatalf("runtime and environment pause: %+v", got)
	}
	if got := maintenanceResult(t, c, resumeBody); !got.Paused || got.Source != "env" ||
		got.RuntimePaused || !got.EnvironmentPaused || got.Remaining != 0 || got.Expires != "" ||
		got.EnvironmentWarning != "environment_pause_active" {
		t.Fatalf("resume overrode environment pause: %+v", got)
	}
	t.Setenv(kbArchiveMaintenanceEnv, "invalid")
	if got := maintenanceResult(t, c, ""); got.Paused || got.Source != "none" || got.Environment != "normal" {
		t.Fatalf("invalid environment: %+v", got)
	}
}

func TestArchiveControlConcurrentRequests(t *testing.T) {
	t.Setenv(kbArchiveMaintenanceEnv, "on")
	f := newFakeHub()
	f.logf = func(string, ...any) {}
	c := newKBService(t, f)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for j := range 24 {
				body := []string{"", pauseBody, resumeBody}[(i+j)%3]
				w := maintenanceCall(c, body)
				var got archiveStatus
				if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil ||
					got.Paused != (got.Remaining > 0) || got.Paused != (got.Expires != "") ||
					got.Paused != (got.Action == "pause") ||
					got.Paused != (got.RuntimePaused || got.EnvironmentPaused) ||
					got.Source != archivePauseSource(got.RuntimePaused, got.EnvironmentPaused) ||
					body == pauseBody && !got.Paused || body == resumeBody && got.Paused {
					t.Errorf("inconsistent maintenance response: %d %s", w.Code, w.Body)
					return
				}
				scan, done := c.archiveControl.scan(t.Context())
				_ = scan.Err()
				done()
				c.kbArchiveMaintenanceAllowed(&Rounds{}, time.Now())
			}
		})
	}
	wg.Wait()
	maintenanceResult(t, c, resumeBody)
	if c.archiveControl.paused() {
		t.Fatal("final resume lost")
	}
}

// Hold the control lock for the entire exercise. A request or scheduler that
// acquires it would fail the bounded completion check even with a short TTL.
func TestArchiveControlDoesNotBlockForegroundOrScheduling(t *testing.T) {
	t.Setenv(kbArchiveMaintenanceEnv, "normal")
	f := newFakeHub()
	f.answerApp(assistantwire.AppConnectors, assistantwire.ConnectorsArchives, func(json.RawMessage) (any, error) {
		return assistantwire.Archives{}, nil
	})
	c := newKBService(t, f)
	e := kbEng(t, c)
	maintenanceResult(t, c, pauseBody)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	c.archiveControl.mu.Lock()
	defer c.archiveControl.mu.Unlock()
	done := make(chan error, 1)
	go func() {
		lanes := c.LaneSet(&Rounds{})
		finished := map[string]bool{}
		for _, l := range lanes.lanes {
			l.due = l.name == "archive" || l.name == "chat-compression"
		}
		lanes.startDueAdmitted(func() bool { return c.kbPrepare(ctx, e) }, func(_ *Lane, running int) bool { return running < 2 },
			// Run the lane body directly: RunLane also checks the purge ledger and
			// model statistics, which are unrelated to this lock-isolation test.
			func(l *Lane) { l.run(ctx, e) })
		for range 2 {
			select {
			case l := <-lanes.done:
				finished[l.name] = true
				lanes.ended(l)
			case <-ctx.Done():
				done <- ctx.Err()
				return
			}
		}
		if !finished["archive"] || !finished["chat-compression"] || c.kb.passed {
			done <- fmt.Errorf("lane completion: %+v startupPassed=%v", finished, c.kb.passed)
			return
		}
		for _, tc := range []struct {
			method, path, body string
			code               int
			contains           string
		}{
			{"PUT", "/api/v1/kb/projects/orchard", `{"create":true,"op_id":"00000000-0000-4000-8000-000000000001","name":"Orchard","goal":"Prepare delivery"}`, 201, "orchard"},
			{"PUT", "/api/v1/kb/projects/orchard", `{"note":"Shipment ready"}`, 200, ""},
			{"GET", "/api/v1/kb/projects/orchard", "", 200, "Shipment ready"},
			{"GET", "/api/v1/kb-search?q=orchard", "", 200, "Orchard"},
		} {
			w := selectionCall(c, tc.method, tc.path, tc.body, "full")
			if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.contains) {
				done <- fmt.Errorf("%s %s: %d %s", tc.method, tc.path, w.Code, w.Body)
				return
			}
		}
		done <- nil
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("foreground or scheduling waited for the control lock")
	}
}

func TestArchiveControlYieldsBetweenChats(t *testing.T) {
	t.Setenv(kbArchiveMaintenanceEnv, "normal")
	c := newKBService(t, newFakeHub())
	e := kbEng(t, c)
	ctx := t.Context()
	at := time.Now().Add(-time.Hour).Truncate(time.Minute)
	for _, id := range []string{"first", "second"} {
		src := ConnectorSource{id: "example", connector: "example"}
		if n, err := e.Ingest(ctx, src, kb.SourceChat{ID: id, Name: id, Kind: "pr"}, []kb.SourceMessage{{
			ID: id, SenderID: "sender", SenderName: "Example", Type: "TEXT", Text: "Archive sample", At: at,
		}}); err != nil || n != 1 {
			t.Fatalf("ingest %s: %d %v", id, n, err)
		}
	}
	calls := 0
	if err := c.SetChatCompressor(ctx, chatCompressorFunc(func(ctx context.Context, _ prompts.KBCompressInput) (kbwire.ChatDigest, error) {
		calls++
		if calls == 1 {
			maintenanceResult(t, c, pauseBody)
			if ctx.Err() != nil {
				t.Fatal("pause interrupted an admitted write")
			}
		}
		return kbwire.ChatDigest{Summary: "Example summary"}, nil
	})); err != nil {
		t.Fatal(err)
	}
	scans := &kbScanMaintenance{}
	c.kbMaintainScans(ctx, e, scans)
	if calls != 1 || !scans.compression.more || !scans.projects.last.IsZero() {
		t.Fatalf("checkpoint: calls=%d more=%v projects=%v", calls, scans.compression.more, scans.projects.last)
	}
	maintenanceResult(t, c, resumeBody)
	c.kbMaintainScans(ctx, e, scans)
	if calls != 2 || scans.compression.more || scans.projects.last.IsZero() {
		t.Fatalf("resume: calls=%d more=%v projects=%v", calls, scans.compression.more, scans.projects.last)
	}
}

func TestArchiveControlYieldsBetweenItemSources(t *testing.T) {
	t.Setenv(kbArchiveMaintenanceEnv, "normal")
	f := newFakeHub()
	c := newKBService(t, f)
	e := kbEng(t, c)
	f.answerApp(assistantwire.AppConnectors, assistantwire.ConnectorsArchives, func(json.RawMessage) (any, error) {
		return assistantwire.Archives{Items: []string{"first", "second"}}, nil
	})
	reads := 0
	f.answerApp(assistantwire.AppConnectors, assistantwire.ConnectorsItems, func(json.RawMessage) (any, error) {
		reads++
		if reads == 1 {
			maintenanceResult(t, c, pauseBody)
		}
		return assistantwire.KBItems{}, nil
	})
	r := &Rounds{}
	c.kbArchiveLane(t.Context(), e, r)
	if reads != 1 || !r.items.IsZero() || !r.prune.IsZero() {
		t.Fatalf("interrupted pull: reads=%d items=%v prune=%v", reads, r.items, r.prune)
	}
	c.CollectItems(t.Context(), e, false)
	if reads != 3 {
		t.Fatal("explicit item collection was suppressed")
	}
	maintenanceResult(t, c, resumeBody)
	c.kbArchiveLane(t.Context(), e, r)
	if reads != 5 || r.items.IsZero() || r.prune.IsZero() {
		t.Fatalf("resumed pull: reads=%d items=%v prune=%v", reads, r.items, r.prune)
	}
}

func TestArchiveControlResumePreservesOtherSchedules(t *testing.T) {
	c := newKBService(t, newFakeHub())
	lanes := c.LaneSet(&Rounds{})
	for _, l := range lanes.lanes {
		l.due = l.name == "minutes"
		l.running = l.name == "archive"
	}
	lanes.resumeArchive()
	for _, l := range lanes.lanes {
		want := l.name == "archive" || l.name == "chat-compression" || l.name == "minutes"
		if l.due != want {
			t.Errorf("%s due=%v, want %v", l.name, l.due, want)
		}
	}
}

func TestArchiveControlShutdownStopsTimer(t *testing.T) {
	t.Setenv(kbArchiveMaintenanceEnv, "")
	synctest.Test(t, func(t *testing.T) {
		c := newKBService(t, newFakeHub())
		maintenanceResult(t, c, pauseBody)
		c.archiveControl.stop()
		if w := maintenanceCall(c, pauseBody); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("accepted command after stop: %d", w.Code)
		}
		<-time.After(2 * time.Minute)
		synctest.Wait()
		if len(c.archiveControl.resume) != 0 {
			t.Fatal("timer fired after shutdown")
		}
	})
}

type pauseProjectModel struct {
	pause func()
}

func (m pauseProjectModel) JSONMax(ctx context.Context, _, _ string, _ int, _ any) error {
	m.pause()
	return ctx.Err()
}

func TestArchiveControlInterruptedProjectRemainsDue(t *testing.T) {
	t.Setenv(kbArchiveMaintenanceEnv, "normal")
	c := newKBService(t, newFakeHub())
	e := kbEng(t, c)
	if err := e.Store.PutProject(&kb.Project{Slug: "sample", Name: "Sample", Status: "active", Dirty: true}); err != nil {
		t.Fatal(err)
	}
	e.ModelFor = nil
	e.Model = pauseProjectModel{pause: func() { maintenanceResult(t, c, pauseBody) }}
	scans := &kbProjectScans{}
	c.kbProjectUpkeep(t.Context(), e, scans)
	p, ok := e.Store.Project("sample")
	if !ok || !p.Dirty || !scans.last.IsZero() || !scans.links.IsZero() || !c.archiveControl.paused() {
		t.Fatalf("interrupted project did not stay due: %+v", p)
	}
	e.Model = projectSourceModel{}
	maintenanceResult(t, c, resumeBody)
	c.kbProjectUpkeep(t.Context(), e, scans)
	if p, ok := e.Store.Project("sample"); !ok || p.Dirty || scans.last.IsZero() {
		t.Fatalf("resume failed to retry the project: %+v", p)
	}
}
