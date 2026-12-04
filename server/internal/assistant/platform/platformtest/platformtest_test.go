package platformtest_test

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestMemStoreKeepsSettingsAsJSON(t *testing.T) {
	ctx := t.Context()
	var m platformtest.MemStore
	type pref struct {
		On bool `json:"on"`
	}
	if err := m.PutSetting(ctx, "kb.prefs", pref{On: true}); err != nil {
		t.Fatal(err)
	}
	var got pref
	if ok, err := m.Setting(ctx, "kb.prefs", &got); !ok || err != nil || !got.On {
		t.Fatalf("Setting = %v, %v, %+v; want the value written", ok, err, got)
	}
	if raw, _ := m.Raw("kb.prefs"); string(raw) != `{"on":true}` {
		t.Errorf("Raw = %s, want the JSON", raw)
	}
	if ok, _ := m.Setting(ctx, "missing", &got); ok {
		t.Error("a key never written reads")
	}
	prefix, err := m.SettingsPrefix(ctx, "kb.")
	if err != nil || len(prefix) != 1 {
		t.Errorf("SettingsPrefix = %v, %v; want the one key", prefix, err)
	}
	boom := errors.New("boom")
	m.FailKey("kb.prefs", boom)
	if _, err := m.Setting(ctx, "kb.prefs", &got); !errors.Is(err, boom) {
		t.Errorf("a failed key read %v, want boom", err)
	}
	m.FailKey("kb.prefs", nil)
	m.FailPuts(boom)
	if err := m.PutSetting(ctx, "other", 1); !errors.Is(err, boom) || m.Puts() != 1 {
		t.Errorf("a failed write gave %v with %d writes, want boom and still 1", err, m.Puts())
	}
	if _, err := m.TaskPlan(ctx, "p"); !errors.Is(err, platformtest.ErrNoPlans) {
		t.Errorf("TaskPlan = %v, want ErrNoPlans", err)
	}
}

func TestFakeBaseAnswersAndRecords(t *testing.T) {
	ctx := context.Background()
	b := platformtest.NewBase(t)
	b.SetHello(assistantwire.Hello{Locale: "ja"})
	if got := b.Lang(ctx); got != i18n.Lang("ja") {
		t.Errorf("Lang = %q, want the hello's locale", got)
	}
	if err := b.Call(ctx, "mac", "session.get", nil, nil); !errors.Is(err, assistantwire.ErrNoDevice) {
		t.Errorf("an unanswered call gave %v, want ErrNoDevice", err)
	}
	b.HandleCalls(func(_ context.Context, device, method string, _ any) (any, error) {
		return map[string]string{"device": device, "method": method}, nil
	})
	var out struct{ Device, Method string }
	if err := b.Call(ctx, "mac", "session.get", nil, &out); err != nil || out.Device != "mac" || out.Method != "session.get" {
		t.Errorf("Call read %+v, %v; want the handler's answer", out, err)
	}
	if _, err := b.Sessions(ctx, "pc"); !errors.Is(err, assistantwire.ErrNoDevice) {
		t.Errorf("Sessions of an unknown machine = %v, want ErrNoDevice", err)
	}
	b.SetDevices(assistantwire.Device{ID: "mac"})
	b.SetSessions("mac", proto.Session{SessionID: "s1"})
	if s, ok := b.Session(ctx, "mac", "s1"); !ok || s.SessionID != "s1" {
		t.Errorf("Session = %+v, %v; want s1", s, ok)
	}
	if _, ok := b.Device(ctx, "mac"); !ok {
		t.Error("Device does not find mac")
	}
	b.Logf("kb: %d", 1)
	b.Event(ctx, map[string]any{"type": "kb_changed"})
	b.Push(ctx, assistantwire.Notification{Title: "t"})
	b.Publish(ctx)
	if len(b.Logs()) != 1 || b.Logs()[0] != "kb: 1" || len(b.Events()) != 1 || len(b.Pushes()) != 1 || b.Publishes() != 1 {
		t.Errorf("recorded %q, %v, %v, %d", b.Logs(), b.Events(), b.Pushes(), b.Publishes())
	}
	if b.MemStore() == nil || b.Store() == nil {
		t.Error("NewBase has no MemStore")
	}
}
