package hub

import (
	"context"
	"crypto/tls"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/db"
	artifactowner "github.com/nwverse/persona/server/internal/hub/artifacts"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// artifactHost supplies the root hub's verified state and shell operations to the artifact owner.
type artifactHost struct{ h *Hub }

func (a artifactHost) ConfigView() artifactowner.ConfigView {
	if a.h.cfg == nil {
		return nil
	}
	return artifactConfigView{cfg: a.h.cfg}
}

type artifactConfigView struct {
	cfg            *Config
	sharingCleared bool
}

func (v artifactConfigView) Artifacts() *artifactowner.ArtifactsConfig { return v.cfg.Artifacts }
func (v artifactConfigView) Dir() string                               { return v.cfg.dir }
func (v artifactConfigView) PublicURL() string                         { return v.cfg.PublicURL }
func (v artifactConfigView) PublicTLSListen() string                   { return v.cfg.Public.TLSListen }
func (v artifactConfigView) PublicAdvertise() []string                 { return v.cfg.Public.Advertise }
func (v artifactConfigView) PublicLinkAdvertise() []string             { return v.cfg.Public.LinkAdvertise }
func (v artifactConfigView) SharingOrigin() string {
	if v.sharingCleared || v.cfg.Sharing == nil {
		return ""
	}
	return v.cfg.Sharing.PublicOrigin
}
func (v artifactConfigView) PreviewDomain() string             { return v.cfg.Preview.Domain }
func (v artifactConfigView) PreviewAllowedAncestors() []string { return v.cfg.Preview.AllowedAncestors }
func (v artifactConfigView) SandboxOrigin() string             { return v.cfg.SandboxOrigin }
func (v artifactConfigView) PrivateNetworkOnly() bool          { return v.cfg.Security.PrivateNetworkOnly }
func (v artifactConfigView) CertFile() string {
	if v.cfg.Artifacts == nil {
		return ""
	}
	return v.cfg.Artifacts.CertFile
}
func (v artifactConfigView) KeyFile() string {
	if v.cfg.Artifacts == nil {
		return ""
	}
	return v.cfg.Artifacts.KeyFile
}

func (a artifactHost) SettingsStore() artifactowner.SettingsStore {
	s, _ := a.h.store.(artifactowner.SettingsStore)
	return s
}

func (a artifactHost) HubID() string            { return a.h.hubID() }
func (a artifactHost) Mesh() artifactowner.Mesh { return a.h.peerComponent() }

func (a artifactHost) RequestLang(r *http.Request) i18n.Lang { return a.h.requestLang(r) }
func (a artifactHost) Principal(r *http.Request) artifactowner.Principal {
	p, ok := r.Context().Value(principalKey{}).(principal)
	return artifactowner.NewPrincipal(ok, p.registeredDevice, p.ID, p.Role, p.PairHash, p.Extension, p.Machine)
}
func (a artifactHost) ForwardedLocal(r *http.Request) bool { return forwardedLocal(r) }
func (a artifactHost) IsForwarded(r *http.Request) bool {
	_, ok := forwardedOf(r)
	return ok
}
func (a artifactHost) StripPeerHeaders(r *http.Request) {
	compat.DelHeader(r.Header, hdrPeerSource)
	compat.DelHeader(r.Header, hdrPeerTTL)
	compat.DelHeader(r.Header, hdrPeerLocal)
	r.Header.Del(federation.PeerAuthHeader)
}
func (a artifactHost) MemberRefuses(w http.ResponseWriter) bool { return a.h.memberRefuses(w) }
func (a artifactHost) AdminSession(w http.ResponseWriter, r *http.Request) (*db.AdminSession, bool) {
	return a.h.adminSession(w, r)
}
func (a artifactHost) MemberForward(next http.Handler) http.Handler { return a.h.memberForward(next) }
func (a artifactHost) Logf(format string, args ...any)              { a.h.logf(format, args...) }

func (a artifactHost) DB() (*db.DB, bool) {
	s, ok := a.h.store.(*db.DB)
	return s, ok && s != nil
}
func (a artifactHost) MaintenanceStore() (artifactowner.MaintenanceStore, bool) {
	s, ok := a.h.store.(artifactowner.MaintenanceStore)
	return s, ok && s != nil
}
func (a artifactHost) SecretKey() ([]byte, error) { return a.h.secretBox().Key() }
func (a artifactHost) OwnerLabels(ctx context.Context) map[string]string {
	labels := map[string]string{}
	if auth := a.h.ownerAuthStore(); auth != nil && a.h.hubID() != "" {
		if subs, err := auth.OwnerSubjects(ctx, a.h.hubID()); err == nil {
			for _, sub := range subs {
				labels[sub.Subject] = sub.Label
			}
		}
	}
	return labels
}
func (a artifactHost) MachineDisplay(machineID, sessionID, machineName, sessionTitle string) (string, string) {
	if a.h == nil || machineID == "" {
		return machineName, sessionTitle
	}
	if m := a.h.localMachine(machineID); m != nil {
		if name := strings.TrimSpace(m.name()); name != "" {
			machineName = name
		}
		if sessionID != "" {
			if sess, ok := m.session(sessionID); ok {
				if title := strings.TrimSpace(sess.Title); title != "" {
					sessionTitle = title
				}
			}
		}
	}
	return machineName, sessionTitle
}

func (a artifactHost) DRQuarantined() bool { return a.h.admin.dr.Quarantined() }
func (a artifactHost) QuiesceBegin() bool  { return a.h.quiesce.begin() }
func (a artifactHost) QuiesceEnd()         { a.h.quiesce.end() }

func (a artifactHost) NotifyBus(managerID, event string, payload any) error {
	return a.h.notifyBus(managerID, event, payload)
}
func (a artifactHost) ManagerConnected(managerID string) bool {
	return a.h.busConnOf(managerID) != nil
}
func (a artifactHost) PublishConfirmation(managerID string, ix proto.Interaction) (proto.Interaction, bool) {
	return a.h.reported.cards.PublishConfirmation(managerID, ix)
}
func (a artifactHost) EndConfirmation(managerID, interactionID string, createdAt time.Time) (proto.Interaction, bool) {
	return a.h.reported.cards.EndConfirmation(managerID, interactionID, createdAt)
}
func (a artifactHost) FindPendingInteraction(interactionID string) bool {
	_, ok := a.h.reported.cards.Find(interactionID)
	return ok
}
func (a artifactHost) BroadcastEvent(event any) { a.h.broadcast(event) }
func (a artifactHost) BroadcastResolvedInteraction(ix proto.Interaction, event proto.InteractionResolvedEvent) {
	a.h.broadcastInteractionResolved(ix, event)
}
func (a artifactHost) WithdrawInteractionPush(interactionID string, createdAt time.Time) {
	a.h.push.withdraw(interactionID, createdAt)
	a.h.push.resolvedPushOver(interactionID)
}
func (a artifactHost) PushCredentialAlert(kind, level string, system bool, collapseID string, build artifactowner.LocalizedPayload, allowed map[string]bool) {
	if a.h.push == nil {
		return
	}
	policy := pushPolicy{kind: kind, level: level, system: system}
	a.h.push.sendFromPolicy("", policy, localized(build), collapseID, nil, quietNone, func(d Device) bool {
		return d.CredentialID != "" && allowed[d.CredentialID]
	}, nil)
}
func (a artifactHost) NotifyCredentials(kind string, build artifactowner.LocalizedPayload, allowed map[string]bool) {
	a.h.notifyWSForCredentials(kind, localized(build), allowed)
}

func (h *Hub) artifactOwner() *artifactowner.Service {
	h.artifactOnce.Do(func() {
		h.artifactService = artifactowner.New(artifactHost{h: h})
	})
	return h.artifactService
}

func (a artifactHost) LoadTLSFiles(certFile, keyFile string) (tls.Certificate, error) {
	cert, _, err := loadTLSFiles(certFile, keyFile)
	return cert, err
}

func (a artifactHost) SetArtifactCertificate(cert *tls.Certificate) {
	a.h.public.mu.Lock()
	defer a.h.public.mu.Unlock()
	a.h.public.artifactsCert = cert
}
