package extmgr

import (
	"context"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/imessagewire"
)

// imessageSurface is what the /api/v1/imessage routes use for one Messages provider (#16271, slice T16271-6): the
// status the app shows, the app's own conversation and message pages, the localized words for a failure and the
// "Hand to Persona" switch. The same JSON fields, states and HTTP codes come from either implementation, so every
// client keeps working with no client change when the official package supplies iMessage.
//
//   - moduleIMessageSurface wraps the compiled-in module's imessagewire.Remote (the built-in row); its explanations
//     are the module's existing Chinese byte-parity text and ignore the request language.
//   - *providerReader is the host bridge for the approved official package row: it asks the picked Mac directly with
//     the scoped reader reads (connector.list, connector.chats, connector.older, never keep) and renders the new
//     hub-imessage.* catalog keys in the request language.
type imessageSurface interface {
	Machine() string
	Check(ctx context.Context)
	Detail(ctx context.Context, lang i18n.Lang) imessagewire.Detail
	ChatsPage(ctx context.Context, limit int, before string) (any, error)
	MessagesPage(ctx context.Context, chat string, limit int, before string) (any, error)
	Explain(err error, lang i18n.Lang) string
	SetAI(on bool)
	AI() bool
}

// moduleIMessageSurface adapts the built-in module Remote to imessageSurface. The Remote already owns its status
// loop, its Chinese explanations and its AI state; lang is accepted for interface symmetry and intentionally ignored
// so the built-in answers are byte-identical to before this slice.
type moduleIMessageSurface struct {
	r imessagewire.Remote
}

var _ imessageSurface = moduleIMessageSurface{}

func (s moduleIMessageSurface) Machine() string { return s.r.Machine() }

func (s moduleIMessageSurface) Check(ctx context.Context) { s.r.Check(ctx) }

func (s moduleIMessageSurface) Detail(ctx context.Context, _ i18n.Lang) imessagewire.Detail {
	return s.r.Detail(ctx)
}

func (s moduleIMessageSurface) ChatsPage(ctx context.Context, limit int, before string) (any, error) {
	return s.r.ChatsPage(ctx, limit, before)
}

func (s moduleIMessageSurface) MessagesPage(ctx context.Context, chat string, limit int, before string) (any, error) {
	return s.r.MessagesPage(ctx, chat, limit, before)
}

func (s moduleIMessageSurface) Explain(err error, _ i18n.Lang) string { return s.r.Explain(err) }

func (s moduleIMessageSurface) SetAI(on bool) { s.r.SetAI(on) }

func (s moduleIMessageSurface) AI() bool { return s.r.AI() }

// imessageSurface returns the surface the routes serve now, or nil when no Messages provider is configured (the
// routes answer 404 not_configured exactly as before). It takes imessageSettingsMu to read h.imessageProvider; callers
// that already hold the lock (the settings/delete transitions and applyIMessage) use imessageSurfaceLocked.
func (h *Manager) imessageSurface() imessageSurface {
	if err := h.imessageSettingsMu.lock(context.Background()); err != nil {
		return nil
	}
	defer h.imessageSettingsMu.unlock()
	return h.imessageSurfaceLocked()
}

// imessageSurfaceLocked is imessageSurface with imessageSettingsMu held by the caller. The arbitration is the slice
// contract (#16271, T16271-6):
//
//   - the compiled-in module Remote serves only while the registry row that owns id imessage is the built-in row (or
//     the row is absent on a build that includes the module);
//   - the providerReader bridge serves only when the current row is an enabled, approved official package AND the
//     connector actively registered under id imessage is that row's own package connector (found through
//     extensions.ownerOf);
//   - otherwise there is no surface and the routes answer 404 not_configured.
//
// Checking the live connector's owner rather than trusting the row plus the bridge pointer alone makes the
// arbitration fail closed: a package registration that was rejected, never happened (a missing connector) or whose
// connector contribution is disabled/absent must not expose direct provider reads, and a stale module Remote must
// not keep serving after an installed package row owns the id. The atomic hand-off keeps exactly one connector at
// every step; in the brief intermediate state where the installed row is committed but its package connector has not
// replaced the retained Remote yet, neither branch selects a surface (the reconciliation is synchronous).
func (h *Manager) imessageSurfaceLocked() imessageSurface {
	row := h.imessageRow()
	var live connector.Connector
	if h.connectors != nil {
		live = h.connectors.Get(imessagewire.ID)
	}
	if row == nil || row.Record.Source == extension.SourceBuiltin {
		if r, ok := live.(imessagewire.Remote); ok && r != nil {
			return moduleIMessageSurface{r: r}
		}
		return nil
	}
	p := h.imessageProvider.Load()
	if p == nil || !row.Record.Enabled || !approvedIMessageProvider(row.Record, h.marketSpec) {
		return nil
	}
	// The approved row must own the connector that is actually live in the registry. ownerOf matches the exact
	// registered pointer against the row's hubExtension connectors, so a retained module Remote (no extension
	// owner) or no connector at all fails this check.
	owner := h.extensions.ownerOf(live)
	if owner == nil || owner.id != row.Record.ID {
		return nil
	}
	return p
}

// stopIMessageProviderForShutdown cancels the host Messages bridge's status loop and clears the pointer when the
// manager's Run ends. The loop is also parented to the Run context in newProviderReader; clearing here mirrors the
// manager's other owned loops and releases the reader (and its call path to the Mac) with the manager instead of
// letting the detached loop keep polling (#16271, T16271-6 round-1 lifecycle finding).
func (h *Manager) stopIMessageProviderForShutdown() {
	if err := h.imessageSettingsMu.lock(context.Background()); err != nil {
		return
	}
	defer h.imessageSettingsMu.unlock()
	h.replaceIMessageProviderLocked(nil)
}

// imessageProviderMachineOnline pokes the providerReader's status loop when the Mac it reads just connected, the same
// event the connector registry delivers to the module Remote via Registry.MachineOnline (NodeConnected in serve.go).
// The bridge is not itself a registered connector (the package's proc.Conn is), so it needs the event source hooked
// explicitly.
func (h *Manager) imessageProviderMachineOnline(machine string) {
	if err := h.imessageSettingsMu.lock(context.Background()); err != nil {
		return
	}
	defer h.imessageSettingsMu.unlock()
	if p := h.imessageProvider.Load(); p != nil {
		p.MachineOnline(machine)
	}
}
