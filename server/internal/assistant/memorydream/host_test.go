package memorydream

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHost is the component's Host in its tests: the platform's fake and the owner's settings as binding, with no
// conversations, knowledge base, models or Inbox behind it, and every source blocked.
type fakeHost struct {
	*platformtest.FakeBase
	binding Binding
}

var errNoFake = errors.New("memorydream test: not faked")

func (h fakeHost) Binding(context.Context) Binding { return h.binding }

func (fakeHost) ConversationAvailable(context.Context, string, string) error { return errNoFake }

func (fakeHost) ConversationIDAvailable(context.Context, string) error { return errNoFake }

func (fakeHost) ConversationRowSpace(context.Context, proto.Session) (string, bool) { return "", false }

func (fakeHost) HasBotInboxItem(context.Context, ownerstyle.Target, []*kb.Chat, map[string]bool) bool {
	return true
}

func (fakeHost) HistorySession(context.Context, string, string) (proto.Session, bool) {
	return proto.Session{}, false
}

func (fakeHost) HoldDeletes() func() { return func() {} }

func (fakeHost) InboxConfigFresh(context.Context) (assistantwire.InboxConfig, error) {
	return assistantwire.InboxConfig{}, errNoFake
}

func (fakeHost) IsAssistantRow(proto.Session) bool { return false }

func (fakeHost) JustMeNow(string, string) bool { return true }

func (fakeHost) KBWriteAllowed(context.Context, string, string) bool { return false }

func (fakeHost) Knowledge() *knowledge.Component { return nil }

func (fakeHost) LogicalIndex() (map[[2]string]*db.LogicalConversation, error) { return nil, errNoFake }

func (fakeHost) ManagerID() string { return "manager" }

func (fakeHost) Models() *models.Component { return nil }

func (fakeHost) OriginBlocked(context.Context, string, string, *assistantwire.InboxVisibilityConfig, []assistantwire.Device) bool {
	return true
}

func (fakeHost) OwnerStyle() *ownerstyle.Component { return nil }

func (fakeHost) PhysicalLogicalIndex(map[[2]string]*db.LogicalConversation, string, string) (*db.LogicalConversation, error) {
	return nil, errNoFake
}

func (fakeHost) QueryInboxConfig(context.Context) (assistantwire.InboxConfig, error) {
	return assistantwire.InboxConfig{}, errNoFake
}

func (fakeHost) ReadNotedSpaces(context.Context, []string) (map[string]string, error) {
	return nil, errNoFake
}

func (fakeHost) SameMachine(a, b string) bool { return a == b }

func (fakeHost) SessionBusy(context.Context, string, string) bool { return true }

func (fakeHost) ShadowedAssistant(context.Context, string, string) bool { return true }

func (fakeHost) SpaceCwd(context.Context, assistantwire.Device, string) string { return "" }

func (fakeHost) UserText(proto.Item) (string, bool) { return "", false }

// New builds the component on a fake Host alone, so the component's tests compile and run without the assistant's
// root package, which is what a component is for (docs/server/architecture.md "The assistant root package"); its
// routes are the memory dreaming's review routes.
func TestNewTakesNoService(t *testing.T) {
	h := fakeHost{FakeBase: platformtest.NewBase(t)}
	c := New(h)
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
	c.Routes()
	want := []string{assistantwire.RouteGetMemoryDreams, assistantwire.RouteUndoMemoryDream,
		assistantwire.RouteGetMemoryDreamProposals, assistantwire.RouteApproveMemoryDreamProposal,
		assistantwire.RouteRejectMemoryDreamProposal}
	if got := h.Patterns(); !slices.Equal(got, want) {
		t.Fatalf("routes %q, want %q", got, want)
	}
}

// The preferences pass works out the computer holding the main conversation only when memory dreaming is on, and
// records why it waits: no conversation when none is confirmed, an offline computer when the confirmed one is gone.
func TestPreferencesPassReadsTheBindingOnlyWhenOn(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		dreaming bool
		confirm  string
		asked    int
		want     assistantwire.MemoryDreamReason
	}{
		{"off", false, "mac", 0, ""},
		{"no main machine", true, "", 1, assistantwire.MemoryDreamReasonNoConversation},
		{"computer offline", true, "mac", 1, assistantwire.MemoryDreamReasonComputerOffline},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asked := 0
			confirm := func(context.Context) string { asked++; return tc.confirm }
			h := fakeHost{FakeBase: platformtest.NewBase(t), binding: NewBinding("mac", "main", tc.dreaming, confirm)}
			New(h).memoryDream(ctx)
			if asked != tc.asked {
				t.Fatalf("the confirmed main machine was worked out %d times, want %d", asked, tc.asked)
			}
			status, err := At(h.Store()).Status(ctx, true, "", time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" {
				if puts := h.MemStore().Puts(); puts != 0 {
					t.Fatalf("a pass with memory dreaming off wrote %d settings", puts)
				}
				return
			}
			if status.Current.State != assistantwire.MemoryDreamPhaseWaiting || status.Current.Reason != tc.want {
				t.Fatalf("current = %+v, want waiting for %q", status.Current, tc.want)
			}
		})
	}
}

// The zero Binding has no main conversation and memory dreaming off, and works out no main machine.
func TestZeroBindingIsOff(t *testing.T) {
	var b Binding
	if b.dreaming || b.main != "" || b.mainMachine(context.Background()) != "" {
		t.Fatalf("zero binding = %+v", b)
	}
}
