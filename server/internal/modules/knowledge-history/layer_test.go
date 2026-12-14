package knowledgehistory

import (
	"context"
	"errors"
	"iter"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modules/knowledge-history/kbhistory"
)

type fakeHost struct {
	Host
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
	chats, listed, cached, err := New(fakeHost{assets: stoppedArchive{listed: at, chats: want}}).Chats(t.Context(), data, "chat")
	if err != nil || !cached || !listed.Equal(at) || len(chats) != 2 || chats[0] != want[0] || chats[1] != want[1] {
		t.Fatalf("chats %+v listed %v cached %v err %v", chats, listed, cached, err)
	}
}

// Why Chats failed, as the selection page says it: no history, stopped (with why) or failed (with the error's code).
func TestChatsProblem(t *testing.T) {
	l := New(fakeHost{})
	if p, text := l.ChatsProblem(kbhistory.ErrUnavailable, i18n.Lang("en")); p != "no_history" || text != "" {
		t.Fatalf("unavailable: %s %q", p, text)
	}
	halt := kbhistory.HaltWhy(true, kbhistory.NewReason("asked"))
	if p, text := l.ChatsProblem(halt, i18n.Lang("en")); p != "stopped" || text != halt.ReasonText(i18n.Lang("en")) || text == "" {
		t.Fatalf("halt: %s %q", p, text)
	}
	other := errors.New("boom")
	if p, text := l.ChatsProblem(other, i18n.Lang("en")); p != "failed" || text != kbhistory.ErrCode(other) {
		t.Fatalf("other: %s %q", p, text)
	}
}
