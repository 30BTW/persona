package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
)

// The knowledge history import's module (internal/modules/knowledge-history, docs/architecture/core-and-modules.md
// "Knowledge history import"): the import of the connectors' older chat history (the kb_history_* tools, its loop's
// rounds and the selection page's chat lists). The four tools are declared in the module's module.json mcp_tools and
// the core lists and routes them through the provider seam's knowledgeuihost.Tools (tools.go): static per build and
// switch, so discovery before the layer is built lists them exactly as the switch says. The core reaches the module's
// layer only through internal/knowledgeuihost; c.ui is nil when the module is left out of the build
// (persona_without_knowledge_history, persona_without_knowledge_ui, persona_core_only) or switched off (the modules
// row, as knowledge-history or as knowledge-ui, modapi.ImpliedOff), and then knowledgeuihost.Tools is empty, the core
// offers no kb_history_* tool, the call answers unknown tool, no import runs, the selection page's chat list answers as
// a source without history and kb.sent_markers is refused. The host still answers kb.import_checkpoint from
// the saved import plan and progress. The knowledge base itself stays in the core, and so do the
// marks of what the owner sent from Persona on a knowledge base day (internal/assistant/kbsent).

// LoadUI makes the module's layer when the build has the module and the modules row does not switch it off
// (the port asks the switch, moduleswitch, as every provider seam does). The assistant calls it once as it starts
// (the root's New), before the knowledge base runs.
func (c *Component) LoadUI() {
	if ui, ok := knowledgeuihost.New(c.host.ModuleSwitch(), knowledgeUIHost{c}); ok {
		c.ui = ui
	}
}

// HistoryTool runs one of the module's tools; without it the tool is unknown. The caller (the root's runTool) only
// reaches this for a name knowledgeuihost.Tools lists for the service's switch, so a nil layer here means the layer
// failed to build after discovery listed the tool.
func (c *Component) HistoryTool(ctx context.Context, name string, args json.RawMessage) (string, error) {
	if c.ui == nil {
		return "", errors.New("unknown tool " + name)
	}
	return c.ui.Tool(ctx, name, args)
}

// knowledgeUIHost is the component as the module reaches it (knowledgeuihost.Host).
type knowledgeUIHost struct{ c *Component }

func (h knowledgeUIHost) Logf(format string, args ...any)             { h.c.host.Logf(format, args...) }
func (h knowledgeUIHost) Lang(ctx context.Context) i18n.Lang          { return h.c.host.Lang(ctx) }
func (h knowledgeUIHost) Location(ctx context.Context) *time.Location { return h.c.host.Location(ctx) }
func (h knowledgeUIHost) HistoryAssets(ctx context.Context) (assistantwire.KBHistoryAssets, error) {
	e, err := h.c.Get(ctx)
	if err != nil {
		return nil, err
	}
	return e.HistoryAssets(func(ctx context.Context, source string, media bool) bool {
		cfg := h.History(ctx)
		if h.c.ui == nil || !cfg.On() {
			return false
		}
		src, ok := cfg.Source(source)
		current, err := h.c.Get(ctx)
		return ok && (!media || src.Media.Allows()) && err == nil && current == e
	}), nil
}

func (h knowledgeUIHost) Connected() bool { return h.c.Connected() }
func (h knowledgeUIHost) Wake()           { h.c.HistoryWake() }

// HistorySettings also supplies status when the archive is read-only.
func (h knowledgeUIHost) HistorySettings(ctx context.Context) *assistantwire.KBHistory {
	if set := h.c.Settings(ctx); set != nil {
		return set.History
	}
	return nil
}

// History is the history import's settings while the knowledge base is on and writable.
func (h knowledgeUIHost) History(ctx context.Context) *assistantwire.KBHistory {
	if set := h.c.Settings(ctx); set != nil && !set.Off && !set.ReadOnly {
		return set.History
	}
	return nil
}

func (h knowledgeUIHost) Notify(ctx context.Context, title, body string) {
	h.c.host.HistoryNotice(ctx, title, body)
}

// EditHistory resolves the requested chat IDs against the saved listing.
// No caller supplies an archive path, document rules or a retention policy.
func (h knowledgeUIHost) EditHistory(ctx context.Context, source string, edit assistantwire.KBHistoryEdit) error {
	a, err := h.HistoryAssets(ctx)
	if err != nil {
		return err
	}
	if a.ReadOnly() {
		return kb.ErrReadOnly
	}
	cfg := h.History(ctx)
	if _, ok := cfg.Source(source); h.c.ui == nil || !cfg.On() || !ok {
		return kb.ErrHistoryNotApproved
	}
	p, ok, err := a.LoadPlan(source)
	if err != nil {
		return err
	}
	if !ok {
		return kb.ErrSelection
	}
	listed := make(map[string]connectorwire.HistoryChat, p.ChatCount())
	for c := range p.Chats() {
		listed[c.ID] = c
	}
	_, err = h.c.UpdateKBSelection(ctx, func(sel *kb.Selection) (bool, error) {
		for _, change := range edit.Items {
			c, ok := listed[string(change.ID)]
			if !ok {
				return false, kb.ErrSelection
			}
			filing := historyFiling(c, source)
			if change.Reset {
				sel.RemoveItem(filing, kb.ItemChat, c.ID)
				continue
			}
			sel.SetItem(kb.SelectionItem{Source: filing, Kind: kb.ItemChat, ID: c.ID, Name: c.Name, Read: change.Read, Store: change.Store, Days: change.Days})
		}
		if edit.SetBackDays {
			if sel.History == nil {
				sel.History = map[string]kb.HistorySelection{}
			}
			v := sel.History[source]
			v.BackDays = edit.BackDays
			sel.History[source] = v
		}
		return true, sel.Validate()
	})
	return err
}

func (h knowledgeUIHost) RefreshNames(ctx context.Context, connector string, chats []connectorwire.HistoryChat) {
	h.c.RefreshSelectionNames(ctx, connector, chats)
}

// The connectors' archives, through the hub (connectors.*).

func (h knowledgeUIHost) Archives(ctx context.Context) ([]assistantwire.ArchiveSource, error) {
	var list assistantwire.Archives
	err := h.c.host.AppCall(ctx, assistantwire.AppConnectors, assistantwire.ConnectorsArchives, map[string]any{}, &list)
	return list.Archives, err
}

func (h knowledgeUIHost) HistoryChats(ctx context.Context, id string) ([]connectorwire.HistoryChat, error) {
	var out assistantwire.HistoryChatsResult
	err := h.c.host.AppCall(ctx, assistantwire.AppConnectors, assistantwire.ConnectorsHistoryChats, map[string]any{"id": id}, &out)
	return out.Chats, err
}

func (h knowledgeUIHost) HistoryPage(ctx context.Context, id string, q connectorwire.HistoryQuery) (connectorwire.HistoryPage, error) {
	var out connectorwire.HistoryPage
	err := h.c.host.AppCall(ctx, assistantwire.AppConnectors, assistantwire.ConnectorsHistory, assistantwire.HistoryParams{ID: id, Query: q}, &out)
	return out, err
}

func (h knowledgeUIHost) HistoryAnchors(ctx context.Context, id string, q connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error) {
	var out connectorwire.HistoryAnchors
	err := h.c.host.AppCall(ctx, assistantwire.AppConnectors, assistantwire.ConnectorsHistoryAnchors, assistantwire.HistoryAnchorsParams{ID: id, Query: q}, &out)
	return out, err
}

func (h knowledgeUIHost) ArchiveMedia(ctx context.Context, id, ref string) (connectorwire.Media, error) {
	var out struct {
		Media connectorwire.Media `json:"media"`
	}
	err := h.c.host.AppCall(ctx, assistantwire.AppConnectors, assistantwire.ConnectorsArchiveMedia, map[string]any{"id": id, "ref": ref}, &out)
	return out.Media, err
}
