package main

import (
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

func TestAlertCardRequiresUnambiguousInstance(t *testing.T) {
	for _, raw := range []string{
		`{"rule_id":"demo","title":"[P0] 失败"}`,
		`{"title":"告警规则 ID：rule-a"}`,
		`{"incident_id":"a","content":"告警实例 ID：b"}`,
		`{"alarm_id":"../bad"}`,
		`{"content":"incident_id=partial/invalid"}`,
		`{"alert_id":"a"}bad`,
	} {
		if a := parseAlertCard(raw); a != nil {
			t.Fatalf("unexpected topic for %q: %+v", raw, a)
		}
	}
	for _, tc := range []struct{ raw, id, level, status string }{
		{`{"header":{"title":{"content":"[P1] 请求延迟"}},"elements":[{"tag":"markdown","content":"告警实例 ID：evt-a"}]}`, "evt-a", "P1", "firing"},
		{`{"body":{"elements":[{"text":{"content":"告警恢复"},"url":"https://example.invalid/?rule_id=1&incident_id=abc"}]}}`, "abc", "", "recovered"},
		{`{"body":{"elements":[{"content":"[详情](https://example.invalid/?target=https%3A%2F%2Fexample.invalid%2F%3Falarm_id%3Drecord-5)"}]}}`, "record-5", "", "firing"},
		{`{"title":"🔥 P0 请求延迟","content":"**告警实例 ID**：demo-7"}`, "demo-7", "P0", "firing"},
		{`{"content":"告警实例 ID：evt-p1","status":"firing","title":"告警恢复规则说明"}`, "evt-p1", "", "firing"},
		{`{"value":{"alert_id":1234567890123456789,"severity":"P3","status":"resolved"}}`, "1234567890123456789", "P3", "recovered"},
	} {
		a := parseAlertCard(tc.raw)
		if a == nil || a.ID != tc.id || a.Severity != tc.level || a.Status != tc.status {
			t.Fatalf("%s -> %+v", tc.raw, a)
		}
	}
}

func TestAlertLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "oncall.db")
	open := func() *oncallStore {
		s, err := openOncallStore(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	s := open()
	const low = `{"incident_id":"evt-a","severity":"P2","title":"请求延迟"}`
	const high = `{"incident_id":"evt-a","severity":"P1"}`
	const done = `{"incident_id":"evt-a","status":"recovered"}`
	record := func(msg, raw string, notify bool, count int, status string) {
		t.Helper()
		a, send, err := s.RecordAlert("oc_demo", msg, raw)
		if err != nil || a == nil || send != notify || a.RootMessageID != "first" || a.Count != count || a.Status != status {
			t.Fatalf("%s -> %+v notify=%v err=%v", msg, a, send, err)
		}
	}
	record("first", low, false, 1, "firing")
	record("first", low, false, 1, "firing")
	record("second", high, true, 2, "firing")
	if err := s.ReleaseAlertNotification("oc_demo", "first"); err != nil {
		t.Fatal(err)
	}
	record("second", high, true, 2, "firing")
	s.Close()
	s = open()
	record("second", high, false, 2, "firing")
	record("repeat", high, false, 3, "firing")
	record("recovery", done, false, 4, "recovered")
	record("late", high, false, 5, "recovered")
	if err := s.ReferenceAlert("oc_demo", "mention", "repeat"); err != nil {
		t.Fatal(err)
	}
	a, err := s.AlertByMessage("oc_demo", "mention")
	if err != nil || a == nil {
		t.Fatal(a, err)
	}
	if _, err := s.CreateCase(createCaseInput{ChatID: "oc_other", alert: a}); err == nil {
		t.Fatal("cross-chat link")
	}
	c, err := s.CreateCase(createCaseInput{ChatID: "oc_demo", alert: a})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateCase(createCaseInput{ChatID: "oc_demo", alert: a}); err == nil {
		t.Fatal("duplicate link")
	}
	if n, _, err := s.CountCases(); n != 1 || err != nil {
		t.Fatal("orphaned case", n, err)
	}
	latest, err := s.AlertByMessage("oc_demo", "first")
	if err != nil || latest == nil || latest.Count != 5 || latest.CaseID != c.ID {
		t.Fatal(latest, err)
	}
	all, err := s.ListAlerts("", 10)
	if err != nil || len(all) != 1 || all[0].CaseID == "" {
		t.Fatalf("alerts: %+v, %v", all, err)
	}
	if a, err := s.AlertByMessage("oc_other", "mention"); err != nil || a != nil {
		t.Fatalf("cross-chat match: %+v %v", a, err)
	}
	if err := s.RecordChatType("oc_private", "p2p"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RecordAlert("oc_private", "private", high); err == nil {
		t.Fatal("accepted private message")
	}
}

func TestAlertSingleNotificationConcurrent(t *testing.T) {
	s, err := openOncallStore(filepath.Join(t.TempDir(), "oncall.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var wg sync.WaitGroup
	var sent atomic.Int32
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, notify, err := s.RecordAlert("oc_demo", fmt.Sprint(i%10), `{"alarm_id":"evt-a","severity":"P0"}`)
			if err != nil {
				t.Error(err)
			}
			if notify {
				sent.Add(1)
			}
		}()
	}
	wg.Wait()
	a, err := s.AlertByID("oc_demo", "evt-a")
	if err != nil || a == nil || a.Count != 10 || sent.Load() != 1 {
		t.Fatalf("%+v sent=%d err=%v", a, sent.Load(), err)
	}
}

func TestAlertHistoryReplay(t *testing.T) {
	s, err := openOncallStore(filepath.Join(t.TempDir(), "oncall.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	record := func(msg, raw string, at int64) *alertTopic {
		t.Helper()
		a, notify, err := s.RecordAlertAt("oc_demo", msg, raw, at)
		if err != nil || notify || a == nil {
			t.Fatalf("%s: %+v %v %v", msg, a, notify, err)
		}
		return a
	}
	record("new", `{"alarm_id":"a","severity":"P2","title":"已降级"}`, 200)
	a := record("first", `{"alarm_id":"a","severity":"P0","title":"异常"}`, 100)
	if a.CreatedAt != 100 || a.UpdatedAt != 200 || a.Severity != "P2" || a.Summary != "已降级" || a.RootMessageID != "new" {
		t.Fatal(a)
	}
	record("recovery", `{"alarm_id":"a","status":"resolved","title":"已恢复"}`, 300)
	a = record("late", `{"alarm_id":"a","severity":"P1","title":"异常"}`, 250)
	if a.Status != "recovered" || a.Severity != "P2" || a.Summary != "已恢复" || a.Count != 4 || a.UpdatedAt != 300 {
		t.Fatal(a)
	}
}

func TestAlertMentionBeforePoll(t *testing.T) {
	s, err := openOncallStore(filepath.Join(t.TempDir(), "oncall.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const card = `{"incident_id":"source","severity":"P1"}`
	a, err := s.RecordMentionedAlert("oc_demo", "quote", card, 123, "manual")
	if err != nil || a == nil || a.ID != "source" || a.CreatedAt != 123 {
		t.Fatalf("%+v %v", a, err)
	}
	for n, id := range []string{"quote", "repeat"} {
		after, notify, err := s.RecordAlertAt("oc_demo", id, card, 124)
		if err != nil || notify || after == nil || after.Count != n+1 {
			t.Fatalf("%+v %v %v", after, notify, err)
		}
	}
	if err := s.ReleaseAlertNotification("oc_demo", "manual"); err != nil {
		t.Fatal(err)
	}
	if _, notify, err := s.RecordAlert("oc_demo", "quote", card); err != nil || !notify {
		t.Fatalf("retry suppressed: %v %v", notify, err)
	}
}

func TestAlertMentionOfCachedCard(t *testing.T) {
	s, err := openOncallStore(filepath.Join(t.TempDir(), "oncall.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, _, err := s.RecordAlert("oc_demo", "quiet", `{"incident_id":"source","severity":"P3"}`); err != nil {
		t.Fatal(err)
	}
	if err := s.ReferenceAlert("oc_demo", "question", "quiet"); err != nil {
		t.Fatal(err)
	}
	const escalated = `{"incident_id":"source","severity":"P1"}`
	if _, notify, err := s.RecordAlert("oc_demo", "critical", escalated); err != nil || notify {
		t.Fatalf("duplicate wakeup: %v %v", notify, err)
	}
	if err := s.ReleaseAlertNotification("oc_demo", "question"); err != nil {
		t.Fatal(err)
	}
	if _, notify, err := s.RecordAlert("oc_demo", "critical", escalated); err != nil || !notify {
		t.Fatalf("retry suppressed: %v %v", notify, err)
	}
}

// Exercise the live record/claim sequence without dispatching to Main.
func (s *oncallStore) RecordAlert(chatID, messageID, raw string) (*alertTopic, bool, error) {
	return s.RecordAlertAt(chatID, messageID, raw, 0)
}

// Keep the first received message as the stable archive key even when an
// earlier card arrives late. The time range always reflects platform time.
func (s *oncallStore) RecordAlertAt(chatID, messageID, raw string, createdAt int64) (*alertTopic, bool, error) {
	a, err := s.recordAlert(chatID, messageID, raw, createdAt, "")
	if err != nil || a == nil {
		return a, false, err
	}
	claimed, err := s.claimAlert(chatID, a.ID, a.UpdatedAt, defaultExtConfig())
	return a, claimed != nil, err
}

func TestConfiguredAlertPatterns(t *testing.T) {
	for _, pattern := range []string{"[", "none", "(a)(b)"} {
		if _, err := (extConfig{AlertTitlePattern: pattern}).alertMatcher(); err == nil {
			t.Fatal(pattern)
		}
	}
	m, err := (extConfig{AlertURLPattern: `https://monitor\.example\.com/events/([0-9]+)`, AlertTitlePattern: `Case ([0-9]+)`}).alertMatcher()
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`{"header":{"title":{"content":"Case 1001"}}}`, `{"url":"https://monitor.example.com/events/1001"}`, `{"title":"Alert #1001"}`} {
		if a := m.parse(raw); a == nil || a.ID != "1001" {
			t.Fatal(raw)
		}
	}
	for _, raw := range []string{`{"title":"Case 1001 Case 1002"}`, `{"url":"https://example.com/?next=https://monitor.example.com/events/1001"}`, `{"title":"Case 1001","incident_id":"1002"}`, `{"url":"https://monitor.example.com/alerts/1001"}`} {
		if a := m.parse(raw); a != nil {
			t.Fatal(raw)
		}
	}
}
