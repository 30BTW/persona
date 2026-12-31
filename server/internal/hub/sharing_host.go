package hub

import (
	"context"
	"io/fs"
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	artifactowner "github.com/nwverse/persona/server/internal/hub/artifacts"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/publicshare"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// sharingHost adapts *Hub to the one-way publicshare.Host port. The hub core
// owns principal/credential verification, live revocation checks, stores and
// machine/topology facts; publicshare assembles its own admission, site and
// revocation-notification flows from them.
type sharingHost struct{ h *Hub }

var _ publicshare.Host = sharingHost{}

func (a sharingHost) HubID() string           { return a.h.hubID() }
func (a sharingHost) IsMember() bool          { return a.h.peerComponent().IsMember() }
func (a sharingHost) Logf(f string, x ...any) { a.h.logf(f, x...) }
func (a sharingHost) RequestLang(r *http.Request) i18n.Lang {
	return a.h.requestLang(r)
}
func (a sharingHost) WebDist() fs.FS { return webDist }

func (a sharingHost) Config() *publicshare.ConfigView {
	if a.h.cfg == nil {
		return nil
	}
	c := a.h.cfg
	v := &publicshare.ConfigView{
		Listen:             c.Listen,
		PublicURL:          c.PublicURL,
		TLSListen:          c.Public.TLSListen,
		Advertise:          append([]string(nil), c.Public.Advertise...),
		LinkAdvertise:      append([]string(nil), c.Public.LinkAdvertise...),
		PrivateNetworkOnly: c.Security.PrivateNetworkOnly,
		Dir:                c.dir,
		SandboxOrigin:      c.SandboxOrigin,
		PreviewDomain:      c.Preview.Domain,
	}
	if c.Sharing != nil {
		v.HasSharing = true
		v.SharingPublicOrigin = c.Sharing.PublicOrigin
		v.SharingIngressKey = c.Sharing.IngressKey
	}
	if c.Artifacts != nil {
		v.ArtifactsPublicOrigin = c.Artifacts.PublicOrigin
		v.ArtifactsAliases = append([]string(nil), c.Artifacts.AliasOrigins...)
	}
	return v
}

func (a sharingHost) OtherOriginChecksValid() bool {
	if a.h.cfg == nil {
		return true
	}
	c := *a.h.cfg
	view := artifactConfigView{cfg: &c, sharingCleared: true}
	return artifactowner.ValidateConfig(c.Artifacts, view) == nil && c.checkPreview() == nil && c.checkSandboxOrigin() == nil
}

func (a sharingHost) HasStore() bool { return a.h.store != nil }
func (a sharingHost) Setting(ctx context.Context, key string, out any) (bool, error) {
	return a.h.store.Setting(ctx, key, out)
}
func (a sharingHost) PutSetting(ctx context.Context, key string, v any) error {
	return a.h.store.PutSetting(ctx, key, v)
}
func (a sharingHost) DeviceTokens(ctx context.Context) ([]db.DeviceToken, error) {
	return a.h.store.DeviceTokens(ctx)
}

// sharing returns the lazily-built stateful sharing/site service.
func (h *Hub) sharing() *publicshare.Sharing {
	if s := h.sharingService.Load(); s != nil {
		return s
	}
	s := publicshare.NewSharing(sharingHost{h: h})
	if h.sharingService.CompareAndSwap(nil, s) {
		return s
	}
	return h.sharingService.Load()
}

// shareRoutingStore and managerShareHandleStore stay in the root because devices_handover.go,
// devices_calls.go and the package-hub fake stores type-assert against them.
type shareRoutingStore interface {
	ShareRouting(ctx context.Context, issuer, machine, manager string) (db.ShareRoute, error)
	RetireShareMachine(ctx context.Context, issuer, machine string) error
	ShareManagerByHandle(ctx context.Context, handle []byte) (string, error)
	VerifyShareAuthority(ctx context.Context, manager string, authority devicewire.ShareAuthority) error
}

type managerShareHandleStore interface {
	EnsureManagerShareHandle(ctx context.Context, manager string) ([]byte, error)
}

func (h *Hub) shareRoutingStore() shareRoutingStore { s, _ := h.store.(shareRoutingStore); return s }
func (h *Hub) managerShareHandleStore() managerShareHandleStore {
	s, _ := h.store.(managerShareHandleStore)
	return s
}

func (h *Hub) retireShareMachine(ctx context.Context, id string) error {
	if s := h.shareRoutingStore(); s != nil {
		return s.RetireShareMachine(ctx, h.hubID(), id)
	}
	return nil
}

func (a sharingHost) SharePrincipal(ctx context.Context) (string, string, string, bool) {
	p, ok := ctx.Value(principalKey{}).(principal)
	return p.ID, p.Role, p.Kind, ok
}

func (a sharingHost) OwnerAuthStore() httpauth.ShareOwnerAuthStore {
	if s := a.h.ownerAuthStore(); s != nil {
		return s
	}
	return nil
}

func (a sharingHost) SingleOwnerFenceStore() httpauth.ShareSingleOwnerFenceStore {
	if s := a.h.singleOwnerClaimStore(); s != nil {
		return s
	}
	return nil
}

func (a sharingHost) FirstShareEnrollStore() httpauth.ShareFirstEnrollStore {
	s, _ := a.h.store.(httpauth.ShareFirstEnrollStore)
	return s
}

func (a sharingHost) GatewayRoutingStore() httpauth.ShareRoutingStore {
	if s := a.h.shareRoutingStore(); s != nil {
		return s
	}
	return nil
}

func (a sharingHost) ShareMachineState(id string) (bool, bool, string) {
	h := a.h
	m := h.localMachine(id)
	owner := h.machineOwner(id)
	if m == nil {
		return false, false, owner
	}
	m.mu.Lock()
	derived := m.derived
	m.mu.Unlock()
	return true, derived || m.kind() == viaHub, owner
}

func (a sharingHost) AdmitAdmin(w http.ResponseWriter, r *http.Request) (string, bool) {
	session, ok := a.h.adminSession(w, r)
	if !ok {
		return "", false
	}
	return session.IDHash, true
}
func (a sharingHost) AdminWriteCheck(r *http.Request) (string, error) { return adminWriteCheck(r) }

func (a sharingHost) IsAssistantSession(machine, session string) bool {
	if machine == "" || session == "" {
		return false
	}
	if a.h.isMainOn(machine, session) {
		return true
	}
	m := a.h.localMachine(machine)
	if m == nil {
		return false
	}
	for _, s := range m.keptSessions() {
		if s.SessionID == session {
			return s.Assistant || m.isAssistant(s)
		}
	}
	return false
}

func (a sharingHost) MachineUntrusted(id string) bool { return a.h.machineUntrusted(id) }
func (a sharingHost) IsMachineRevoked(id string) bool { return a.h.isRevokedID(id) }

func (a sharingHost) ShareDelegation() publicshare.ShareDelegationStore {
	s, _ := a.h.store.(publicshare.ShareDelegationStore)
	return s
}

func (a sharingHost) ShareRouting() publicshare.ShareRoutingStore {
	if s := a.h.shareRoutingStore(); s != nil {
		return s
	}
	return nil
}

func (a sharingHost) ManagerOwner() publicshare.ManagerOwnerStore {
	s, _ := a.h.store.(publicshare.ManagerOwnerStore)
	return s
}

func (a sharingHost) ManagerPresence(id string) (bool, bool) {
	h := a.h
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	c := h.bus.current[id]
	if c == nil || c.ended || c.replaced {
		return false, false
	}
	return true, slices.Contains(c.presence.Capabilities, devicewire.SharingCapability)
}
func (a sharingHost) ManagerCaller(id string) buswire.Caller { return a.h.managerCaller(id) }
func (a sharingHost) BusIdentities(ctx context.Context) ([]db.BusIdentity, error) {
	bs := a.h.busStore()
	if bs == nil {
		return nil, publicshare.ErrNoBusStore
	}
	return bs.BusIdentities(ctx)
}

func (a sharingHost) LocalMachine(id string) publicshare.MachineView {
	if m := a.h.localMachine(id); m != nil {
		return machineView{m}
	}
	return nil
}
func (a sharingHost) MachinesNow() []publicshare.MachineView {
	ms := a.h.machinesNow()
	out := make([]publicshare.MachineView, 0, len(ms))
	for _, m := range ms {
		out = append(out, machineView{m})
	}
	return out
}
func (a sharingHost) AdminMachines() []publicshare.AdminMachineView {
	ms := a.h.adminMachines()
	out := make([]publicshare.AdminMachineView, 0, len(ms))
	for _, m := range ms {
		out = append(out, adminMachineView{m})
	}
	return out
}
func (a sharingHost) MachineOwner(mid string) string { return a.h.machineOwner(mid) }
func (a sharingHost) FetchManagerInventory(ctx context.Context, managerID, adminHash, machineID string, includeShares bool) (publicshare.InventoryResponse, bool) {
	inv, ok := a.h.fetchManagerSharingInventory(ctx, managerID, adminHash, machineID, includeShares)
	if !ok {
		return publicshare.InventoryResponse{}, false
	}
	return publicshare.InventoryResponse{
		Ownerships: toInventorySessions(inv.Ownerships),
		Candidates: toInventorySessions(inv.Candidates),
		Sessions:   toInventorySessions(inv.Sessions),
	}, true
}
func (a sharingHost) SharingCapableManagers() []string { return a.h.sharingCapableManagers() }
func (a sharingHost) DevicesOwner() string             { return a.h.devicesOwner() }
func (a sharingHost) MachineNamesAndLiveSessions() (map[string]string, map[string]proto.Session) {
	return a.h.machineNamesAndLiveSessions()
}

func (a sharingHost) MeshCenterHubs() []publicshare.HubRecordView {
	v := a.h.topologyView()
	if v == nil {
		return nil
	}
	self := a.h.hubID()
	var out []publicshare.HubRecordView
	for _, id := range v.ReachableIDs() {
		if id == self {
			continue
		}
		if vh := v.Hub(id); vh != nil && vh.Reachable && vh.Rec != nil && vh.Rec.Center == self {
			out = append(out, hubRecordView{vh.Rec})
		}
	}
	return out
}
func (a sharingHost) CenterID() string { return a.h.peerComponent().CenterID() }
func (a sharingHost) Record(id string) publicshare.HubRecordView {
	if r := a.h.peerComponent().RecordOf(id); r != nil {
		return hubRecordView{r}
	}
	return nil
}
func (a sharingHost) TLSPin() (int, string)                    { return a.h.tlsPin() }
func (a sharingHost) PushConfigNow()                           { a.h.pushDevicesConfigNow() }
func (a sharingHost) MeshTouch()                               { a.h.peerComponent().MeshTouch() }
func (a sharingHost) MemberRefuses(w http.ResponseWriter) bool { return a.h.memberRefuses(w) }
func (a sharingHost) MemberForward(next http.Handler) http.Handler {
	return a.h.memberForward(next)
}
func (a sharingHost) ServeReviewSite(w http.ResponseWriter, r *http.Request) {
	a.h.serveReviewSite(w, r)
}
func (a sharingHost) HandlePublicReviewAPI(w http.ResponseWriter, r *http.Request) {
	a.h.handlePublicReviewAPI(w, r)
}

func (a sharingHost) PushAlert(kind, level string, system bool, build publicshare.Localized, collapseID string, allowed map[string]bool) {
	if a.h.push == nil {
		return
	}
	p := pushPolicy{kind: kind, level: level, system: system}
	a.h.push.sendFromPolicy("", p, localized(build), collapseID, nil, quietNone, func(d Device) bool {
		return d.CredentialID != "" && allowed[d.CredentialID]
	}, nil)
}
func (a sharingHost) NotifyCredentials(kind string, build publicshare.Localized, allowed map[string]bool) {
	a.h.notifyWSForCredentials(kind, localized(build), allowed)
}

// --- view adapters ---

type machineView struct{ m *Machine }

func (v machineView) ID() string                    { return v.m.cfg.ID }
func (v machineView) KeptSessions() []proto.Session { return v.m.keptSessions() }

type adminMachineView struct{ m adminMachine }

func (v adminMachineView) ID() string   { return v.m.ID }
func (v adminMachineView) Name() string { return v.m.Name }
func (v adminMachineView) Online() bool { return v.m.Online }

type hubRecordView struct{ r *federation.Record }

func (v hubRecordView) HubID() string          { return v.r.HubID }
func (v hubRecordView) Center() string         { return v.r.Center }
func (v hubRecordView) SharingOrigin() string  { return v.r.SharingOrigin }
func (v hubRecordView) SharingDedicated() bool { return v.r.SharingDedicated }
func (v hubRecordView) ShareOrigins() []string { return v.r.ShareOrigins }
func (v hubRecordView) AppOrigins() []string   { return v.r.AppOrigins }
func (v hubRecordView) Endpoints() []string    { return v.r.Endpoints }

func toInventorySessions(in []managerInventorySession) []publicshare.InventorySession {
	if len(in) == 0 {
		return nil
	}
	out := make([]publicshare.InventorySession, len(in))
	for i, s := range in {
		out[i] = publicshare.InventorySession(s)
	}
	return out
}
