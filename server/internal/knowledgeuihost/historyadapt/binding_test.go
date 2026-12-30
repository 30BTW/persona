package historyadapt

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
	"github.com/nwverse/persona/server/internal/rpc"
)

type fakeHost struct {
	knowledgeuihost.Host
	assets stoppedArchive
}
type stoppedArchive struct {
	assistantwire.KBHistoryAssets
	listed time.Time
	chats  []connectorwire.HistoryChat
}
type cachedPlan struct {
	assistantwire.KBHistoryPlan
	a stoppedArchive
}

func (h fakeHost) HistoryAssets(context.Context) (assistantwire.KBHistoryAssets, error) {
	return h.assets, nil
}
func (a stoppedArchive) ReadStop() (assistantwire.KBHistoryStop, bool) {
	return assistantwire.KBHistoryStop{By: "tool"}, true
}
func (a stoppedArchive) LoadPlan(string) (assistantwire.KBHistoryPlan, bool, error) {
	return cachedPlan{a: a}, true, nil
}
func (p cachedPlan) GeneratedAt() time.Time { return p.a.listed }
func (p cachedPlan) Chats() iter.Seq[connectorwire.HistoryChat] {
	return slices.Values(p.a.chats)
}

// While the import is stopped the selection page's chats are its plan's, cached, with what each is filed under, and
// the source is not asked (only the saved listing is read).
func TestChatsFromThePlanWhileStopped(t *testing.T) {
	data := t.TempDir()
	at := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)
	want := []connectorwire.HistoryChat{{ID: "d1", Name: "Direct One", Kind: "dm", Bot: true, Estimate: 7},
		{ID: "p1", Name: "Posts", Kind: "group", Collapsed: true, Source: "posts"}}
	c := &controls{host: fakeHost{assets: stoppedArchive{listed: at, chats: want}}}
	chats, listed, cached, err := c.Chats(t.Context(), data, "chat")
	if err != nil || !cached || !listed.Equal(at) || len(chats) != 2 || chats[0] != want[0] || chats[1] != want[1] {
		t.Fatalf("chats %+v listed %v cached %v err %v", chats, listed, cached, err)
	}
}

// Why Chats failed, as the selection page says it: no history, stopped (with why) or failed (with the error's code).
func TestChatsProblem(t *testing.T) {
	l := controls{}
	if p, text := l.ChatsProblem(errUnavailable, i18n.Lang("en")); p != "no_history" || text != "" {
		t.Fatalf("unavailable: %s %q", p, text)
	}
	halt := &halt{newReason("asked")}
	if p, text := l.ChatsProblem(halt, i18n.Lang("en")); p != "stopped" || text != historyReasonText(i18n.En, halt.why) || text == "" {
		t.Fatalf("halt: %s %q", p, text)
	}
	other := errors.New("boom")
	if p, text := l.ChatsProblem(other, i18n.Lang("en")); p != "failed" || text != errCode(other) {
		t.Fatalf("other: %s %q", p, text)
	}
}

// A manager starting with an older status file must render the recorded
// tracks through its own catalogs, including the last slow request once.
type statusHost struct {
	knowledgeuihost.Host
	lang i18n.Lang
	data string
}
type statusArchive struct {
	assistantwire.KBHistoryAssets
	data string
}

func (h statusHost) HistoryAssets(context.Context) (assistantwire.KBHistoryAssets, error) {
	return statusArchive{data: h.data}, nil
}
func (h statusHost) Lang(context.Context) i18n.Lang                                { return h.lang }
func (statusHost) Archives(context.Context) ([]assistantwire.ArchiveSource, error) { return nil, nil }
func (statusHost) Location(context.Context) *time.Location                         { return time.UTC }
func (statusHost) JobWake(string)                                                  {}
func (statusHost) HistorySettings(context.Context) *assistantwire.KBHistory {
	return &assistantwire.KBHistory{Enabled: true, Sources: []assistantwire.KBHistorySource{{Name: "chat"}}}
}
func (a statusArchive) DataDir() string                       { return a.data }
func (statusArchive) Indexed() bool                           { return false }
func (statusArchive) Selection() assistantwire.KBHistoryRules { return nil }
func (statusArchive) ReadStop() (assistantwire.KBHistoryStop, bool) {
	return assistantwire.KBHistoryStop{}, false
}

func TestToolRendersExistingPaceStatus(t *testing.T) {
	data := t.TempDir()
	dir := filepath.Join(data, "history")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const snapshot = `{"chat":{"pace":{"mult":2},"local_pace":{"mult":1},
        "last_slow":{"code":"very_slow_list","args":{"method":"history","ms":"6500"}},
        "remote_last_slow":{"at":"2026-01-01T10:30:00Z","code":"very_slow_list","args":{"method":"history","ms":"6500"}}}}`
	if err := os.WriteFile(filepath.Join(dir, "status.json"), []byte(snapshot), 0600); err != nil {
		t.Fatal(err)
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		c := &controls{host: statusHost{lang: lang, data: data}}
		got, err := c.Call(t.Context(), &importNoticeHost{program: errVersion}, "kb_history_status", nil)
		if err != nil || strings.ContainsAny(got, "{}") || strings.Contains(got, "assistant-kb_history.") || strings.Count(got, "6500") != 1 {
			t.Fatalf("incomplete or duplicate event in %s: %s (%v)", lang, got, err)
		}
		if lang == i18n.En && (!strings.Contains(got, "Remote reads — Current interval ×2. Last slow request at 2026-01-01 10:30 (history, 6500 ms)") || !strings.Contains(got, "Local reads — Current interval ×1. No slow request recorded.")) {
			t.Fatalf("unexpected pace status: %s", got)
		}
	}
}

func TestHistoryConnectorErrorCodes(t *testing.T) {
	for want, err := range map[string]error{"connection_closed": rpc.ErrClosed, "rate_limited": &rpc.Error{Code: "RATE-LIMITED"}, "query": connectorwire.ErrQuery, "timeout": context.DeadlineExceeded} {
		got := fmt.Errorf("wrapped: %w", err)
		if !errors.Is(got, err) || errCode(got) != want {
			t.Fatalf("error %v lost code %s", got, want)
		}
	}
}

type jobNoticeHost struct {
	statusHost
	source  string
	notices int
}

func (h *jobNoticeHost) JobWake(source string)                  { h.source = source }
func (h *jobNoticeHost) Notify(context.Context, string, string) { h.notices++ }

func TestSupervisedJobsHistoryWakeAndSnapshot(t *testing.T) {
	h := &jobNoticeHost{statusHost: statusHost{lang: i18n.En, data: t.TempDir()}}
	(&controls{host: h}).stopped(t.Context(), "chat", newReason("plan_changed", "count", "1"))
	if h.source != "chat" || h.notices != 1 {
		t.Fatal(h.source, h.notices)
	}
	r, _ := New(h)
	jobs := r.JobSnapshots(t.Context(), nil)
	if len(jobs) != 1 || jobs[0].JobKey != "chat" || jobs[0].State != "unknown" || jobs[0].ReasonCode != "needs_search_index" {
		t.Fatal(jobs)
	}
}

func TestStepForegroundPressureDeltas(t *testing.T) {
	f := newStepFixture(t, "dm")
	f.h.util, f.h.saturated = 75, 10

	r := &session{ctl: &controls{host: f.h}, ctx: t.Context()}
	if p := r.pressure(); p.DBPoolSaturatedDelta != 0 || p.DBForegroundUtilization != 75 {
		t.Fatal(p)
	}
	r = &session{ctl: r.ctl, ctx: t.Context()}
	f.h.saturated++
	if r.pressure().DBPoolSaturatedDelta != 1 || r.pressure().DBPoolSaturatedDelta != 0 {
		t.Fatal("bad saturation delta")
	}
	f.h.util = 85
	if p := r.pressure(); p.DBForegroundUtilization != 85 {
		t.Fatal(p)
	}
}
