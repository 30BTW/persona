// Package artifacts owns the Hub's published-page artifact business state and decisions.
//
//persona:layer application
package artifacts

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	artifactapp "github.com/nwverse/persona/server/internal/hub/artifacts/app"
	"github.com/nwverse/persona/server/internal/hub/artifacts/rules"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Service is the single owner of artifact runtime state and decisions.
type Service struct {
	host
	artifacts runtimeState
}

// Host exposes only the root-hub facts and shell operations artifact decisions need.
type Host = host

type host interface {
	ConfigView() ConfigView
	SettingsStore() SettingsStore
	HubID() string
	Mesh() Mesh
	RequestLang(r *http.Request) i18n.Lang
	Principal(r *http.Request) Principal
	ForwardedLocal(r *http.Request) bool
	IsForwarded(r *http.Request) bool
	StripPeerHeaders(r *http.Request)
	MemberRefuses(w http.ResponseWriter) bool
	AdminSession(w http.ResponseWriter, r *http.Request) (*db.AdminSession, bool)
	MemberForward(next http.Handler) http.Handler
	LoadTLSFiles(certFile, keyFile string) (tls.Certificate, error)
	SetArtifactCertificate(cert *tls.Certificate)
	Logf(format string, args ...any)

	DB() (*db.DB, bool)
	MaintenanceStore() (MaintenanceStore, bool)
	SecretKey() ([]byte, error)
	OwnerLabels(ctx context.Context) map[string]string
	MachineDisplay(machineID, sessionID, machineName, sessionTitle string) (string, string)

	DRQuarantined() bool
	QuiesceBegin() bool
	QuiesceEnd()

	NotifyBus(managerID, event string, payload any) error
	ManagerConnected(managerID string) bool
	PublishConfirmation(managerID string, ix proto.Interaction) (proto.Interaction, bool)
	EndConfirmation(managerID, interactionID string, createdAt time.Time) (proto.Interaction, bool)
	FindPendingInteraction(interactionID string) bool
	BroadcastEvent(event any)
	BroadcastResolvedInteraction(ix proto.Interaction, event proto.InteractionResolvedEvent)
	WithdrawInteractionPush(interactionID string, createdAt time.Time)

	PushCredentialAlert(kind string, level string, system bool, collapseID string, build LocalizedPayload, allowed map[string]bool)
	NotifyCredentials(kind string, build LocalizedPayload, allowed map[string]bool)
}

// Mesh is the federation facts and calls the artifact owner uses.
type Mesh interface {
	IsMember() bool
	IsCenter() bool
	CenterID() string
	RecordOf(hubID string) *federation.Record
	RecordsForCenter(self string) []*federation.Record
	MeshCall(ctx context.Context, centerID, method string, params any, out any) error
	RegisterMeshHandler(method string, handler federation.MeshHandler, timeout time.Duration)
}

// LocalizedPayload builds one language's notification payload.
type LocalizedPayload func(i18n.Lang) map[string]any

// Principal is the verified interactive principal facts artifact admission needs.
type Principal struct {
	ok         bool
	registered bool
	id         string
	role       string
	pairHash   string
	extension  string
	machine    string
}

// NewPrincipal constructs a verified principal view.
func NewPrincipal(ok, registered bool, id, role, pairHash, extension, machine string) Principal {
	return Principal{ok: ok, registered: registered, id: id, role: role, pairHash: pairHash, extension: extension, machine: machine}
}

// ConfigView is the root configuration surface artifacts reads.
type ConfigView interface {
	Artifacts() *ArtifactsConfig
	Dir() string
	PublicURL() string
	PublicTLSListen() string
	PublicAdvertise() []string
	PublicLinkAdvertise() []string
	SharingOrigin() string
	PreviewDomain() string
	PreviewAllowedAncestors() []string
	SandboxOrigin() string
	PrivateNetworkOnly() bool
	CertFile() string
	KeyFile() string
}

type configView struct {
	artifacts           *ArtifactsConfig
	dir                 string
	publicURL           string
	publicTLSListen     string
	publicAdvertise     []string
	publicLinkAdvertise []string
	sharingOrigin       string
	previewDomain       string
	previewAllowed      []string
	sandboxOrigin       string
	privateNetworkOnly  bool
	certFile            string
	keyFile             string
}

func (v *configView) Artifacts() *ArtifactsConfig       { return v.artifacts }
func (v *configView) Dir() string                       { return v.dir }
func (v *configView) PublicURL() string                 { return v.publicURL }
func (v *configView) PublicTLSListen() string           { return v.publicTLSListen }
func (v *configView) PublicAdvertise() []string         { return v.publicAdvertise }
func (v *configView) PublicLinkAdvertise() []string     { return v.publicLinkAdvertise }
func (v *configView) SharingOrigin() string             { return v.sharingOrigin }
func (v *configView) PreviewDomain() string             { return v.previewDomain }
func (v *configView) PreviewAllowedAncestors() []string { return v.previewAllowed }
func (v *configView) SandboxOrigin() string             { return v.sandboxOrigin }
func (v *configView) PrivateNetworkOnly() bool          { return v.privateNetworkOnly }
func (v *configView) CertFile() string                  { return v.certFile }
func (v *configView) KeyFile() string                   { return v.keyFile }

// SettingsStore is the settings-table subset artifacts uses.
type SettingsStore interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, value any) error
}

// MaintenanceStore is the artifact garbage-collection subset of the hub store.
type MaintenanceStore interface {
	artifactapp.ViewStore
	SweepArtifactGarbage(ctx context.Context, now, graceBefore time.Time) ([]string, error)
}

type runtimeState struct {
	paused  atomic.Bool
	ingress artifactrules.Ingress
	state   artifactrules.StateLimiter
	blobs   artifactapp.Blobs
	uploads artifactapp.Uploads
	views   artifactapp.Views
	pending artifactapp.Pending
}

// New constructs the artifact service with its root-host ports.
func New(host Host) *Service {
	return &Service{host: host}
}

var _ artifactMaintenanceStore = (*db.DB)(nil)

// BusConnection is the manager connection facts artifact RPC authorization needs.
type BusConnection interface {
	IsManager() bool
	ManagerID() string
}

// Lifecycle and route registration wrappers keep root wiring explicit.
func (h *Service) LoadPause(ctx context.Context)       { h.loadArtifactPause(ctx) }
func (h *Service) MaintenanceLoop(ctx context.Context) { h.artifactsMaintenanceLoop(ctx) }
func (h *Service) RegisterOwnerRoutes(mux *http.ServeMux) {
	artifactapp.RegisterRoutes(mux, h.artifactRoutesDeps())
}
func (h *Service) RegisterStateRoutes(mux *http.ServeMux) {
	artifactapp.RegisterStateRoutes(mux, h.artifactStateRoutesDeps())
}
func (h *Service) RegisterAdminRoutes(mux *http.ServeMux) {
	artifactapp.RegisterAdminRoutes(mux, h.artifactAdminRoutesDeps())
}
func (h *Service) Dispatcher(next http.Handler) http.Handler      { return h.artifactsDispatcher(next) }
func (h *Service) CenterArtifacts(next http.Handler) http.Handler { return h.centerArtifacts(next) }
func (h *Service) RegisterMeshHandlers(p *federation.Peer)        { h.registerArtifactMeshHandlers(p) }
func (h *Service) RelayMemberCardRaise(managerID string, ix proto.Interaction) {
	h.relayMemberArtifactCardRaise(managerID, ix)
}
func (h *Service) RelayMemberCardResolve(managerID, interactionID string, createdAt time.Time) {
	h.relayMemberArtifactCardResolve(managerID, interactionID, createdAt)
}
func (h *Service) CancelPendingStateByInteraction(managerID, interactionID string) {
	h.cancelPendingArtifactStateByInteraction(managerID, interactionID)
}
func (h *Service) InteractionGate(w http.ResponseWriter, r *http.Request, interactionID string, resolution proto.Resolution) bool {
	return h.artifactInteractionGate(w, r, interactionID, resolution)
}

// Read-only facts used by root federation and peer HTTP wiring.
func (h *Service) Origin() string              { return h.artifactsOrigin() }
func (h *Service) LocalAliasOrigins() []string { return h.localArtifactsAliasOrigins() }
func (h *Service) LocalAppOrigins() []string   { return h.localArtifactAppOrigins() }
func (h *Service) AllowIndexing() bool         { return h.artifactsAllowIndexing() }
func (h *Service) StateUnavailable(w http.ResponseWriter, r *http.Request) {
	h.artifactStateUnavailable(w, r)
}
func (h *Service) NotFound(w http.ResponseWriter, r *http.Request) { artifactNotFound(w, r) }
func (h *Service) Err(w http.ResponseWriter, r *http.Request, status int, code, key string) {
	h.artifactErr(w, r, status, code, key)
}
func (h *Service) SNIMatch(serverName string) bool { return h.artifactsSNIMatch(serverName) }

func (h *Service) OpenArtifactLinkToken(sealed string) (string, error) {
	return h.openArtifactLinkToken(sealed)
}
func (h *Service) AdminListArtifacts(w http.ResponseWriter, r *http.Request) {
	artifactapp.AdminListArtifacts(w, r, h.artifactAdminRoutesDeps())
}
func (h *Service) AdminPermanentDeleteArtifact(w http.ResponseWriter, r *http.Request) {
	artifactapp.AdminPermanentDeleteArtifact(w, r, h.artifactAdminRoutesDeps())
}

// ProxyError writes the artifact-specific answer for a failed peer proxy request.
// It reports false when the path is outside artifact routes.
func (h *Service) ProxyError(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	if artifactrules.IsPublicStateRoute(path) {
		h.artifactStateUnavailable(w, r)
		return true
	}
	if artifactrules.IsPublicRoute(path) {
		artifactNotFound(w, r)
		return true
	}
	if artifactrules.IsAPIRoute(path) {
		h.artifactErr(w, r, http.StatusServiceUnavailable, "unavailable", "artifacts.unavailable")
		return true
	}
	return false
}

func (h *Service) CardRaised(managerID string, ix proto.Interaction) {
	if !h.Mesh().IsMember() || ix.Kind != proto.IxQuestion || ix.ToolName != assistantwire.ArtifactToolName {
		return
	}
	h.relayMemberArtifactCardRaise(managerID, ix)
}

func (h *Service) CardResolved(managerID string, ix proto.Interaction, createdAt time.Time) {
	if ix.Kind != proto.IxQuestion || ix.ToolName != assistantwire.ArtifactToolName {
		return
	}
	if h.Mesh().IsMember() {
		h.relayMemberArtifactCardResolve(managerID, ix.ID, createdAt)
		return
	}
	h.cancelPendingArtifactStateByInteraction(managerID, ix.ID)
}

func (h *Service) RefreshCertificate() error {
	view := h.ConfigView()
	if view == nil || view.Artifacts() == nil {
		return nil
	}
	a := view.Artifacts()
	if a.CertFile == "" && a.KeyFile == "" {
		return nil
	}
	if a.CertFile == "" || a.KeyFile == "" {
		return errors.New("artifacts.cert_file and artifacts.key_file must be set together")
	}
	origin := h.artifactsOrigin()
	if origin == "" {
		return errors.New("artifacts.public_origin is required for artifacts.cert_file")
	}
	cert, err := h.LoadTLSFiles(a.CertFile, a.KeyFile)
	if err != nil {
		return fmt.Errorf("load artifacts TLS certificate: %w", err)
	}
	if host := artifactrules.NormalizeOriginHost(origin); host != "" {
		if err := cert.Leaf.VerifyHostname(host); err != nil {
			return fmt.Errorf("artifacts TLS certificate does not cover %s: %w", host, err)
		}
	}
	h.SetArtifactCertificate(&cert)
	return nil
}
