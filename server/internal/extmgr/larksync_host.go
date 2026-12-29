package extmgr

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extmgr/syncsucc"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// The extension manager's side of the Lark user sync (internal/modules/lark/larksync, #13404): a thin Host adapter
// and lazy lookup of the module's service behind botport. With the lark module left out or switched off, larkSync
// returns nil, no routes or connector are registered, and the scheduler loop does nothing.

var _ larksyncwire.Store = (*db.DB)(nil)

type larkSyncHost struct{ h *Manager }

func (a larkSyncHost) HasSettings() bool { return a.h.store != nil }

func (a larkSyncHost) Setting(ctx context.Context, key string, out any) (bool, error) {
	return a.h.store.Setting(ctx, key, out)
}

func (a larkSyncHost) PutSetting(ctx context.Context, key string, v any) error {
	return a.h.store.PutSetting(ctx, key, v)
}

func (a larkSyncHost) SyncStore() larksyncwire.Store {
	st, _ := a.h.store.(larksyncwire.Store)
	return st
}

func (a larkSyncHost) SealSecret(plain string) (string, error) { return a.h.sealKey(plain) }

func (a larkSyncHost) OpenSecret(sealed string) (string, error) { return a.h.openKey(sealed) }

func (a larkSyncHost) PrimaryApp(ctx context.Context) (appID, secret, domain string) {
	return a.h.botAppCredentials(ctx)
}

func (a larkSyncHost) PrimaryTokens(ctx context.Context) larksyncwire.TokenSource {
	return a.h.botAppTokens(ctx)
}

func (a larkSyncHost) Registrar() botport.SyncRegistrar {
	r := a.h.registrar()
	if r == nil {
		return nil
	}
	return r
}

func (a larkSyncHost) RegisteredDomain(region string) string { return a.h.registeredDomain(region) }

func (a larkSyncHost) CanWrite(r *http.Request) bool {
	p := principalOf(r.Context())
	return p.Role == roleFull && p.Extension == ""
}

func (a larkSyncHost) RunContext() context.Context { return a.h.ctx }

func (a larkSyncHost) Logf(format string, args ...any) { a.h.logf(format, args...) }

func (a larkSyncHost) BotLang(ctx context.Context) i18n.Lang { return a.h.botLang(ctx) }

func (a larkSyncHost) UserLang() i18n.Lang { return a.h.userLang() }

func (a larkSyncHost) Audit(ctx context.Context, action string, detail map[string]any) {
	a.h.auditBot(ctx, botRecord{action: action, detail: detail})
}

func (a larkSyncHost) KBKick(connectorID string, scope connectorwire.Scope) {
	a.h.kbKick(connectorID, scope)
}

func (a *larkSyncHost) EmitLarkMessages(binding string, msgs []larksyncwire.Message) {
	if a == nil || a.h == nil {
		return
	}
	a.h.emitLarkMessages(binding, msgs)
}

func (a larkSyncHost) PushLocalized(build func(i18n.Lang) map[string]any, collapseID string) {
	a.h.pushLocalized(build, collapseID)
}

func (a larkSyncHost) IsMember() bool { return a.h.isMember() }

// larkSync returns this manager's Lark user sync service, or nil when the lark module is absent or switched off.
func (h *Manager) larkSync() botport.SyncService {
	if !botport.Available(h.modules()) {
		return nil
	}
	h.bots.syncMu.Lock()
	defer h.bots.syncMu.Unlock()
	if h.bots.sync == nil {
		h.bots.sync = botport.NewSyncService(&larkSyncHost{h})
	}
	return h.bots.sync
}

func (h *Manager) larkSyncRoutes(api *http.ServeMux) {
	if svc := h.larkSync(); svc != nil {
		svc.Routes(api)
	}
}

func (h *Manager) larkSyncConnector() connectorwire.Connector {
	if svc := h.larkSync(); svc != nil {
		return svc.Connector()
	}
	return nil
}

func (h *Manager) larkSyncLoop(ctx context.Context) {
	if svc := h.larkSync(); svc != nil {
		svc.Loop(ctx)
	}
}

func (h *Manager) larkSyncPrimaryTier(ctx context.Context) string {
	if svc := h.larkSync(); svc != nil {
		return svc.PrimaryTier(ctx)
	}
	return larksyncwire.TierDocs
}

func (a larkSyncHost) UpdateSettingWithPushes(ctx context.Context, key string, at time.Time, edit func(json.RawMessage) (json.RawMessage, []assistantwire.Notification, error)) error {
	if store, ok := a.h.store.(sourceSyncNoticeStore); ok {
		return store.UpdateSettingWithPushes(ctx, key, at, edit)
	}
	return nil
}

// BodylessKBItems reads link-only document and meeting stubs recorded in the knowledge base by other connectors so
// Lark sync (including docs_standard bindings) can backfill their content through links_queue. Returns nil without
// failing the sync run when the knowledge base is disabled or offline.
func (a larkSyncHost) BodylessKBItems(ctx context.Context, excludeSource string, limit int) ([]kbwire.Item, error) {
	if a.h == nil || a.h.kbOff() {
		return nil, nil
	}
	var res assistantwire.KBBodylessItemsResult
	err := a.h.kbAsk(ctx, assistantwire.MethodKBBodylessItems, assistantwire.KBBodylessItemsParams{
		Kinds:         []assistantwire.KBEntityKind{"docs", "meetings"},
		ExcludeSource: excludeSource,
		Limit:         limit,
	}, &res)
	if err != nil {
		if kbOffline(err) {
			return nil, nil
		}
		return nil, err
	}
	out := make([]kbwire.Item, 0, len(res.Items))
	for _, row := range res.Items {
		var at time.Time
		if row.At != "" {
			at, _ = time.Parse(time.RFC3339, row.At)
		}
		out = append(out, kbwire.Item{
			Kind:   row.Kind.String(),
			ID:     row.ID.String(),
			Source: row.Source,
			URL:    row.URL,
			At:     at,
		})
	}
	return out, nil
}

// SyncSuccessor implements the sync service's successor port. The manager supplies the runtime; the handover
// orchestration, source check and records handle live in extmgr/syncsucc.
func (a larkSyncHost) SyncSuccessor(context.Context) (larksyncwire.SyncSuccessor, error) {
	decl, ok := botport.SyncSuccessorDeclaration()
	if !ok || !botport.Available(a.h.modules()) || a.h.extensions == nil {
		return nil, larksyncwire.ErrNoSuccessor
	}
	successor := syncsucc.New(&syncRuntime{h: a.h}, string(decl.ExtensionID), larksyncwire.ErrNoSuccessor)
	return wireSuccessor{successor}, nil
}

// successorRule builds the generic connector rule from the module declaration.
func (h *Manager) successorRule() syncsucc.Rule {
	decl, _ := botport.SyncSuccessorDeclaration() // without one the rule matches nothing
	return syncsucc.NewRule(string(decl.ExtensionID), string(decl.ConnectorID))
}

// wireSuccessor presents the subpackage successor through the pure wire contract the sync module consumes.
type wireSuccessor struct{ s *syncsucc.Successor }

func (w wireSuccessor) VerifyToken(ctx context.Context) (larksyncwire.SuccessorExtensionID, error) {
	id, err := w.s.VerifyToken(ctx)
	return larksyncwire.SuccessorExtensionID(id), err
}
func (w wireSuccessor) Stop(ctx context.Context) (larksyncwire.SyncRecords, error) {
	return w.s.Stop(ctx)
}
func (w wireSuccessor) Start(ctx context.Context) (larksyncwire.SyncRecords, error) {
	return w.s.Start(ctx)
}
func (w wireSuccessor) Records(ctx context.Context) (larksyncwire.SyncRecords, error) {
	return w.s.Records(ctx)
}

// savedSyncOwner is the saved owner and its extension, for the registration and removal rules. No such store: nobody.
func (h *Manager) savedSyncOwner(ctx context.Context) (owner, extensionID string, err error) {
	st, ok := h.store.(larksyncwire.Store)
	if !ok {
		return "", "", nil
	}
	tenure, err := st.LarkSyncTenure(ctx)
	return string(tenure.Owner), string(tenure.Extension), err
}

// syncRuntime adapts the Manager to the successor runtime port.
type syncRuntime struct{ h *Manager }

func (r *syncRuntime) Record(_ context.Context, id string) (extension.Record, bool) {
	if r.h.extensions == nil || r.h.extensions.reg == nil {
		return extension.Record{}, false
	}
	p := r.h.extensions.reg.SnapshotExact(id)
	if p == nil {
		return extension.Record{}, false
	}
	return p.Record, true
}

func (r *syncRuntime) Proc(id string) *host.Proc {
	hp := r.h.extensions.get(id)
	if hp == nil {
		return nil
	}
	return hp.proc
}

func (r *syncRuntime) Apply(ctx context.Context, id string) error {
	r.h.extensions.apply(ctx, id)
	return nil
}

func (r *syncRuntime) StopRuntime(_ context.Context, id string) error {
	r.h.stopSyncSuccessor(id)
	return nil
}

func (r *syncRuntime) Backend() syncsucc.Backend {
	b, _ := r.h.opts.Store.(syncsucc.Backend)
	return b
}

func (r *syncRuntime) VerifyToken(ctx context.Context) error {
	_, err := r.h.testBotTokenSource(ctx)
	return err
}

// stopSyncSuccessor removes the extension's connectors through the gated removal and stops its process, matching
// applyRuntime's teardown. The connector gate leaves the hub's own connector in place before handover.
func (h *Manager) stopSyncSuccessor(id string) {
	if h.extensions == nil {
		return
	}
	h.extensions.mu.Lock()
	hp := h.extensions.byID[id]
	h.extensions.mu.Unlock()
	if hp == nil {
		return
	}
	for _, c := range hp.conns {
		h.removeExtensionConnector(c.ID())
	}
	hp.stop()
}
