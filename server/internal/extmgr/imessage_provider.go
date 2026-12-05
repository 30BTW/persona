package extmgr

// Manager-side scope of the official iMessage package (#16271): who may supply the Messages reader on a Mac, which
// nodes may run the package's node program, and exactly which node RPCs the package's hub program may make
// (T16271-4). The node-side hand-off (the built-in reader yielding to a running package) is T16271-3 in
// internal/node; the package's connector registration and the atomic exactly-one swap are T16271-5.
//
// T16271-6 adds providerReader: the host-side imessageSurface bridge for an approved installed row. It asks the picked
// Mac directly through the same imessageCall path the module Remote uses, with only the app's own scoped reads
// (connector.list for status, connector.chats and connector.older for pages; never keep), decodes into the
// imessagewire contract types and maps answers and failures to the same JSON, states and HTTP codes as the built-in.
// The Hand-to-Persona registry hold and the nodes.call not_handed gate are T16271-7.

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connector/proc"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/imessagewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// approvedIMessageProvider says rec is the official Messages package: the row of id imessage installed on this
// machine from the official market, verified with the official signing key or a retired one (officialPackage). A
// local upload, a private market's package, an upload or a remote plugin of the same id is never the approved
// provider, even when it carries the id and a node program.
func approvedIMessageProvider(rec extension.Record, specOf func(string) (string, bool)) bool {
	return rec.ID == imessagewire.ID && officialPackage(rec, specOf)
}

// applyIMessageProvider reconciles the host-side Messages surface for an installed imessage row that owns the id
// (applyIMessage's non-built-in branch, which holds imessageSettingsMu). The package's own connector is registered by
// the generic extension path (extensions.go builds its proc.Conn and addExtensionConnector atomically swaps the
// module Remote for it via Registry.Replace); here the providerReader bridge is created or replaced for the row's
// picked Mac so /api/v1/imessage keeps answering from the package's scoped reader on every build, including
// persona_core_only. Any row that is not an enabled approved official provider with exactly one picked Mac stops the
// bridge and leaves h.imessageProvider nil; the routes then answer 404 not_configured as before.
func (h *Manager) applyIMessageProvider(p *extension.Extension) {
	ctx := context.Background()
	// Every exit reconciles the registry switch after the bridge/fence state is settled. addExtensionConnector
	// registers the Messages package off for the pre-bridge ownership window; this is the point where the package is
	// allowed to run again at the derived value (stored generic switch AND Hand-to-Persona/visibility AND readiness).
	settle := func() { h.applyIMessageHold(ctx) }
	if p == nil || !p.Record.Enabled || !approvedIMessageProvider(p.Record, h.marketSpec) {
		h.replaceIMessageProviderLocked(nil)
		settle()
		return
	}
	var cfg struct {
		Machines []string `json:"machines"`
	}
	_ = json.Unmarshal(p.Record.Config, &cfg)
	if len(cfg.Machines) == 0 || cfg.Machines[0] == "" {
		h.replaceIMessageProviderLocked(nil)
		settle()
		return
	}
	machineID := cfg.Machines[0]
	name := machineID
	if m := h.localMachine(machineID); m != nil {
		name = m.name()
	}
	if cur := h.imessageProvider.Load(); cur != nil && cur.machineID == machineID {
		// The same Mac: keep the reader and its status loop; re-apply the saved Hand-to-Persona choice and fence.
		on, err := h.imessageAI(ctx)
		if err != nil {
			on = false
			h.imessageAIPending.Store(true)
		}
		h.imessageArchive.init(on, h.store)
		cur.SetAI(on)
		settle()
		return
	}
	reader := newProviderReader(h, machineID, name)
	on, err := h.imessageAI(ctx)
	if err != nil {
		on = false
		h.imessageAIPending.Store(true)
	}
	// Initialize the archive fence BEFORE the bridge is published and the hold is released (I3: a runnable package
	// implies the fence generation matches the stored Hand-to-Persona choice).
	h.imessageArchive.init(on, h.store)
	reader.SetAI(on)
	h.replaceIMessageProviderLocked(reader)
	// Publish the bridge first so the derivation reads the new atomic AI state, then reconcile the registry switch.
	settle()
}

// replaceIMessageProviderLocked swaps the bridge. Callers hold imessageSettingsMu (applyIMessage / the shutdown and
// machine-online paths); the pointer itself is atomic so lock-free readers never see a torn or half-replaced value.
// The old reader's status loop is stopped so a replaced or removed provider never keeps polling the Mac.
func (h *Manager) replaceIMessageProviderLocked(next *providerReader) {
	if old := h.imessageProvider.Load(); old != nil {
		old.stop()
	}
	h.imessageProvider.Store(next)
}

// Messages connector regimes classify which kind of connector currently holds id imessage, because the
// package-only hold equation applies only to the approved package regime; the compiled-in module Remote keeps its
// previous in-module Hand-to-Persona path and its registry switch is exactly the stored generic choice. They are
// plain int constants (not a named primitive type) so the archguard app-named-primitive ratchet for this package
// does not grow.
const (
	imessageRegimeNone     = iota // no connector registered under the id
	imessageRegimeBuiltin         // the compiled-in imessagewire.Remote
	imessageRegimePackage         // the approved official package's proc.Conn owned by the current row, enabled and with a picked Mac
	imessageRegimeOther           // a proc.Conn owned by the current row, but the row is not an approved enabled provider with a Mac
	imessageRegimeOutgoing        // a proc.Conn whose owner is no longer the current row (a rollback/restart swap in flight)
)

// imessageSwitchRecord is the single derived view of the Messages switch state. It is written only under
// connectorChange(imessage).mu and read lock-free by the content gate, the owner switch and the list presentation.
type imessageSwitchRecord struct {
	regime    int
	known     bool // the stored generic choice G was read and preferences are not unread
	generic   bool // G: the owner's Settings › Connectors choice
	unread    bool // the generic settings record could not be read
	ready     bool // the provider bridge is published (package regime); a non-nil bridge implies the archive fence is initialized
	effective bool // E: the value derived for connector.Registry's switch of id imessage
	hostOff   bool // Registry.off["imessage"] was last written by the package/outgoing derivation and may differ from G
	// visibilityCapable is the live imessage connector's manifest declaring connector.CapInboxVisibility, the
	// positive provider-side term of V. It is sampled from the connector reference during derivation under
	// connectorChange(imessage).mu and published atomically so the lock-free readers can combine it with a live
	// config read in imessageVisibilityBlockedLockFree without calling connector.Registry.Get/All (which take
	// Registry.mu). The capability changes only at registration/replacement, and every such transition re-derives.
	visibilityCapable bool
	// visibilityBlocked is the authoritative V sample at the last derivation (config predicate plus the
	// Registry-backed capability read, taken under ch.mu in the documented lock order). The derived E uses it; the
	// lock-free gate/predicate use the live config plus visibilityCapable so a config change closes the gate before
	// the next reconcile.
	visibilityBlocked bool
}

// imessageRowPickedMac returns the first picked Mac of the current imessage row's config ("" when the row or its
// machines config is absent/empty).
func (h *Manager) imessageRowPickedMac(row *extension.Extension) string {
	if row == nil {
		return ""
	}
	var cfg struct {
		Machines []string `json:"machines"`
	}
	_ = json.Unmarshal(row.Record.Config, &cfg)
	if len(cfg.Machines) == 0 {
		return ""
	}
	return cfg.Machines[0]
}

// imessageRegimeOf classifies the live connector c under id imessage. The id's Registry.off map is shared by the
// module Remote and the package proc.Conn, so every derivation must first know which regime owns the id.
func (h *Manager) imessageRegimeOf(c connector.Connector) int {
	if c == nil {
		return imessageRegimeNone
	}
	if _, ok := c.(imessagewire.Remote); ok {
		return imessageRegimeBuiltin
	}
	if _, ok := c.(*proc.Conn); !ok {
		// Production registers only the module Remote or the package proc.Conn under the id; an unknown connector
		// (test probes) follows the base generic-switch behaviour.
		return imessageRegimeBuiltin
	}
	owner := h.extensions.ownerOf(c)
	row := h.imessageRow()
	if owner != nil && row != nil && owner.id == row.Record.ID {
		if row.Record.Source != extension.SourceBuiltin && row.Record.Enabled &&
			approvedIMessageProvider(row.Record, h.marketSpec) && h.imessageRowPickedMac(row) != "" {
			return imessageRegimePackage
		}
		return imessageRegimeOther
	}
	// The proc.Conn is not in the current runtime's connector set: applyRuntime deleted the old hubExtension before
	// removing its connectors (a package restart) or a rollback is swapping it for the built-in Remote.
	return imessageRegimeOutgoing
}

// imessageHeldBy reports the package-only hold for one published bridge snapshot: its Hand-to-Persona atomic is
// off, or Inbox visibility blocks the imessage source. It reads only the bridge atomic, the manager config and the
// atomically published switch record (the visibility capability bit); it takes no connector-Registry lock and does
// not call Registry.Get/Enabled/All. The authoritative Registry-backed V is sampled only inside the ch.mu-held
// derivation (imessageSwitchLocked).
func (h *Manager) imessageHeldBy(p *providerReader) bool {
	return p != nil && (!p.AI() || h.imessageVisibilityBlockedLockFree())
}

// imessageHeld reports whether the published Messages provider bridge is held (Hand to Persona off or an Inbox
// visibility block). It is the spec-required lock-free slice predicate (id guard plus one atomic bridge snapshot);
// the registry derivation uses the fuller regime equation in imessageSwitchLocked.
func (h *Manager) imessageHeld(id string) bool {
	if id != imessagewire.ID {
		return false
	}
	return h.imessageHeldBy(h.imessageProvider.Load())
}

// imessageSwitchLocked is the ONE derivation of the effective registry switch E for id imessage and the owner-facing
// record S. Callers hold connectorChange(imessage).mu (restore, commit and the hold reconciler). It stores the
// record atomically, invokes the test trace under the same lock and returns E. Every registry write for the id
// comes from this result or from the base StartOff for an unread/registration state (invariant I1).
//
//	Package:          E = ¬U ∧ G ∧ B≠nil ∧ B.AI ∧ ¬V   (B≠nil implies the archive fence is initialized, I3)
//	Outgoing:         E = false
//	Builtin/Other/None: E = ¬U ∧ G                      (the base behaviour; the built-in enforces AI in-module, I4)
func (h *Manager) imessageSwitchLocked(c connector.Connector, generic, unread bool) bool {
	rec := imessageSwitchRecord{
		regime:            h.imessageRegimeOf(c),
		known:             !unread,
		generic:           generic && !unread,
		unread:            unread,
		visibilityCapable: imessageConnectorVisibilityCapable(c),
	}
	switch rec.regime {
	case imessageRegimePackage:
		p := h.imessageProvider.Load()
		rec.ready = p != nil
		rec.hostOff = true
		// Authoritative V sampled under ch.mu; inboxVisibilityBlocksSource takes the connector Registry RLock,
		// which the documented lock order allows after connectorChange(imessage).mu. The lock-free readers instead
		// combine the live config with rec.visibilityCapable (imessageVisibilityBlockedLockFree).
		rec.visibilityBlocked = h.inboxVisibilityBlocksSource(imessagewire.ID)
		rec.effective = !unread && generic && p != nil && p.AI() && !rec.visibilityBlocked
	case imessageRegimeOutgoing:
		if prev := h.imessageSwitch.Load(); prev != nil {
			rec.known, rec.generic = prev.known, prev.generic
			rec.visibilityCapable = prev.visibilityCapable
		}
		rec.hostOff = true
		rec.effective = false
	default:
		rec.effective = !unread && generic
	}
	h.imessageSwitch.Store(&rec)
	if h.imessageSwitchTrace != nil {
		h.imessageSwitchTrace(rec)
	}
	return rec.effective
}

// imessageConnectorVisibilityCapable reports whether the registered connector c's manifest declares the Inbox
// visibility provider capability (the positive term of V). It reads the connector's stable manifest reference and
// takes no Registry lock; imessageSwitchLocked already holds connectorChange(imessage).mu and received the live c.
func imessageConnectorVisibilityCapable(c connector.Connector) bool {
	return c != nil && c.Manifest().Has(connector.CapInboxVisibility)
}

// imessageMarkHostOffLocked records that the id's registry switch is entering the package-derived host-off state
// (addExtensionConnector StartOff's the id before registration). It preserves the last known owner choice so a
// rejected registration or rollback can release exactly G without another store read. Callers hold
// connectorChange(imessage).mu.
func (h *Manager) imessageMarkHostOffLocked() {
	rec := imessageSwitchRecord{}
	if prev := h.imessageSwitch.Load(); prev != nil {
		rec = *prev
	}
	rec.hostOff = true
	rec.effective = false
	h.imessageSwitch.Store(&rec)
	if h.imessageSwitchTrace != nil {
		h.imessageSwitchTrace(rec)
	}
}

// connectorSettingsRead carries a settings read the caller already performed (addExtensionConnector reads once
// before the registry mutation) so the reconciler does not read the store a second time under the lock.
type connectorSettingsRead struct {
	cs  connectorSettings
	err error
}

// applyIMessageHold re-derives and applies the effective registry switch of the Messages connector after a
// Hand-to-Persona, visibility, bridge or ownership transition. It takes connectorChange(imessage).mu; AI-path
// callers hold imessageSettingsMu first, preserving the lock order imessageSettingsMu -> connectorChange.mu.
func (h *Manager) applyIMessageHold(ctx context.Context) {
	ch := h.connectorChange(imessagewire.ID)
	ch.mu.Lock()
	defer ch.mu.Unlock()
	h.applyIMessageHoldLocked(ctx, ch, nil)
}

// applyIMessageHoldLocked is the lock-held reconciler. The caller holds ch.mu (applyIMessageHold or a
// registration/removal path that already locked the per-id change lock). read supplies the registration's own
// settings read; nil means the reconciler uses the recorded G or reads the store.
func (h *Manager) applyIMessageHoldLocked(ctx context.Context, ch *connectorChange, read *connectorSettingsRead) {
	const id = imessagewire.ID
	if h.connectors == nil {
		return
	}
	c := h.connectors.Get(id)
	prev := h.imessageSwitch.Load()
	if c == nil {
		// No connector: the content gate fails closed on the missing Package record; keep the owner choice and
		// hostOff marker for the next registration or rollback release.
		rec := imessageSwitchRecord{regime: imessageRegimeNone, effective: false}
		if prev != nil {
			rec.known, rec.generic, rec.hostOff = prev.known, prev.generic, prev.hostOff
		}
		h.imessageSwitch.Store(&rec)
		if h.imessageSwitchTrace != nil {
			h.imessageSwitchTrace(rec)
		}
		return
	}
	regime := h.imessageRegimeOf(c)
	if regime == imessageRegimeOutgoing {
		// The departing package must stay off for the atomic Replace/Remove; the derive copies the recorded G.
		h.imessageSwitchLocked(c, prevGeneric(prev), false)
		if h.connectors.Enabled(id) {
			if err := h.connectors.SetEnabled(id, false); err != nil {
				h.logf("imessage: outgoing switch off: %v", err)
			}
		}
		return
	}
	// A base regime (Builtin/Other) with no package hold recorded owns its switch through the ordinary restore and
	// commit paths: no store read and no registry write here, so pure built-in flows are unchanged (I4).
	if regime != imessageRegimePackage && (prev == nil || !prev.hostOff) {
		return
	}
	var generic bool
	switch {
	case read != nil:
		if read.err != nil {
			h.imessageFailSettingsReadLocked(ch, c)
			return
		}
		generic = h.connectorOn(read.cs, id)
	case prev != nil && prev.known && !ch.preferencesUnread:
		// The stored generic choice is already in the record (a commit/restore derived it): no extra store read.
		// This keeps a rollback release working when the settings store is temporarily unreadable.
		generic = prev.generic
	default:
		cs, err := h.readConnectorSettings(context.WithoutCancel(ctx))
		if err != nil {
			h.imessageFailSettingsReadLocked(ch, c)
			return
		}
		ch.preferencesUnread = false
		generic = h.connectorOn(cs, id)
	}
	ch.preferencesUnread = false
	on := h.imessageSwitchLocked(c, generic, false)
	if h.connectors.Enabled(id) != on {
		if err := h.connectors.SetEnabled(id, on); err != nil {
			h.logf("imessage: switch reconcile: %v", err)
		}
	}
}

// prevGeneric returns the last recorded owner generic choice for an Outgoing derive; the connector default is on.
func prevGeneric(prev *imessageSwitchRecord) bool {
	if prev != nil {
		return prev.generic
	}
	return true
}

// imessageFailSettingsReadLocked fails closed exactly as restoreConnectorPreferences does: mark preferences
// unread, StartOff the connector and arm the pending retry/list restore, and record the unread derivation.
func (h *Manager) imessageFailSettingsReadLocked(ch *connectorChange, c connector.Connector) {
	id := c.ID()
	ch.preferencesUnread = true
	h.connectors.StartOff(id)
	h.connectorSettingsPending.Store(true)
	h.imessageSwitchLocked(c, false, true)
}

// imessageContentHanded is the single-snapshot content gate for nodes.call. It is lock-free apart from atomic
// loads and the config read: one bridge snapshot B (presence and the live Hand-to-Persona AI atomic), the live
// visibility predicate (config plus the record's published capability bit) and one switch record rec carrying the
// Package regime and the derived effective registry switch E (the value the ch.mu-held reconciler applies to
// connector.Registry). It never calls Registry.Get/Enabled/All, so an off AI flip closes the gate at the surface
// atomic before its reconcile can acquire ch.mu (I5), and a visibility config change closes it via the live config
// before the enforce reconcile. connector.list is not a content method and is gated only by the scope check.
func (h *Manager) imessageContentHanded() bool {
	p := h.imessageProvider.Load()
	if p == nil || !p.AI() || h.imessageVisibilityBlockedLockFree() {
		return false
	}
	rec := h.imessageSwitch.Load()
	return rec != nil && rec.regime == imessageRegimePackage && rec.ready && rec.effective
}

// setIMessageAI flips the Messages surface's Hand-to-Persona atomic and, only for the package providerReader
// surface, immediately reconciles the registry switch before the caller's fallible store/fence steps. For the
// compiled-in module surface this is exactly s.SetAI(on): the built-in enforces the choice inside its own Remote
// and its registry switch remains the stored generic choice, so the built-in path is unchanged (I4). Callers hold
// imessageSettingsMu on the route/transition paths; the reconcile takes connectorChange(imessage).mu in the
// mandated order.
func (h *Manager) setIMessageAI(ctx context.Context, s imessageSurface, on bool) {
	s.SetAI(on)
	if _, ok := s.(*providerReader); ok {
		h.applyIMessageHold(context.WithoutCancel(ctx))
	}
}

// imessageContentMethod reports whether method returns conversation content rather than the connector.list status
// read. The Hand-to-Persona hold gates exactly the four content reads the package contract scopes to keep=contacts.
func imessageContentMethod(method string) bool {
	switch method {
	case imessagewire.MethodChats, imessagewire.MethodOlder, imessagewire.MethodChanges, imessagewire.MethodSearch:
		return true
	}
	return false
}

// providerReader is the host bridge for the approved official package's reader: the app's /api/v1/imessage routes
// ask the picked Mac through the same imessageCall -> plugin.node.call {id: imessage} path the module Remote uses,
// with only connector.list (status) and connector.chats/older (the app's pages, every conversation; no keep). Its
// Check maps the list answer exactly as modules/imessage Remote.Check does, and Explain renders the new
// hub-imessage.* keys; the zh-Hans text is byte-equal to the built-in Remote's hard-coded Chinese.
type providerReader struct {
	machineID string
	name      string // the Mac's display name, used in the owner-facing text
	call      imessagewire.Caller
	userLang  func() i18n.Lang

	mu       sync.Mutex
	status   string // the ReaderState / connectorwire state string for Detail
	errText  string // the last rendered failure or the reader's own entry error (Check-time, user language)
	guide    []string
	via      string
	lastSync time.Time
	reason   error // the mapped list-call failure, for request-language re-rendering in Detail
	noEntry  bool  // the last list had no imessage entry: not_a_mac, re-rendered per request language

	ai   atomic.Bool
	poke chan struct{} // wakes the status loop early (a page read failed, or the Mac connected)
	stop context.CancelFunc
	done chan struct{} // closed when run returns (stopped on replacement/removal or manager shutdown)
}

var _ imessageSurface = (*providerReader)(nil)

// How often the provider status loop checks: the same cadence as the module Remote's Run (5 minutes when all is
// well, 1 minute while the status is not ok).
var (
	providerCheckOK    = 5 * time.Minute
	providerCheckRetry = time.Minute
)

// newProviderReader builds the bridge with the checking state and starts its status loop. The loop's context is
// parented to the manager's Run context (h.ctx, set by Manager.Run) so ending the manager cancels the loop even if
// the bridge is not replaced first; the reader's own cancel (p.stop) stops it on replacement/removal. In tests that
// never call Run h.ctx is nil and the loop lives on context.Background until the test cleanup stops it.
func newProviderReader(h *Manager, machineID, name string) *providerReader {
	parent := h.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	p := &providerReader{
		machineID: machineID,
		name:      name,
		call:      h.imessageCall(machineID),
		userLang:  h.userLang,
		poke:      make(chan struct{}, 1),
		stop:      cancel,
		done:      make(chan struct{}),
		status:    connectorwire.StateError,
		errText: i18n.T(h.userLang(), "hub-imessage.checking",
			i18n.Args{"name": name}),
	}
	p.ai.Store(true) // the stored Hand-to-Persona choice is applied by the caller immediately after construction
	go p.run(ctx)
	return p
}

func (p *providerReader) Machine() string { return p.machineID }

func (p *providerReader) SetAI(on bool) { p.ai.Store(on) }

func (p *providerReader) AI() bool { return p.ai.Load() }

// MachineOnline pokes the loop when the reader's Mac just connected (NodeConnected ->
// Manager.imessageProviderMachineOnline), the way the registry delivers MachineOnline to the module Remote.
func (p *providerReader) MachineOnline(id string) {
	if id == p.machineID {
		p.pokeCheck()
	}
}

// pokeCheck wakes the status loop if it is waiting; a full poke channel means a wake is already pending.
func (p *providerReader) pokeCheck() {
	select {
	case p.poke <- struct{}{}:
	default:
	}
}

// run checks now and then until stopped: 5 minutes when the status is ok, 1 minute otherwise, and immediately when
// poked by a failed page read or the Mac connecting. It reads status only, never message content.
func (p *providerReader) run(ctx context.Context) {
	defer close(p.done)
	for {
		p.Check(ctx)
		wait := providerCheckOK
		p.mu.Lock()
		if p.status != string(imessagewire.ReaderStateOK) {
			wait = providerCheckRetry
		}
		p.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-p.poke:
		case <-time.After(wait):
		}
	}
}

// Check asks the Mac whether its Messages can be read and keeps the answer for Detail, mirroring the module
// Remote.Check line for line over the imessagewire contract types.
func (p *providerReader) Check(ctx context.Context) {
	var list imessagewire.ReaderList
	err := p.call(ctx, imessagewire.MethodList, map[string]any{}, &list)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.guide, p.via = nil, ""
	p.reason, p.noEntry = nil, false
	if err != nil {
		p.status = connectorwire.StateError
		p.reason = err
		p.errText = p.explain(err, p.userLang())
		return
	}
	for _, entry := range list.Connectors {
		if entry.ID == imessagewire.ReaderID(imessagewire.ID) {
			p.status = string(entry.State)
			p.errText = string(entry.Error)
			p.guide = entry.Guide
			p.via = entry.Via
			if entry.State == imessagewire.ReaderStateOK {
				p.lastSync = time.Now().UTC()
			}
			return
		}
	}
	p.status = connectorwire.StateNotConfigured
	p.noEntry = true
	p.errText = i18n.T(p.userLang(), "hub-imessage.not_a_mac", i18n.Args{"name": p.name})
}

// Detail is the status for the app. Synthesized failure text is re-rendered in the request language (the background
// Check stores the user language for the connector row); the reader's own entry error and guide are copied verbatim,
// exactly as the module Remote copies them.
func (p *providerReader) Detail(_ context.Context, lang i18n.Lang) imessagewire.Detail {
	p.mu.Lock()
	defer p.mu.Unlock()
	d := imessagewire.Detail{
		Machine: p.name,
		Status:  p.status,
		Error:   p.errText,
		Guide:   slices.Clone(p.guide),
		Via:     p.via,
		AI:      p.ai.Load(),
	}
	switch {
	case p.status == connectorwire.StateError && p.reason != nil:
		d.Error = p.explain(p.reason, lang)
	case p.status == connectorwire.StateNotConfigured && p.noEntry:
		d.Error = i18n.T(lang, "hub-imessage.not_a_mac", i18n.Args{"name": p.name})
	}
	return d
}

// lastCheck returns the reader's most recent connector.list answer as the connectors-list row presents it while
// the registry hold masks the connector's own disabled status: the state string, the stored error text and cloned
// guide/via. It takes only the reader's mutex; the request-language re-rendering of synthesized failures happens
// in Detail for the /api/v1/imessage route, while the list row shows the last check's stored words exactly as the
// module Remote's Status does for its row.
func (p *providerReader) lastCheck() (status, errText string, guide []string, via string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.status, p.errText, slices.Clone(p.guide), p.via
}

// ChatsPage is the app's conversation page: connector.chats with id/limit/before and no keep (every conversation,
// as the built-in Messages view reads).
func (p *providerReader) ChatsPage(ctx context.Context, limit int, before string) (any, error) {
	var page imessagewire.ChatsPage
	err := p.readPage(ctx, imessagewire.MethodChats, map[string]any{
		"id": imessagewire.ID, "limit": limit, "before": before,
	}, &page)
	return page, err
}

// MessagesPage is one conversation's page: the id shape is checked before anything is sent to the Mac, then
// connector.older with id/chat/limit/before.
func (p *providerReader) MessagesPage(ctx context.Context, chat string, limit int, before string) (any, error) {
	if !imessagewire.ValidChat(chat) {
		return imessagewire.MessagesPage{}, imessagewire.ErrNoChat
	}
	var page imessagewire.MessagesPage
	err := p.readPage(ctx, imessagewire.MethodOlder, map[string]any{
		"id": imessagewire.ID, "chat": chat, "limit": limit, "before": before,
	}, &page)
	return page, err
}

// readPage runs a content read and wakes an immediate status Check on the failures the built-in Remote also refreshes
// for (missing permission, old node, offline), so the status and the settings steps catch up with the page error.
func (p *providerReader) readPage(ctx context.Context, method string, params map[string]any, out any) error {
	err := p.call(ctx, method, params, out)
	if errors.Is(err, imessagewire.ErrNoPermission) || errors.Is(err, imessagewire.ErrNodeTooOld) || errors.Is(err, imessagewire.ErrOffline) {
		p.pokeCheck()
	}
	return err
}

// Explain is err in the request language for the app; the zh-Hans renderings are byte-equal to the module Remote's
// hard-coded Chinese explanations for the same Mac name.
func (p *providerReader) Explain(err error, lang i18n.Lang) string {
	return p.explain(err, lang)
}

func (p *providerReader) explain(err error, lang i18n.Lang) string {
	nameArgs := i18n.Args{"name": p.name}
	switch {
	case errors.Is(err, imessagewire.ErrOffline):
		return i18n.T(lang, "hub-imessage.offline", nameArgs)
	case errors.Is(err, imessagewire.ErrNodeTooOld):
		return i18n.T(lang, "hub-imessage.node_too_old", nameArgs)
	case errors.Is(err, imessagewire.ErrNoPermission):
		return i18n.T(lang, "hub-imessage.no_permission", nameArgs)
	case errors.Is(err, imessagewire.ErrNoChat):
		return i18n.T(lang, "hub-imessage.no_chat", nameArgs)
	case errors.Is(err, imessagewire.ErrReaderNotRunning):
		return i18n.T(lang, "hub-imessage.reader_starting", nameArgs)
	default:
		return i18n.T(lang, "hub-imessage.read_failed", i18n.Args{"name": p.name, "error": err.Error()})
	}
}

// builtinNodeHandoffs are the built-in program ids whose node program an installed package of the same id may replace
// on a node that announces them in node.info's builtin_handoffs (internal/node/builtin.go). The manager table mirrors
// the node's fixed table so both sides apply the hand-off and its scope to the same ids. Only imessage is handed
// off; cua, ego and iphone are never added.
var builtinNodeHandoffs = []string{imessagewire.ID}

// builtinNodeHandoff reports whether id is one of the built-in programs a package may take over.
func builtinNodeHandoff(id string) bool {
	return slices.Contains(builtinNodeHandoffs, id)
}

// handsOff reports whether m's node announced id in node.info's builtin_handoffs. An older node omits the additive
// field, so the manager never starts the package's node program there: the node keeps answering through its built-in
// reader and the machine row says its personad is too old.
func (m *Machine) handsOff(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Contains(m.info.BuiltinHandoffs, id)
}

// imessageNodeCallScope is the scoped reader contract for the official package's hub program calling nodes.call for
// id imessage (design §3): connector.list is the status read and needs no keep mode; the content reads
// (connector.chats/older/changes/search) are allowed only with keep=contacts, the conversations with contacts the
// assistant may use. The host's own Messages view reads every conversation (keep all) through the module Remote's
// imessageCall path and never passes this gate. Every other method or keep mode is permission_denied.
//
// The additional content condition that Hand to Persona is on and Inbox visibility does not block imessage is
// enforced right after this scope check in nodesCall with the imessagewire.CodeNotHanded error (T16271-7).
func imessageNodeCallScope(method string, params json.RawMessage) error {
	var p struct {
		Keep string `json:"keep"`
	}
	_ = json.Unmarshal(params, &p)
	switch method {
	case imessagewire.MethodList:
		return nil
	case imessagewire.MethodChats, imessagewire.MethodOlder, imessagewire.MethodChanges, imessagewire.MethodSearch:
		if p.Keep == imessagewire.KeepContacts {
			return nil
		}
	}
	return &rpc.Error{Code: extension.CodePermissionDenied, Message: "nodes.call: the Messages reader answers only connector.list, and connector.chats/older/changes/search with keep contacts"}
}
