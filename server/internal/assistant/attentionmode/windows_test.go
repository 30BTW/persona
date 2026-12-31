package attentionmode

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestDigestWindows(t *testing.T) {
	zone := time.FixedZone("local", 5*3600+1800)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, zone)
	windows := assistantwire.DigestWindows{
		{Start: "23:30", End: "00:30", Depth: "deep"},
		{Start: "00:00", End: "01:00", Depth: "quick"},
	}
	for _, tc := range []struct {
		mode        string
		minutes     int
		quick, deep bool
	}{
		{"normal", -31, false, false}, {"normal", -30, false, true}, {"normal", 0, true, true},
		{"normal", 30, true, false}, {"normal", 60, false, false}, {"fragment", 0, true, false},
		{"immersive", 0, false, true}, {"quiet", 0, false, false}, {"quiet", 1, true, true},
	} {
		mode := assistantwire.Attention{Windows: &windows, Mode: tc.mode, Until: at.Add(time.Minute)}
		got := DigestDepths(mode, at.Add(time.Duration(tc.minutes)*time.Minute))
		if got["quick"] != tc.quick || got["deep"] != tc.deep {
			t.Errorf("%+v: %v", tc, got)
		}
	}
	if len(DigestDepths(assistantwire.Attention{}, at)) != 0 {
		t.Fatal("legacy setting enabled a window")
	}
}

func TestDigestWindowRoute(t *testing.T) {
	now := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	st := &platformtest.MemStore{}
	c, h := newMode(t, st, func() time.Time { return now })
	for _, body := range []string{
		`{"digest_windows":[{"start":"9:00","end":"10:00","depth":"quick"}]}`,
		`{"digest_windows":[{"start":"09:00","end":"09:00","depth":"deep"}]}`,
		`{"digest_windows":[{"start":"09:00","end":"24:00","depth":"quick"}]}`,
		`{"digest_windows":[{"start":"09:00","end":"10:00","depth":"other"}]}`,
	} {
		if code, _ := call(t, h, http.MethodPut, "", body); code != 400 {
			t.Errorf("invalid window %s: %d", body, code)
		}
	}
	put := func(body string) assistantwire.Attention {
		t.Helper()
		code, out := call(t, h, http.MethodPut, "", body)
		if code != 200 {
			t.Fatalf("save %s: %d", body, code)
		}
		return decode(t, out["attention"])
	}
	put(`{"mode":"quiet","minutes":1}`)
	put(`{"card_depths":{"choice":"deep"}}`)
	saved := put(`{"digest_windows":[{"start":"09:00","end":"10:00","depth":"quick"}]}`)
	if saved.Mode != "quiet" || saved.Windows == nil || c.Profile(context.Background()).Windows != nil {
		t.Fatal("partial update changed mode or exposed the schedule")
	}
	if put(`{"mode":"fragment","minutes":1}`).Windows == nil {
		t.Fatal("legacy mode write erased windows")
	}
	now = now.Add(time.Minute)
	c.attentionDue(context.Background())
	restarted, _ := newMode(t, st, func() time.Time { return now })
	active := restarted.Now(context.Background())
	if active.CardDepths == nil || (*active.CardDepths)["choice"] != "deep" || active.Active() || !DigestDepths(active, now)["quick"] {
		t.Fatal("windows lost on mode expiry")
	}
	if put(`{"digest_windows":[]}`).Windows != nil {
		t.Fatal("clear failed")
	}
}
