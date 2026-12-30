package publicshare

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/wireids"
)

// gatewayDeps binds the sharing flow to the hub core's verified stores and
// live machine facts. Admission and route authority rules stay in httpauth;
// sharing decides when each step runs.
func (s *Sharing) gatewayDeps() httpauth.ShareGatewayDeps {
	h := s.host
	return httpauth.ShareGatewayDeps{
		HubID:       h.HubID,
		IsMember:    h.IsMember,
		RequestLang: h.RequestLang,
		Logf:        h.Logf,
		Principal: func(ctx context.Context) (string, string, string, bool) {
			return h.SharePrincipal(ctx)
		},
		OwnerAuth:        h.OwnerAuthStore,
		SingleOwnerFence: h.SingleOwnerFenceStore,
		FirstShareEnroll: h.FirstShareEnrollStore,
		ShareRouting:     h.GatewayRoutingStore,
		IsMachineRevoked: func(id wireids.MachineID) bool {
			return h.IsMachineRevoked(string(id))
		},
		MachineState:       h.ShareMachineState,
		IsAssistantSession: h.IsAssistantSession,
		ManagerPresence:    h.ManagerPresence,
		ManagementSlots:    managementSlots,
	}
}

func (s *Sharing) admitShareManagement(ctx context.Context, r *http.Request, fence httpauth.ShareFence) (devicewire.Caller, func(), int, string, string) {
	return httpauth.AdmitShareManagement(ctx, r, s.gatewayDeps(), fence)
}

func (s *Sharing) admitSoleOwnerSiteEditor(ctx context.Context, r *http.Request, enroll bool) (string, bool, string) {
	return httpauth.AdmitSoleOwnerSiteEditor(ctx, r, s.gatewayDeps(), enroll)
}

func (s *Sharing) ownerSubjectLabels(ctx context.Context) (map[string]string, error) {
	return httpauth.ShareOwnerSubjectLabels(ctx, s.gatewayDeps())
}

func (s *Sharing) resolveMachineShareRoute(ctx context.Context, req MachineRouteRequest) (string, *devicewire.ShareAuthority, int, string) {
	return httpauth.ResolveMachineShareRoute(ctx, s.gatewayDeps(), req)
}

func (s *Sharing) verifyShareResponseAuthority(ctx context.Context, managerID string, expected *devicewire.ShareAuthority, got devicewire.ShareAuthority) bool {
	return httpauth.VerifyShareResponseAuthority(ctx, s.gatewayDeps(), managerID, expected, got)
}

func (s *Sharing) resolvePublicShareManager(ctx context.Context, handle []byte) (string, bool) {
	return httpauth.ResolvePublicShareManager(ctx, s.gatewayDeps(), handle)
}

// verifyDelegationOwner re-checks that the delegated token still belongs to
// the same owner subject, credential and binding revision. Any missing fact
// or failed admission fails closed.
func (s *Sharing) verifyDelegationOwner(ctx context.Context, issuer, tokenHash string, caller devicewire.Caller) bool {
	authStore := s.host.OwnerAuthStore()
	if authStore == nil || issuer == "" || tokenHash == "" {
		return false
	}
	binding, release, err := authStore.AdmitOwner(ctx, issuer, tokenHash)
	if err != nil {
		return false
	}
	release()
	return binding.Subject != nil &&
		binding.CredentialID == string(caller.CredentialID) &&
		*binding.Subject == caller.OwnerSubject &&
		binding.Revision == caller.BindingRevision
}
