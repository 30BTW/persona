package urgentcall

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// fakeHost is the component's Host in its tests: the platform's fake, and no hub, card, track or chat channel behind
// it. A test that needs one of those answers gives this struct the field that says it.
type fakeHost struct {
	*platformtest.FakeBase
}

var errNoFake = errors.New("urgentcall test: not faked")

func (fakeHost) CallCard(ctx context.Context) context.Context { return ctx }

func (fakeHost) ChannelsCopied(string, string, string, string) {}

func (fakeHost) ChannelsPushed(string, string, string, string) {}

func (fakeHost) ExitRedacts(context.Context, string, string, string) bool { return false }

func (fakeHost) JustMeNow(string, string) bool { return false }

func (fakeHost) MainConversation(context.Context) (machine, conversation string) { return "", "" }

func (fakeHost) NorthStarNoted() {}

func (fakeHost) PendingIx(string) (proto.Interaction, bool) { return proto.Interaction{}, false }

func (fakeHost) PushResult(context.Context, assistantwire.Notification) (assistantwire.NotifyResult, error) {
	return assistantwire.NotifyResult{}, errNoFake
}

func (fakeHost) RecordNotify(context.Context, string, string, string) {}

func (fakeHost) RedactedNotice(context.Context, i18n.Lang, string) (string, string) { return "", "" }

func (fakeHost) ReviewCallLive(context.Context, db.UrgentCall, string, wireids.DeviceID, time.Time) {}

func (fakeHost) Ringer() CallRinger { return nil }

func (fakeHost) SelfSpace(context.Context, string) (string, bool) { return "", false }

func (fakeHost) ToolsChanged() {}

func (fakeHost) TrackRedacts(context.Context, string) bool { return false }

func (fakeHost) WorkEvent(string, string, string, map[string]any) {}

// New builds the component on a fake Host alone, so the component's tests compile and run without the assistant's root
// package, which is what a component is for (docs/server/architecture.md "The assistant root package"); its routes are
// the six the apps call.
func TestNewTakesNoService(t *testing.T) {
	base := platformtest.NewBase(t)
	c := New(fakeHost{base})
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
	c.Routes()
	want := []string{"GET /api/v1/assistant/urgent-call", "PUT /api/v1/assistant/urgent-call",
		"POST /api/v1/assistant/urgent-call/test", "GET /api/v1/assistant/calls", "GET /api/v1/assistant/calls/{id}",
		"POST /api/v1/assistant/calls/{id}/state"}
	if got := base.Patterns(); !slices.Equal(got, want) {
		t.Fatalf("routes %v, want %v", got, want)
	}
}
