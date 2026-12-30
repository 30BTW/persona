package meeting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const no = "123456789"

type probe struct {
	t                          *testing.T
	dir                        string
	at                         time.Time
	event                      string
	bot                        store.BotConfig
	c                          *feishu.Client
	m                          *Manager
	stop                       context.CancelFunc
	count, polls               atomic.Int32
	leaves                     atomic.Int32
	refuse, ended              atomic.Bool
	unknown, secondUnknown     atomic.Bool
	timeout                    atomic.Bool
	gate, resume               chan struct{}
	leaveStarted, leaveRelease chan struct{}
}

func setupProbe(t *testing.T) *probe {
	return setupCalendarProbe(t, false)
}

func setupCalendarProbe(t *testing.T, twoMeetings bool) *probe {
	p := &probe{t: t, dir: t.TempDir(), at: time.Date(2026, 12, 1, 23, 50, 0, 0, time.UTC), event: "e1", bot: store.BotConfig{ID: "a", Enabled: true, Meeting: store.MeetingConfig{AutoJoin: true, CalendarUserToken: "fixture"}}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch {
		case strings.HasSuffix(path, "/internal"):
			fmt.Fprint(w, `{"code":0,"tenant_access_token":"fixture","expire":7200}`)
		case strings.HasSuffix(path, "/primary"):
			fmt.Fprint(w, `{"code":0,"data":{"calendars":[{"calendar":{"calendar_id":"cal"}}]}}`)
		case strings.HasSuffix(path, "/instance_view"):
			item := func(event, number string) string {
				return fmt.Sprintf(`{"event_id":%q,"summary":"fixture","start_time":{"timestamp":"%d"},"end_time":{"timestamp":"%d"},"vchat":{"meeting_url":%q}}`, event, p.at.Unix(), p.at.Unix()+600, number)
			}
			items := item(p.event, no)
			if twoMeetings {
				items += "," + item("e2", "222333444")
			}
			fmt.Fprintf(w, `{"code":0,"data":{"items":[%s]}}`, items)
		case strings.HasSuffix(path, "/join"):
			n := p.count.Add(1)
			if p.gate != nil && n == 1 {
				close(p.gate)
				<-p.resume
			}
			if p.timeout.Load() {
				w.WriteHeader(http.StatusRequestTimeout)
				fmt.Fprint(w, `{"code":121014}`)
				return
			}
			if p.unknown.Load() {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			if p.refuse.Load() {
				fmt.Fprint(w, `{"code":121014,"msg":"not started"}`)
				return
			}
			if twoMeetings {
				var body struct {
					Identify struct {
						Number string `json:"meeting_no"`
					} `json:"join_identify"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if body.Identify.Number == "222333444" {
					if p.secondUnknown.Load() {
						http.Error(w, "unavailable", http.StatusServiceUnavailable)
						return
					}
					fmt.Fprint(w, `{"code":0,"data":{"meeting_id":"9999999999"}}`)
					return
				}
			}
			fmt.Fprint(w, `{"code":0,"data":{"meeting_id":"9876543210"}}`)
		case strings.HasPrefix(path, "/open-apis/vc/v1/meetings/"):
			fmt.Fprint(w, `{"code":0,"data":{"participants":[{"is_bot":false}]}}`)
		case strings.HasSuffix(path, "/events"):
			p.polls.Add(1)
			if p.ended.Load() {
				fmt.Fprint(w, `{"code":0,"data":{"status":3}}`)
				return
			}
			fmt.Fprint(w, `{"code":0,"data":{}}`)
		case strings.HasSuffix(path, "/leave"):
			if p.leaves.Add(1) == 1 && p.leaveStarted != nil {
				close(p.leaveStarted)
				<-p.leaveRelease
			}
			fmt.Fprint(w, `{"code":0,"data":{}}`)
		case path == "/":
			// Local port probes hit the fixture; the client never requests this.
			http.NotFound(w, r)
		default:
			t.Errorf("unexpected path %s", path)
			http.Error(w, "unexpected", 400)
		}
	}))
	t.Cleanup(srv.Close)
	p.c = feishu.NewClient("fixture", "fixture", "").WithBaseURL(srv.URL)
	p.boot()
	t.Cleanup(func() { p.shutdown() })
	return p
}
func (p *probe) idle() {
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		p.m.mu.Lock()
		n := len(p.m.activeByBot)
		p.m.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	p.t.Fatal("watch still running")
}
func (p *probe) shutdown() {
	if p.stop != nil {
		p.stop()
		p.idle()
	}
}
func (p *probe) boot() {
	p.shutdown()
	st, err := store.Open(p.dir)
	if err != nil {
		p.t.Fatal(err)
	}
	p.m = NewManager(st, nil, nil)
	p.m.now = func() time.Time { return p.at }
	p.m.pollInterval = time.Hour
	p.m.pollEndConfirmDelay = time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	p.stop = cancel
	p.m.SetShutdownContext(ctx)
}
func (p *probe) client(store.BotConfig) *feishu.Client { return p.c }
func (p *probe) scan(b ...store.BotConfig) int {
	if len(b) == 0 {
		b = []store.BotConfig{p.bot}
	}
	s := p.m.ScanAutoJoinWithSummary(context.Background(), b, p.client)
	if s.ScannedBots != len(b) || len(s.AuthErrorBots) > 0 {
		p.t.Errorf("scan %+v", s)
	}
	return s.Joined
}
func (p *probe) check(got, want int) {
	p.t.Helper()
	if got != want {
		p.t.Errorf("got %d want %d (join calls=%d)", got, want, p.count.Load())
	}
}
func (p *probe) push() {
	p.ended.Store(true)
	p.m.OnMeetingEnded("9876543210")
	p.idle()
	p.reason("event:vc.bot.meeting_ended_v1")
	p.ended.Store(false)
}
func (p *probe) reason(s string) {
	r := p.m.store.ListMeetings("a")
	if len(r) == 0 || r[0].Status != "ended" || r[0].EndReason != s {
		p.t.Fatalf("expected ended %q, records=%+v", s, r)
	}
}
func (p *probe) save(r store.MeetingRecord) {
	if err := p.m.store.SaveMeeting(r); err != nil {
		p.t.Fatal(err)
	}
}
func (p *probe) old(id, event, why string) {
	p.save(store.MeetingRecord{ID: id, BotID: "a", MeetingID: "9876543210", MeetingNo: no, JoinedAt: p.at, EndedAt: p.at.Add(time.Minute), Status: "ended", CalendarEventID: event, EndReason: why})
}
func (p *probe) recover() int {
	return p.m.RecoverActiveMeetings(p.m.currentShutdownContext(), []store.BotConfig{p.bot}, p.client)
}

// TestReviewCrash verifies the new write-ahead attempt ledger: when the process
// dies after the join RPC but before the MeetingRecord is saved, the persisted
// attempt counts as an unknown outcome. On disk that is identical to a refused
// join whose refund could not be saved, so both get one retry and then stop.
func TestReviewCrash(t *testing.T) {
	p := setupProbe(t)
	func() {
		defer func() {
			if recover() != "cut" {
				t.Fatal("missed cut")
			}
		}()
		p.m.now = func() time.Time {
			if p.count.Load() == 1 {
				panic("cut")
			}
			return p.at
		}
		p.scan()
	}()
	// One join request happened; the ledger consumed exactly one attempt.
	p.check(int(p.count.Load()), 1)
	p.boot()
	p.check(len(p.m.store.ListMeetings("")), 0)
	p.check(p.recover(), 0)
	p.unknown.Store(true)
	for range 3 {
		p.check(p.scan(), 0)
		p.boot()
	}
	p.check(int(p.count.Load()), 2)
}
func TestReviewSaveError(t *testing.T) {
	p := setupProbe(t)
	statePath := filepath.Join(p.dir, "state.json")
	// Block the rename destination during each scan. Remove the directory
	// before reopening the store so the restart sees the original empty state.
	for i := 0; i < 2; i++ {
		if err := os.Mkdir(statePath, 0700); err != nil {
			t.Fatal(err)
		}
		p.check(p.scan(), 0)
		p.check(int(p.count.Load()), 0)
		if err := os.Remove(statePath); err != nil {
			t.Fatal(err)
		}
		p.boot()
		p.check(len(p.m.store.ListMeetings("")), 0)
	}
	// Once persistence works, the first scan joins exactly once.
	p.check(p.scan(), 1)
	p.check(int(p.count.Load()), 1)
}
func TestReviewCloseOccurrence(t *testing.T) {
	p := setupProbe(t)
	p.check(p.scan(), 1)
	p.push()
	p.at = p.at.Add(20 * time.Minute)
	p.event = "e2"
	p.boot()
	p.check(p.scan(), 1)
}
func TestReviewWeekly(t *testing.T) {
	p := setupProbe(t)
	p.check(p.scan(), 1)
	p.push()
	// A week later the recurring series reuses the event id but is a new
	// occurrence: the scan must join it despite the process-local seen set.
	p.at = p.at.Add(7 * 24 * time.Hour)
	p.check(p.scan(), 1)
	// After restart the active occurrence is recovered from the persisted
	// MeetingRecord/ledger; the scan must not issue another join request.
	p.boot()
	p.check(p.recover(), 1)
	p.check(p.scan(), 0)
	p.check(int(p.count.Load()), 2)
}
func TestReviewLeave(t *testing.T) {
	p := setupProbe(t)
	p.check(p.scan(), 1)
	if err := p.m.Leave(context.Background(), "a", ""); err != nil {
		t.Fatal(err)
	}
	p.idle()
	p.reason("manual_leave")
	p.boot()
	p.check(p.scan(), 0)
	if _, err := p.m.JoinByNumber(context.Background(), p.bot, p.c, no, "", "fixture"); err != nil {
		t.Fatal(err)
	}
	p.check(int(p.count.Load()), 2)
}
func TestReviewRetry(t *testing.T) {
	p := setupProbe(t)
	p.refuse.Store(true)
	p.check(p.scan(), 0)
	p.boot()
	if r := p.m.store.ListMeetings(""); len(r) != 1 || r[0].Status != "failed" {
		t.Fatal(r)
	}
	p.refuse.Store(false)
	p.check(p.scan(), 1)
	p.push()
	p.boot()
	p.check(p.scan(), 0)
	p.check(int(p.count.Load()), 2)
}
func TestReviewCap(t *testing.T) {
	p := setupProbe(t)
	p.check(p.scan(), 1)
	p.ended.Store(true)
	p.boot()
	p.check(p.recover(), 1)
	p.idle()
	p.reason("poll:meeting_status_ended")
	p.boot()
	p.check(p.scan(), 0)
	p.check(int(p.count.Load()), 1)
	p.check(int(p.polls.Load()), 3)
	p.ended.Store(false)
	if _, err := p.m.JoinByNumber(context.Background(), p.bot, p.c, no, "", "manual"); err != nil {
		t.Fatal(err)
	}
}

func (p *probe) exhaustUnknownAttempts() {
	p.unknown.Store(true)
	for i := 0; i < 2; i++ {
		p.check(p.scan(), 0)
		p.boot()
	}
	p.unknown.Store(false)
	p.check(p.scan(), 0)
	p.check(int(p.count.Load()), 2)
}

func TestReviewEmptyID(t *testing.T) {
	p := setupProbe(t)
	p.event = ""
	p.exhaustUnknownAttempts()
}
func TestReviewLegacy(t *testing.T) {
	p := setupProbe(t)
	raw := `{"meetings":[{"id":"mt_abc123","bot_id":"a","meeting_id":"9876543210","meeting_no":"123456789","joined_at":"2026-12-01T23:47:00Z","ended_at":"2026-12-01T23:48:00Z","status":"ended"},{"id":"mt_abc124","bot_id":"a","meeting_id":"9876543210","meeting_no":"123456789","joined_at":"2026-12-01T23:48:00Z","ended_at":"2026-12-01T23:49:00Z","status":"ended"}]}`
	if err := os.WriteFile(filepath.Join(p.dir, "state.json"), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	p.at = p.at.Add(-3 * time.Minute)
	p.boot()
	p.m.now = func() time.Time { return p.at.Add(4 * time.Minute) }
	p.check(len(p.m.store.ListMeetings("")), 2)
	p.check(p.scan(), 1)
	p.ended.Store(true)
	p.boot()
	p.m.now = func() time.Time { return p.at.Add(5 * time.Minute) }
	p.check(p.recover(), 1)
	p.idle()
	p.reason("poll:meeting_status_ended")
	p.boot()
	p.m.now = func() time.Time { return p.at.Add(6 * time.Minute) }
	p.check(p.scan(), 0)
}
func TestReviewEvict(t *testing.T) {
	p := setupProbe(t)
	p.check(p.scan(), 1)
	p.push()
	for i := 0; i < 99; i++ {
		p.save(store.MeetingRecord{ID: store.NewID("mt"), BotID: "b", Status: "failed", JoinedAt: p.at})
	}
	p.boot()
	p.check(p.scan(), 0)
	p.save(store.MeetingRecord{ID: store.NewID("mt"), BotID: "b", Status: "failed", JoinedAt: p.at})
	p.boot()
	p.check(len(p.m.store.ListMeetings("")), 100)
	p.check(len(p.m.store.ListMeetings("a")), 0)
	p.check(p.scan(), 0)
}
func TestReviewParallel(t *testing.T) {
	p := setupProbe(t)
	p.gate = make(chan struct{})
	p.resume = make(chan struct{})
	done := make(chan int, 1)
	go func() { done <- p.scan() }()
	select {
	case <-p.gate:
	case <-time.After(2 * time.Second):
		close(p.resume)
		t.Fatal("join not reached")
	}
	b := p.bot
	b.ID = "b"
	p.check(p.scan(p.bot, b), 0)
	close(p.resume)
	p.check(<-done, 1)
	p.check(int(p.count.Load()), 1)
}
func TestReviewRecover(t *testing.T) {
	p := setupProbe(t)
	p.check(p.scan(), 1)
	p.boot()
	start := make(chan struct{})
	release := make(chan struct{})
	done := make(chan int, 1)
	go func() {
		done <- p.m.RecoverActiveMeetings(p.m.currentShutdownContext(), []store.BotConfig{p.bot}, func(store.BotConfig) *feishu.Client { close(start); <-release; return p.c })
	}()
	select {
	case <-start:
	case <-time.After(2 * time.Second):
		t.Fatal("recovery not reached")
	}
	p.check(p.scan(), 0)
	close(release)
	p.check(<-done, 1)
	p.check(p.scan(), 0)
	p.check(int(p.count.Load()), 1)
}
func TestReviewOtherBot(t *testing.T) {
	p := setupProbe(t)
	p.check(p.scan(), 1)
	p.boot()
	b := p.bot
	b.ID = "b"
	start := make(chan struct{})
	release := make(chan struct{})
	done := make(chan int, 1)
	go func() {
		done <- p.m.RecoverActiveMeetings(p.m.currentShutdownContext(), []store.BotConfig{p.bot, b}, func(store.BotConfig) *feishu.Client { close(start); <-release; return p.c })
	}()
	select {
	case <-start:
	case <-time.After(2 * time.Second):
		t.Fatal("recovery not reached")
	}
	got := p.scan(p.bot, b)
	close(release)
	n := <-done
	r := p.m.store.ListMeetings("a")[0]
	t.Logf("a=%s reason=%s", r.Status, r.EndReason)
	p.check(got, 0)
	p.check(n, 1)
	p.check(int(p.count.Load()), 1)
}
func TestReviewReschedule(t *testing.T) {
	p := setupProbe(t)
	p.check(p.scan(), 1)
	if err := p.m.Leave(context.Background(), "a", ""); err != nil {
		t.Fatal(err)
	}
	p.idle()
	p.reason("manual_leave")
	p.at = p.at.Add(31 * time.Minute)
	p.boot()
	t.Logf("moved join=%d", p.scan())
}
func TestReviewPollOnly(t *testing.T) {
	p := setupProbe(t)
	p.check(p.scan(), 1)
	p.ended.Store(true)
	p.boot()
	p.check(p.recover(), 1)
	p.idle()
	p.reason("poll:meeting_status_ended")
	p.ended.Store(false)
	p.boot()
	p.check(p.scan(), 0)
	p.check(p.scan(), 0)
	p.check(int(p.count.Load()), 1)
}

// TestReviewLeaveLoss verifies leave intent is persisted before the leave API
// and lives in the independent ledger, so losing/evicting MeetingRecords cannot
// make a restarted scan undo an explicit leave.
func TestReviewLeaveLoss(t *testing.T) {
	p := setupProbe(t)
	p.check(p.scan(), 1)
	statePath := filepath.Join(p.dir, "state.json")
	saved := filepath.Join(p.dir, "saved-state")
	if err := os.Rename(statePath, saved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(statePath, 0700); err != nil {
		t.Fatal(err)
	}
	// Persistence broken: Leave reports failure instead of pretending success and
	// must not have called the leave API.
	if err := p.m.Leave(context.Background(), "a", ""); err == nil {
		t.Fatal("expected Leave error when leave intent cannot be persisted")
	}
	p.check(int(p.leaves.Load()), 0)
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(saved, statePath); err != nil {
		t.Fatal(err)
	}
	// Storage recovered: explicit leave persists the intent and completes.
	if err := p.m.Leave(context.Background(), "a", ""); err != nil {
		t.Fatal(err)
	}
	p.idle()
	p.reason("manual_leave")

	// Simulate MeetingRecord loss/eviction while the compact ledger survives.
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]any
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	state["meetings"] = []any{}
	out, _ := json.Marshal(state)
	if err := os.WriteFile(statePath, out, 0600); err != nil {
		t.Fatal(err)
	}

	p.boot()
	p.check(p.scan(), 0)
	p.check(int(p.count.Load()), 1)
}

// Snapshot the durable state while the sole finalizer is blocked in the leave RPC.
func testCalendarCrashDuringLeave(t *testing.T, manual bool) {
	p := setupProbe(t)
	p.leaveStarted, p.leaveRelease = make(chan struct{}), make(chan struct{})
	p.check(p.scan(), 1)
	done := make(chan error, 1)
	if manual {
		go func() { done <- p.m.Leave(context.Background(), p.bot.ID, no) }()
	} else {
		p.ended.Store(true)
		p.m.OnMeetingEnded("9876543210")
	}
	select {
	case <-p.leaveStarted:
	case <-time.After(5 * time.Second):
		close(p.leaveRelease)
		t.Fatal("leave RPC was not reached")
	}
	raw, err := os.ReadFile(filepath.Join(p.dir, "state.json"))
	close(p.leaveRelease)
	if err != nil {
		t.Fatal(err)
	}
	if manual {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	p.idle()
	p.check(int(p.leaves.Load()), 1)
	p.dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(p.dir, "state.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	p.ended.Store(false)
	p.boot()
	p.check(p.recover(), 0)
	if manual {
		p.check(int(p.leaves.Load()), 2)
	} else {
		p.check(int(p.leaves.Load()), 1)
	}
	p.check(p.scan(), 0)
	p.check(int(p.count.Load()), 1)
	p.boot()
	p.check(p.scan(), 0)
}

func TestReviewLeaveCut(t *testing.T)          { testCalendarCrashDuringLeave(t, true) }
func TestCalendarConfirmedEndCut(t *testing.T) { testCalendarCrashDuringLeave(t, false) }

func (p *probe) assertActiveDecision() {
	p.t.Helper()
	rec, ok := p.m.store.GetAutoJoinRecord(autoJoinKey(p.bot.ID, p.event, no, p.at))
	if !ok || rec.Left || rec.DefinitiveEnd || rec.LastStatus != "active" {
		p.t.Fatalf("unexpected terminal decision: %+v", rec)
	}
}

func TestCalendarDisprovedPushAndStaleLeave(t *testing.T) {
	p := setupProbe(t)
	p.check(p.scan(), 1)
	token, ok := p.m.LeaseToken(p.bot.ID, no)
	if !ok || !p.m.OnMeetingEndedLease(token) {
		t.Fatal("expected a valid end signal")
	}
	waitUntil(t, 3*time.Second, func() bool {
		p.m.mu.Lock()
		sess := p.m.activeByMeeting[no]
		p.m.mu.Unlock()
		if sess == nil || p.polls.Load() == 0 {
			return false
		}
		pending, _, _, _ := sess.endingState()
		return !pending
	})
	p.boot()
	p.assertActiveDecision()
	p.check(p.recover(), 1)
	if err := p.m.LeaveLease(context.Background(), token); !errors.Is(err, errStaleMeetingLease) {
		t.Fatalf("expected stale lease, got %v", err)
	}
	p.check(int(p.leaves.Load()), 0)
	p.boot()
	p.assertActiveDecision()
	p.check(p.recover(), 1)
	p.check(p.scan(), 0)
	p.check(int(p.count.Load()), 1)
}

func TestReviewSameBotNewMeeting(t *testing.T) {
	p := setupProbe(t)
	p.save(store.MeetingRecord{ID: store.NewID("mt"), BotID: "a", MeetingID: "9999999999", MeetingNo: "222333444", JoinedAt: p.at.Add(-time.Hour), Status: "active", CalendarEventID: "old"})
	p.boot()
	start := make(chan struct{})
	release := make(chan struct{})
	done := make(chan int, 1)
	go func() {
		done <- p.m.RecoverActiveMeetings(p.m.currentShutdownContext(), []store.BotConfig{p.bot}, func(store.BotConfig) *feishu.Client { close(start); <-release; return p.c })
	}()
	select {
	case <-start:
	case <-time.After(2 * time.Second):
		t.Fatal("recovery not reached")
	}
	// While recovery is registering the older active meeting, the scan must not
	// join the new calendar occurrence; the old session stays active and is not
	// converged as a duplicate.
	got := p.scan()
	close(release)
	n := <-done
	recs := p.m.store.ListMeetings("a")
	if len(recs) != 1 {
		t.Fatalf("expected only the recovered meeting record, got %d: %+v", len(recs), recs)
	}
	r := recs[0]
	t.Logf("old=%s reason=%s", r.Status, r.EndReason)
	if r.Status != "active" || r.EndReason == "recover_stale:duplicate" {
		t.Fatalf("old meeting must stay active after blocked scan, got %s/%s", r.Status, r.EndReason)
	}
	p.check(got, 0)
	p.check(n, 1)
	// Once recovery finishes, a different meeting on the same bot is eligible.
	p.check(p.scan(), 1)
	p.check(len(p.m.ActiveMeetings(p.bot.ID)), 2)
	p.check(p.scan(), 0)
	p.check(int(p.count.Load()), 1)
}
func TestReviewFar(t *testing.T) {
	p := setupProbe(t)
	p.check(p.scan(), 1)
	p.push()
	p.at = p.at.Add(31 * time.Minute)
	p.event = "e2"
	p.boot()
	p.check(p.scan(), 1)
}
func TestReviewBudgetEvicted(t *testing.T) {
	p := setupProbe(t)
	p.exhaustUnknownAttempts()
	for i := 0; i < 99; i++ {
		p.save(store.MeetingRecord{ID: store.NewID("mt"), BotID: "b", Status: "failed", JoinedAt: p.at})
	}
	p.boot()
	p.check(len(p.m.store.ListMeetings("a")), 1)
	p.check(p.scan(), 0)
}
func TestReviewActiveEvict(t *testing.T) {
	p := setupProbe(t)
	p.check(p.scan(), 1)
	for i := 0; i < 101; i++ {
		p.save(store.MeetingRecord{ID: store.NewID("mt"), BotID: "b", Status: "failed", JoinedAt: p.at})
	}
	p.boot()
	p.check(len(p.m.store.ListMeetings("a")), 1)
	p.check(p.recover(), 1)
	p.check(p.scan(), 0)
}
func TestReviewLostRejoin(t *testing.T) {
	p := setupProbe(t)
	p.unknown.Store(true)
	p.check(p.scan(), 0)
	p.unknown.Store(false)
	p.boot()
	func() {
		defer func() {
			if recover() != "cut" {
				t.Fatal("cut missed")
			}
		}()
		p.m.now = func() time.Time {
			if p.count.Load() == 2 {
				panic("cut")
			}
			return p.at
		}
		p.scan()
	}()
	p.boot()
	p.check(len(p.m.store.ListMeetings("a")), 1)
	p.check(p.recover(), 0)
	p.check(p.scan(), 0)
	p.check(int(p.count.Load()), 2)
}
func TestReviewReusedOnRestart(t *testing.T) {
	p := setupProbe(t)
	p.check(p.scan(), 1)
	p.push()
	p.at = p.at.Add(7 * 24 * time.Hour)
	p.boot()
	p.check(p.scan(), 1)
}

// TestReviewActiveLedgerBlocksRepeatScan verifies a successful join leaves the
// ledger in an active state that blocks the next scan even before the in-memory
// session map is consulted, keeping attempts=1 rather than churning to failed.
func TestReviewActiveLedgerBlocksRepeatScan(t *testing.T) {
	p := setupProbe(t)
	p.check(p.scan(), 1)
	rec, ok := p.m.store.GetAutoJoinRecord(autoJoinKey("a", p.event, "", p.at))
	if !ok {
		t.Fatal("ledger entry missing after join")
	}
	if rec.LastStatus != "active" || rec.Attempts != 1 {
		t.Fatalf("after join ledger=%+v", rec)
	}
	// Same-process repeat scan must not touch the join API or mutate the ledger.
	p.check(p.scan(), 0)
	p.check(int(p.count.Load()), 1)
	rec, _ = p.m.store.GetAutoJoinRecord(autoJoinKey("a", p.event, "", p.at))
	if rec.LastStatus != "active" || rec.Attempts != 1 {
		t.Fatalf("repeat scan mutated ledger=%+v", rec)
	}
}

type joinTransport func(*http.Request) (*http.Response, error)

func (f joinTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAutoJoinFailureBudget(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
		body   string
		refund bool
	}{
		{"timeout", context.DeadlineExceeded, 0, "", false},
		{"disconnect", io.ErrUnexpectedEOF, 0, "", false},
		{"malformed", nil, 200, "{", false},
		{"missing_id", nil, 200, `{"code":0,"data":{}}`, false},
		{"server_error", nil, 503, `{"code":121014}`, false},
		{"http_timeout", nil, 408, `{"code":121014}`, false},
		{"conflict", nil, 409, `{"code":121014}`, false},
		{"not_started", nil, 200, `{"code":121014}`, true},
		{"dial", &net.OpError{Op: "dial", Net: "tcp", Err: io.EOF}, 0, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := setupProbe(t)
			var calls atomic.Int32
			p.c.WithHTTP(&http.Client{Transport: joinTransport(func(r *http.Request) (*http.Response, error) {
				if !strings.HasSuffix(r.URL.Path, "/join") || calls.Add(1) > 6 {
					return http.DefaultTransport.RoundTrip(r)
				}
				if tc.err != nil {
					return nil, tc.err
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})})
			for i := 0; i < 6; i++ {
				p.check(p.scan(), 0)
				if i == 0 {
					p.boot()
				}
			}
			rec, ok := p.m.store.GetAutoJoinRecord(autoJoinKey("a", p.event, "", p.at))
			if tc.refund {
				p.check(int(calls.Load()), 6)
				p.check(p.scan(), 1)
				return
			}
			if !ok || calls.Load() != 2 || rec.Attempts != 2 || rec.LastStatus != "unknown" {
				t.Fatalf("calls=%d attempts=%d status=%q", calls.Load(), rec.Attempts, rec.LastStatus)
			}
		})
	}
}

func TestAutoJoinLocalConflictRefunds(t *testing.T) {
	p := setupProbe(t)
	p.m.joiningByMeeting[no] = "other"
	for i := 0; i < 3; i++ {
		p.check(p.scan(), 0)
	}
	p.check(int(p.count.Load()), 0)
	delete(p.m.joiningByMeeting, no)
	p.check(p.scan(), 1)
}

func TestCalendarConcurrentRecoveryAndLeaveIsolation(t *testing.T) {
	p := setupCalendarProbe(t, true)
	p.check(p.scan(), 2)
	p.boot()
	second, resume, done := make(chan struct{}), make(chan struct{}), make(chan int, 1)
	go func() {
		calls := 0
		done <- p.m.RecoverActiveMeetings(p.m.currentShutdownContext(), []store.BotConfig{p.bot}, func(store.BotConfig) *feishu.Client {
			calls++
			if calls == 2 {
				close(second)
				<-resume
			}
			return p.c
		})
	}()
	select {
	case <-second:
	case <-time.After(3 * time.Second):
		close(resume)
		t.Fatal("second recovery not reached")
	}
	p.check(p.scan(), 0)
	st, ok := p.m.LastScanStatus(p.bot.ID)
	close(resume)
	p.check(<-done, 2)
	if !ok || st.Status != "recovery_in_progress" {
		t.Fatalf("unexpected scan status: %v", st)
	}
	if err := p.m.Leave(context.Background(), p.bot.ID, ""); err == nil {
		t.Fatal("ambiguous leave succeeded")
	}
	if err := p.m.Leave(context.Background(), p.bot.ID, no); err != nil {
		t.Fatal(err)
	}
	waitMeetingSessionGone(t, p.m, "9876543210")
	p.check(p.scan(), 0)
	p.boot()
	p.check(p.recover(), 1)
	p.check(p.scan(), 0)
	p.check(int(p.count.Load()), 2)
	a, _ := p.m.store.GetAutoJoinRecord(autoJoinKey(p.bot.ID, p.event, "", p.at))
	b, _ := p.m.store.GetAutoJoinRecord(autoJoinKey(p.bot.ID, "e2", "", p.at))
	if !a.Left || !a.DefinitiveEnd || a.Attempts != 1 || b.Left || b.DefinitiveEnd || b.LastStatus != "active" || b.Attempts != 1 {
		t.Fatalf("independent ledgers expected: A=%+v B=%+v", a, b)
	}
}

func TestCalendarConcurrentUnknownBudgetIsolation(t *testing.T) {
	p := setupCalendarProbe(t, true)
	p.secondUnknown.Store(true)
	p.check(p.scan(), 1)
	p.boot()
	p.check(p.recover(), 1)
	for i := 0; i < 5; i++ {
		p.check(p.scan(), 0)
	}
	p.check(int(p.count.Load()), 3)
	a, _ := p.m.store.GetAutoJoinRecord(autoJoinKey(p.bot.ID, p.event, "", p.at))
	b, _ := p.m.store.GetAutoJoinRecord(autoJoinKey(p.bot.ID, "e2", "", p.at))
	if a.Attempts != 1 || a.LastStatus != "active" || b.Attempts != 2 || b.LastStatus != "unknown" {
		t.Fatalf("unexpected per-meeting attempts: A=%+v B=%+v", a, b)
	}
}

// A record restored from before calendar IDs were persisted still needs a
// durable leave decision, even though it cannot identify an exact occurrence.
func TestLegacyRecoveredLeaveWriteFailure(t *testing.T) {
	p := setupProbe(t)
	p.save(store.MeetingRecord{ID: "legacy", BotID: p.bot.ID, MeetingNo: no, MeetingID: "9876543210", JoinedAt: p.at, Status: "active"})
	p.boot()
	p.check(p.recover(), 1)
	waitUntil(t, 3*time.Second, func() bool { return p.polls.Load() > 0 })
	state := filepath.Join(p.dir, "state.json")
	saved := filepath.Join(p.dir, "saved-state")
	if err := os.Rename(state, saved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	if err := p.m.Leave(context.Background(), p.bot.ID, no); err == nil {
		t.Fatal("leave succeeded without saving an intent")
	}
	p.check(int(p.leaves.Load()), 0)
	if err := os.Remove(state); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(saved, state); err != nil {
		t.Fatal(err)
	}
	if err := p.m.Leave(context.Background(), p.bot.ID, no); err != nil {
		t.Fatal(err)
	}
	p.check(int(p.leaves.Load()), 1)
	p.boot()
	p.check(p.scan(), 0)
}
