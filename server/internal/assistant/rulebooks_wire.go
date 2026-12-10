package assistant

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/rulebooks"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The managed rulebooks' side of the root package (#7891, internal/assistant/rulebooks): the Host the component
// reaches the rest of the assistant through, and the forwarders by which the rest reads it under the names it had.
// leader_rulebooks.go, which #19908's lane owns, and the settings tool's list (settings_tool.go) call these.

// rulebooksRef is the Service's rulebooksComponent field: the rulebooks component, made at its first use.
type rulebooksRef = atomic.Pointer[rulebooks.Component]

// rulebooks is the Service's rulebooks component (internal/assistant/rulebooks). A Service gets it at its first use, a
// Service a test builds as a literal too, with the empty views the Service's own field had before the move (#7891).
func (s *Service) rulebooks() *rulebooks.Component {
	if c := s.rulebooksComponent.Load(); c != nil {
		return c
	}
	s.rulebooksComponent.CompareAndSwap(nil, rulebooks.New(rulebooksHost{s, s}))
	return s.rulebooksComponent.Load()
}

// LoadRulebooks are the rulebooks the owner set up (rulebooks.Component.LoadRulebooks).
func (s *Service) LoadRulebooks(ctx context.Context) []assistantwire.RulebookConfig {
	return s.rulebooks().LoadRulebooks(ctx)
}

// rulebookEntries are a rulebook's ledger entries (rulebooks.Component.Entries).
func (s *Service) rulebookEntries(ctx context.Context, slug string, personal bool) ([]proto.AssistantEntry, error) {
	return s.rulebooks().Entries(ctx, slug, personal)
}

// RenderRulebook renders a rulebook's entries (rulebooks.Render).
func RenderRulebook(cfg assistantwire.RulebookConfig, entries []proto.AssistantEntry, now time.Time) assistantwire.RulebookRender {
	return rulebooks.Render(cfg, entries, now)
}

// rulebookActive says whether e is an active rule at now (rulebooks.Active).
func rulebookActive(e proto.AssistantEntry, now time.Time) bool { return rulebooks.Active(e, now) }

// The settings assistant.rulebooks and assistant.factbooks, as the settings tool lists them.

func (s *Service) getRulebooks(ctx context.Context) (string, error) {
	return s.rulebooks().GetRulebooks(ctx)
}

func (s *Service) setRulebooks(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return bookChange(s.rulebooks().SetRulebooks(ctx, raw))
}

func (s *Service) getFactbooks(ctx context.Context) (string, error) {
	return s.rulebooks().GetFactbooks(ctx)
}

func (s *Service) setFactbooks(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return bookChange(s.rulebooks().SetFactbooks(ctx, raw))
}

// bookChange is the settings tool's change for a change of the books' settings.
func bookChange(c *rulebooks.Change, err error) (*ownChange, error) {
	if err != nil {
		return nil, err
	}
	summary, cardText, apply := c.Parts()
	return &ownChange{summary: summary, cardText: cardText, apply: apply}, nil
}

// rulebooksHost is the rulebooks component's Host: the Service it forwards to, held in a field (platform_host.go says
// why).
type rulebooksHost struct {
	platform.Base
	s *Service
}

var _ rulebooks.Host = rulebooksHost{}

func (h rulebooksHost) NodeCall(ctx context.Context, machine string, method string, params any, out any) error {
	return h.s.nodeCall(ctx, machine, method, params, out)
}

func (h rulebooksHost) Running() bool { return h.s.running.Load() != nil }

func (h rulebooksHost) StoreInstalled() bool { return h.s.storeInstalled() }

func (h rulebooksHost) SavedRulebooks(ctx context.Context) []assistantwire.RulebookConfig {
	return h.s.settings(ctx).Rulebooks
}

func (h rulebooksHost) SavedFactbooks(ctx context.Context) []assistantwire.FactbookConfig {
	return h.s.settings(ctx).Factbooks
}

func (h rulebooksHost) SaveRulebooks(ctx context.Context, books []assistantwire.RulebookConfig) error {
	_, err := h.s.updateSettings(ctx, func(v *Settings) error { v.Rulebooks = books; return nil })
	return err
}

func (h rulebooksHost) SaveFactbooks(ctx context.Context, books []assistantwire.FactbookConfig) error {
	_, err := h.s.updateSettings(ctx, func(v *Settings) error { v.Factbooks = books; return nil })
	return err
}

func (h rulebooksHost) SettingsChanged(ctx context.Context) { h.s.settingsChanged(ctx) }

func (h rulebooksHost) OwnMachine(ctx context.Context) string { return h.s.settings(ctx).MachineID }

func (h rulebooksHost) MainConversation(ctx context.Context) string { return h.s.settings(ctx).Main }

func (h rulebooksHost) OwnerReader(ctx context.Context, machine string, session string) bool {
	_, guest, err := h.s.guestOf(ctx, machine, session)
	return err == nil && !guest && !isOutwardReader(ctx)
}

func (h rulebooksHost) IsLeader(ctx context.Context, id string) bool { return h.s.isLeader(ctx, id) }

func (h rulebooksHost) DirectionProject(ctx context.Context, id string) string {
	if d, ok, _ := h.s.directionSnapshot(ctx, id); ok {
		return d.Project
	}
	return ""
}

func (h rulebooksHost) EntriesReadAccess(id string) (bool, bool) { return h.s.entriesReadAccess(id) }

func (h rulebooksHost) EntriesChanged(ev assistantwire.AssistantEntriesChanged) error {
	publisher, ok := h.s.hub.(entriesEventPublisher)
	if !ok {
		return nil
	}
	return publisher.EntriesEvent(assistantwire.EventAssistantEntriesChanged, ev)
}
