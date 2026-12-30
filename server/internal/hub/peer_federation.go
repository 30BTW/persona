package hub

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/machineremove"
	"github.com/nwverse/persona/server/internal/hub/peercount"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/mdns"
	"github.com/nwverse/persona/server/internal/wireids"
)

// federationPort adapts *Hub to federation.Host. The embedded *Hub promotes the
// methods whose signatures already match; private-type crossings are bridged.
type federationPort struct{ *Hub }

func (p federationPort) HubID() string                             { return p.Hub.hubID() }
func (p federationPort) HubName() string                           { return p.Hub.hubName() }
func (p federationPort) HubNameOf(id string) string                { return p.Hub.hubNameOf(id) }
func (p federationPort) ContextLang(ctx context.Context) i18n.Lang { return p.Hub.contextLang(ctx) }
func (p federationPort) EnterWS() bool                             { return p.Hub.enterWS() }
func (p federationPort) FleetRegroup()                             { p.Hub.fleetRegroup() }
func (p federationPort) ForgetToken(id string)                     { p.Hub.devtok.devices.ForgetDevice(id) }
func (p federationPort) ForgetUnknownTokens(hs []string)           { p.Hub.devtok.devices.ForgetMissing(hs) }
func (p federationPort) HubLabel(id string) string                 { return p.Hub.hubLabel(id) }
func (p federationPort) Version() string                           { return p.Hub.version }
func (p federationPort) PublicCertificate() *tls.Certificate {
	p.Hub.public.mu.RLock()
	defer p.Hub.public.mu.RUnlock()
	return p.Hub.public.certificate
}
func (p federationPort) AllowPublicPlaintext() bool {
	return p.Hub.cfg != nil && p.Hub.cfg.Security.AllowPublicPlaintext
}
func (p federationPort) PlaintextLinkConfig() federation.PlaintextLinkConfig {
	if p.Hub.cfg == nil {
		return federation.PlaintextLinkConfig{}
	}
	return federation.PlaintextLinkConfig{
		Allow:     p.Hub.cfg.Mesh.Plaintext.Allow,
		Advertise: p.Hub.cfg.Mesh.Plaintext.Advertise,
	}
}
func (p federationPort) IsContainerGateway(ip netip.Addr) bool { return p.Hub.adminGateway(ip) }
func (p federationPort) PeerRequestForwarded(r *http.Request) bool {
	_, ok := forwardedOf(r)
	return ok
}
func (p federationPort) EndpointList() []federation.EndpointInfo {
	eps := p.Hub.endpointList()
	out := make([]federation.EndpointInfo, 0, len(eps))
	for _, e := range eps {
		out = append(out, federation.EndpointInfo{Scheme: e.Scheme, URL: e.URL})
	}
	return out
}
func (p federationPort) SourceIsPublic(r *http.Request) bool {
	return p.Hub.sourceOf(r) == sourcePublic
}
func (p federationPort) AuthSourceKey(r *http.Request) string { return authSourceKey(r) }

func (p federationPort) Store() federation.TokenStore {
	if s, ok := p.Hub.store.(federation.TokenStore); ok {
		return s
	}
	return nil
}
func (p federationPort) StoreDB() *db.DB {
	if pg, ok := p.Hub.store.(*db.DB); ok {
		return pg
	}
	return nil
}
func (p federationPort) PeerStore() federation.PeerStore     { return p.Hub.peerStore() }
func (p federationPort) CenterStore() federation.CenterStore { return p.Hub.centerStore() }
func (p federationPort) RecordStore() federation.RecordStore {
	if p.Hub.store == nil {
		return nil
	}
	return p.Hub.store
}

func (p federationPort) CenterChangedEffects(oldCenter, newCenter string) {
	p.Hub.centerChangedEffects(oldCenter, newCenter)
}
func (p federationPort) SendLinkEndpoints() { p.Hub.sendLinkEndpoints() }
func (p federationPort) AssistantUpdated()  { p.Hub.assistantUpdated() }
func (p federationPort) RawStore() any      { return p.Hub.store }
func (p federationPort) OnSelfFenced() {
	h := p.Hub
	h.forceAssistantUpdated()
	h.devicesConfigChanged()
	h.dropAppConnections("dr_self_fenced")
	h.fleetRegroup()
}

func (p federationPort) LookupCredential(ctx context.Context, token string) (any, federation.Principal, bool) {
	pr, local, _ := p.Hub.lookupToken(ctx, token)
	return pr, federation.Principal{
		ID: pr.ID, Name: pr.Name, Role: pr.Role, Kind: pr.Kind, PairHash: pr.PairHash, Machine: pr.Machine,
	}, local
}
func (p federationPort) PeerCredential(id federation.PeerIdentity) any { return principalOfPeer(id) }
func (p federationPort) RequestAllowed(f federation.Principal, method, path string) bool {
	return allowed(principal{Role: f.Role}, method, path)
}
func (p federationPort) DeviceAccessDenied(w http.ResponseWriter) {
	writeErr(w, http.StatusForbidden, errors.New("this device can only read and answer"))
}
func (p federationPort) AdmitClient(w http.ResponseWriter, r *http.Request, credential any) *http.Request {
	pr, _ := credential.(principal)
	return p.Hub.admitClient(w, r, pr)
}
func (p federationPort) RequestSigned(r *http.Request) bool {
	return principalOf(r.Context()).signed != nil
}

func (p federationPort) ServeLocalRequest(w http.ResponseWriter, r *http.Request, next http.Handler, local, signed bool) {
	if !signed {
		r = p.Hub.stripUnknownLocalManager(r)
	}
	if local {
		next.ServeHTTP(w, r)
		return
	}
	authed := p.Hub.localAuthedAPIHandler()
	if authed == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	principal := principalOf(r.Context())
	// Authenticated responses must not be cached by a browser/shared cache, including signed-URL views.
	observed := httpauth.AuthenticatedWriter(w, principal.signed != nil)
	p.Hub.observeClientRequest(authed, observed, r, principal)
}

func (p federationPort) ServeLocalAPI(w http.ResponseWriter, r *http.Request) {
	authed := p.Hub.localAuthedAPIHandler()
	if authed == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	authed.ServeHTTP(w, r)
}

func (p federationPort) ManagerKnownForRequest(r *http.Request) bool {
	named := namedManager(r)
	return named == "" || p.Hub.knownManager(r.Context(), named)
}
func (p federationPort) View() *federation.TopologyView           { return p.Hub.mesh.view.Load() }
func (p federationPort) IndexPeerMachines(idx *peercount.Index)   { p.Hub.indexPeerMachines(idx) }
func (p federationPort) RouteMachines() []federation.RouteMachine { return p.Hub.routeMachines() }
func (p federationPort) RecordFacts() federation.RecordFacts {
	h := p.Hub
	return federation.RecordFacts{
		Endpoints:    h.meshEndpoints(false),
		Machines:     h.recordEntries(),
		AppOrigins:   h.localArtifactAppOrigins(),
		ShareOrigins: h.sharing().LocalPublicShareOrigins(),
	}
}
func (p federationPort) CenterRecordFacts(ctx context.Context) federation.CenterRecordFacts {
	h := p.Hub
	c := federation.CenterRecordFacts{}
	if origin, _, dedicated := h.sharing().SharingOriginTarget(); origin != "" {
		c.SharingOrigin = origin
		c.SharingDedicated = dedicated
	}
	if origin := h.artifactsOrigin(); origin != "" {
		c.ArtifactsOrigin = origin
		c.ArtifactsAliasOrigins = h.localArtifactsAliasOrigins()
		c.ArtifactsAllowIndexing = h.cfg != nil && h.cfg.Artifacts != nil && h.cfg.Artifacts.AllowIndexing
	}
	c.SignIn = h.meshSignInIdentity(ctx)
	c.RevokedMachines, c.RevokedNodeUIDs = h.trust.revocations.Snapshot()
	c.RevokedEntries = h.trust.revocations.SnapshotEntries(h.machinesWithUID)
	return c
}
func (p federationPort) BeginMeshPersist(onDefer func()) (func(), bool) {
	if !p.Hub.quiesce.beginOrDefer(onDefer) {
		return nil, false
	}
	return p.Hub.quiesce.end, true
}
func (p federationPort) SyncCenterRevocations(rec *federation.Record) {
	go p.Hub.syncCenterMachineRevocations(rec)
}

func (p federationPort) PrincipalOf(ctx context.Context) federation.Principal {
	pr := principalOf(ctx)
	return federation.Principal{ID: pr.ID, Name: pr.Name, Role: pr.Role, Kind: pr.Kind, PairHash: pr.PairHash, Machine: pr.Machine}
}

func (p federationPort) NewPairCode(ctx context.Context, machine string) (any, error) {
	return p.Hub.newPairCode(ctx, machine)
}
func (p federationPort) MachineRemove(ctx context.Context, from string, params json.RawMessage) (any, error) {
	return machineremove.Serve(ctx, removePort{p.Hub}, from, params)
}
func (p federationPort) MachineRevoke(ctx context.Context, from string, params json.RawMessage) (any, error) {
	return machineremove.ServeRevoke(ctx, revokePort{p.Hub}, wireids.HubID(from), params)
}
func (p federationPort) MachineUnrevoke(ctx context.Context, from string, params json.RawMessage) (any, error) {
	return machineremove.ServeUnrevoke(ctx, revokePort{p.Hub}, wireids.HubID(from), params)
}

// peerComponent constructs the federation Peer exactly once. Federation owns
// its runtime state directly with no pointer view back into h.mesh.
func (h *Hub) peerComponent() *federation.Peer {
	h.peerFedOnce.Do(func() {
		h.peerFed = federation.NewPeer(federationPort{h}, &h.tunnel, federation.DecodeMachineCfg[MachineConfig], &h.admin.dr)
		h.registerArtifactMeshHandlers(h.peerFed)
	})
	return h.peerFed
}

var _ federation.Host = federationPort{}

// Uppercase Host forwards for Hub methods that remain lowercase in root.
func (p federationPort) MeshRebuild()                   { p.Hub.meshRebuild() }
func (p federationPort) IsDeviceRevoked(id string) bool { return p.Hub.devtok.devices.Revoked(id) }
func (p federationPort) Revoked(id string)              { p.Hub.revoked(id) }
func (p federationPort) SecurityError(w http.ResponseWriter, r *http.Request, st int, code string, f int) {
	p.Hub.securityError(w, r, st, code, f)
}
func (p federationPort) SealKey(s string) (string, error) { return p.Hub.sealKey(s) }
func (p federationPort) OpenKey(s string) (string, error) { return p.Hub.openKey(s) }
func (p federationPort) TLSPin() (int, string)            { return p.Hub.tlsPin() }
func (p federationPort) TLSPins() (int, string, string)   { return p.Hub.tlsPins() }
func (p federationPort) UserLang() i18n.Lang              { return p.Hub.userLang() }
func (p federationPort) Logf(format string, args ...any)  { p.Hub.logf(format, args...) }

func (p federationPort) PeerProxyModifyResponse(res *http.Response) error { return finishUpgrade(res) }
func (p federationPort) PeerProxyError(w http.ResponseWriter, r *http.Request, err error) {
	p.Hub.peerProxyError(w, r, err)
}

func (p federationPort) WSDone() { p.Hub.wsHandlers.Done() }

func (p federationPort) WithPublicProxy(ctx context.Context) context.Context {
	return context.WithValue(ctx, publicProxyKey{}, true)
}

// Thin root facades for the converged peer core, retained for root white-box
// tests and shared root-gateway call sites.

// revocationResendEvery keeps the mutable test override in the root while the
// federation ticker reads the same interval through the Host.
var revocationResendEvery = 5 * time.Minute

// HubID exports the id for federation link back-references in tests.
func (h *Hub) HubID() string { return h.hubID() }

// peerStore is where the mesh keeps its peers and pairing codes (internal/db/peers.go on Postgres; tests have their
// own). It is not part of Store so the many test stores need not implement it: a hub whose store lacks it cannot pair.
type peerStore interface {
	Peers(ctx context.Context) ([]db.Peer, error)
	SavePeer(ctx context.Context, p db.Peer) error
	UpdatePeerSeen(ctx context.Context, hubID, name string, endpoints []string) error
	DeletePeer(ctx context.Context, hubID string) (bool, error)
	CreatePeerCode(ctx context.Context, hash string, expiresAt time.Time) error
	PeerCodeValid(ctx context.Context, hash string) (bool, error)
	RedeemPeerCode(ctx context.Context, codeHash string, p db.Peer, cred db.DeviceToken, credHash string) (bool, error)
	PrunePeerCodes(ctx context.Context, before time.Time) error
}

func (h *Hub) peerStore() peerStore {
	ps, _ := h.store.(peerStore)
	return ps
}

// centerStore keeps the group's center (mesh_group.go), the credentials handed to the center and the connectors this
// hub dials (service.go): internal/db/center.go, migration 0191. Optional like peerStore.
type centerStore interface {
	MeshGroup(ctx context.Context, self string) (center string, term int64, ok bool, err error)
	SaveMeshGroup(ctx context.Context, self, center string, term int64) error
	AppTokens(ctx context.Context) ([]db.ExportedToken, error)
	ImportDeviceTokens(ctx context.Context, list []db.ExportedToken) (int, error)
	RevokedAppTokens(ctx context.Context) ([]db.ExportedToken, error)
	ApplyRevokedTokens(ctx context.Context, list []db.ExportedToken) ([]string, error)
	ConnectorCredential(ctx context.Context, machine string) (*db.ConnectorCredential, error)
	SaveConnectorCredential(ctx context.Context, c db.ConnectorCredential) error
	DeleteConnectorCredential(ctx context.Context, machine string) (bool, error)
}

// Asserted here because centerStore() finds out at run time: a method gone astray would turn the whole of it off.
var _ centerStore = (*db.DB)(nil)

func (h *Hub) centerStore() centerStore {
	cs, _ := h.store.(centerStore)
	return cs
}

// centerChangedEffects runs the hub-local app/device effects of a center switch.
// Federation owns the rest of the switch sequence and notifies the assistant.
func (h *Hub) centerChangedEffects(oldCenter, newCenter string) {
	self := h.hubID()
	switch {
	case oldCenter == self && newCenter != self:
		h.logf("mesh: this hub is a member now: its apps go to the center, its computers too")
		h.dropAppConnections("this hub joined a group: the center serves the apps now")
		h.fleetRegroup()
	case oldCenter != self && newCenter == self:
		h.logf("mesh: this hub is the center now")
		h.dropAppConnections("this hub is the center now")
		h.fleetRegroup()
	case oldCenter != newCenter:
		h.dropAppConnections("the group has another center") // passing on to the old one: reconnect to the new one
	}
}

// Reconnect both local and proxied clients after a center change.
func (h *Hub) dropAppConnections(why string) {
	h.peerComponent().DropProxied()
	h.mu.Lock()
	gone := slices.Collect(maps.Keys(h.clients))
	h.mu.Unlock()
	for _, c := range gone {
		if c.conn != nil {
			go c.conn.Close(websocket.StatusServiceRestart, why)
		}
	}
}

// meshSettle: how long a hub that starts with peers waits for a link before driving its computers.
const meshSettle = 10 * time.Second

// Advertise both discovery names with the same identity. Pairing still requires a code.
const meshService = "_persona-hub._tcp"

func (h *Hub) runDiscovery(ctx context.Context) {
	// The TLS port and pin are known once startPublic ran; a hub without TLS cannot be paired, so it only listens.
	port, fp := h.tlsPin()
	var txt map[string]string
	if port > 0 && fp != "" && !federation.LoopbackOnly(h.cfg.Public.TLSListen) {
		txt = map[string]string{"hub_id": h.hubID(), "name": clip(h.hubName(), 60), "tls": strconv.Itoa(port), "fp": fp, "v": clip(h.version, 60)}
	}
	discovery := &compatibleDiscovery{publish: h.discovered}
	browse := func(service, label string) {
		var announcement *mdns.Service
		if txt != nil {
			id := txt["hub_id"]
			announcement = &mdns.Service{Instance: id, Type: service, Host: "persona-" + shortID(id), Port: port, TXT: txt}
		}
		cache := meshBrowseCache{publish: func(e mdns.Entry) {
			discovery.found(service + "/" + strings.ToLower(e.Instance))(e)
		}}
		defer cache.close()
		err := mdns.Run(ctx, mdns.Options{Advertise: announcement, Browse: service, Found: cache.found,
			Logf: func(format string, args ...any) { h.logf("mdns: "+format, args...) }})
		if err != nil && ctx.Err() == nil {
			h.logf("mesh: %s discovery off: %v", label, err)
		}
	}
	go browse(compat.DiscoveryService, "compatibility")
	browse(meshService, "LAN")
}

// The browser owns DNS TTLs. The admin list has a shorter ten-minute lease
// and needs the previous identity when an instance clears or changes its TXT.
type meshBrowseCache struct {
	mu        sync.Mutex
	instances map[string]*meshAdvertisement
	publish   func(mdns.Entry)
}

type meshAdvertisement struct {
	id    string
	timer *time.Timer
}

func (c *meshBrowseCache) found(e mdns.Entry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := strings.ToLower(e.Instance)
	id := e.TXT["hub_id"]
	life := time.Until(e.Seen.Add(10 * time.Minute))
	if old := c.instances[key]; old != nil {
		old.timer.Stop()
		if id != old.id || e.TTL == 0 || life <= 0 {
			c.withdraw(key, old.id)
		}
	}
	if id == "" || e.TTL == 0 || life <= 0 {
		return
	}
	ad := &meshAdvertisement{id: id}
	ad.timer = time.AfterFunc(life, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.instances[key] == ad {
			c.withdraw(key, id)
		}
	})
	meshPut(&c.instances, key, ad)
	c.publish(e)
}

func (c *meshBrowseCache) withdraw(key, id string) {
	delete(c.instances, key)
	c.publish(mdns.Entry{Instance: key, TXT: map[string]string{"hub_id": id}})
}

func (c *meshBrowseCache) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, ad := range c.instances {
		ad.timer.Stop()
		c.withdraw(key, ad.id)
	}
}

// discovered keeps (or, on a goodbye, drops) a hub heard on the LAN.
func (h *Hub) discovered(e mdns.Entry) {
	id := e.TXT["hub_id"]
	if id == "" || id == h.hubID() {
		return
	}
	ms := &h.mesh
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if e.TTL == 0 {
		delete(ms.discovered, id)
		return
	}
	if _, known := ms.discovered[id]; !known && len(ms.discovered) >= 64 {
		return // a LAN full of them: the ones already listed are enough
	}
	port := e.Port
	if p, err := strconv.Atoi(e.TXT["tls"]); err == nil && p > 0 && p <= 65535 {
		port = p
	}
	if port < 1 || port > 65535 {
		delete(ms.discovered, id)
		return
	}
	d := federation.DiscoveredHub{HubID: id, Name: e.TXT["name"], TLSPort: port, FP: e.TXT["fp"], Version: e.TXT["v"], Seen: e.Seen}
	for _, a := range e.Addrs {
		if a.Is6() && a.Zone() != "" {
			continue // a link-local address only works with its interface: no use to the admin page
		}
		d.Addresses = append(d.Addresses, "https://"+net.JoinHostPort(a.Unmap().String(), strconv.Itoa(port)))
	}
	sort.Slice(d.Addresses, func(i, j int) bool {
		return federation.EndpointKindOf(d.Addresses[i]) < federation.EndpointKindOf(d.Addresses[j])
	})
	meshPut(&ms.discovered, id, d)
}

// discoveredHubs is what the admin page lists as found on the LAN: not this hub, not the paired ones, heard lately.
func (h *Hub) discoveredHubs() []federation.DiscoveredHub {
	ms := &h.mesh
	ms.mu.Lock()
	snapshot := maps.Clone(ms.discovered)
	ms.mu.Unlock()
	out := []federation.DiscoveredHub{}
	for id, d := range snapshot {
		// The browser refreshes unchanged records silently and emits a goodbye on expiry.
		if _, paired := h.peerComponent().PairedWith(id); paired {
			continue
		}
		d.Addresses = nonNilSlice(d.Addresses)
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name || out[i].Name == out[j].Name && out[i].HubID < out[j].HubID
	})
	return out
}

// peerRoutes are the mesh's routes on the API: the link and pairing between hubs.
func (h *Hub) peerRoutes(api *http.ServeMux) {
	api.HandleFunc("GET "+federation.PeerPath, func(w http.ResponseWriter, r *http.Request) {
		h.peerComponent().ServePeer(w, r)
	})
	api.HandleFunc("POST "+federation.PeerPairPath, h.peerComponent().ServePeerPair)
}

func shortID(hubID string) string {
	return hubID[:min(len(hubID), 6)]
}
