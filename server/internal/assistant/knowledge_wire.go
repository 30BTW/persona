package assistant

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// knowledgeHost is the knowledge component's Host (internal/assistant/knowledge): the Service it forwards to. Only
// wiring lives here; what the knowledge base does is the component's.
type knowledgeHost struct{ *Service }

var _ knowledge.Host = knowledgeHost{}

// newKnowledge is the knowledge base o says where to keep (nil: none), on s.
func newKnowledge(s *Service, o *knowledge.Options) *knowledge.Component {
	var opts knowledge.Options
	if o != nil {
		opts = *o
	}
	return knowledge.New(knowledgeHost{s}, opts)
}

func (h knowledgeHost) HandleFallback(pattern string, fn http.HandlerFunc) {
	h.handleFallback(pattern, fn)
}

func (h knowledgeHost) Connected() bool {
	c, ok := h.hub.(interface{ Connected() bool })
	return !ok || c.Connected()
}

// EventPublisher is the hub when it publishes the typed kb events (BusHub.KBEvent); nil for one that does not.
func (h knowledgeHost) EventPublisher() knowledge.EventPublisher {
	p, _ := h.hub.(knowledge.EventPublisher)
	return p
}

// KBEvent publishes one of the knowledge base's typed events to the hub (knowledge.EventPublisher). Production's
// BusHub publishes only these two typed KB events; they never enter the public ws.broadcast path.
func (b *BusHub) KBEvent(event string, params any) error { return b.notifyHub(event, params) }

func (h knowledgeHost) Owner(ctx context.Context) string { return h.owner(ctx) }

func (h knowledgeHost) OwnerLanguage() i18n.Lang { return h.kbOwnerLanguage() }

func (h knowledgeHost) SavedZone(ctx context.Context) (*time.Location, bool) {
	v, ok := h.savedSettings(ctx)
	if !ok {
		return nil, false
	}
	return zoneOf(v.Timezone), true
}

func (h knowledgeHost) SavedOwnerAliases(ctx context.Context) ([]string, bool) {
	v, ok := h.savedSettings(ctx)
	return v.OwnerAliases, ok
}

func (h knowledgeHost) RequestCtxLang(ctx context.Context) i18n.Lang {
	return h.models().RequestCtxLang(ctx)
}

func (h knowledgeHost) TopicsNow() bool { return h.kbTopicsNow() }

func (h knowledgeHost) ModuleSwitch() moduleswitch.Set { return h.moduleSwitch }

func (h knowledgeHost) PurposeModel(id string) *ai.Client { return h.models().PurposeModel(id) }

func (h knowledgeHost) ExtensionGrant(ctx context.Context, ext string) knowledge.DocGrant {
	return h.extensionGrantOf(ctx, ext)
}

func (h knowledgeHost) OpenTodoProjects(ctx context.Context) ([]string, error) {
	return h.openTodoProjects(ctx)
}

func (h knowledgeHost) InboxOfKBChat(ctx context.Context, c *kb.Chat) []knowledge.ChatInboxItem {
	return h.inboxOfKBChat(ctx, c)
}

func (h knowledgeHost) AttendResume(e *kb.Engine) { h.attendResume(e) }

func (h knowledgeHost) DaySent(ctx context.Context, e *kb.Engine, p assistantwire.KBDayParams) (assistantwire.KBDayResult, error) {
	return h.kbDaySent(ctx, e, p)
}

func (h knowledgeHost) EveningClock() (int, int) { return h.eveningClock() }

func (h knowledgeHost) FinalPasses(ctx context.Context) { h.finalPasses(ctx) }

func (h knowledgeHost) HubSweep(e *kb.Engine) { h.hubSweep(e) }

func (h knowledgeHost) MeetingRoomsSweep(ctx context.Context, e *kb.Engine) {
	h.meetingRoomsSweep(ctx, e)
}

func (h knowledgeHost) MinutesDaysNow() int { return h.minutesDaysNow() }

func (h knowledgeHost) RecordingAudioDaysNow() int { return h.recordingAudioDaysNow() }

func (h knowledgeHost) RecordingHook(e *kb.Engine) { h.recordingHook(e) }

func (h knowledgeHost) RecordingOn() bool { return h.recordingOn() }

func (h knowledgeHost) RecordingRoutes(engine func(http.ResponseWriter, *http.Request) *kb.Engine) {
	h.recordingRoutes(engine)
}

func (h knowledgeHost) RecordingTextDaysNow() int { return h.recordingTextDaysNow() }

func (h knowledgeHost) RecordingWait(d time.Duration) { h.recordingWait(d) }

func (h knowledgeHost) TranscriptionReadyCached() bool { return h.transcriptionReadyCached() }

func (h knowledgeHost) TaskLessonRoutes(engine func(http.ResponseWriter, *http.Request) *kb.Engine) {
	h.taskLessonRoutes(engine)
}

func (h knowledgeHost) UI() knowledgeuihost.Layer { return h.ui }
