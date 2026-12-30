package publicshare

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/wireids"
)

type revokeGuardHost struct {
	Host
	revoked      map[wireids.MachineID]bool
	routeLookups int
	relayCalls   int
}

func (h *revokeGuardHost) HubID() string                                 { return "hub-1" }
func (h *revokeGuardHost) IsMember() bool                                { return false }
func (h *revokeGuardHost) RequestLang(*http.Request) i18n.Lang           { return i18n.En }
func (h *revokeGuardHost) AdminWriteCheck(*http.Request) (string, error) { return "", nil }
func (h *revokeGuardHost) MemberRefuses(http.ResponseWriter) bool        { return false }
func (h *revokeGuardHost) ManagerPresence(string) (bool, bool)           { return true, true }
func (h *revokeGuardHost) AdmitAdmin(http.ResponseWriter, *http.Request) (string, bool) {
	return "admin-hash", true
}
func (h *revokeGuardHost) IsMachineRevoked(id string) bool { return h.revoked[wireids.MachineID(id)] }
func (h *revokeGuardHost) OwnerAuthStore() httpauth.ShareOwnerAuthStore {
	return revokeOwnerAuth{}
}
func (h *revokeGuardHost) SingleOwnerFenceStore() httpauth.ShareSingleOwnerFenceStore {
	return nil
}
func (h *revokeGuardHost) FirstShareEnrollStore() httpauth.ShareFirstEnrollStore { return nil }
func (h *revokeGuardHost) GatewayRoutingStore() httpauth.ShareRoutingStore       { return revokeRouting{h} }
func (h *revokeGuardHost) ShareMachineState(string) (bool, bool, string) {
	return true, false, "mgr-1"
}
func (h *revokeGuardHost) SharePrincipal(context.Context) (string, string, string, bool) {
	return "pid", "full", "web", true
}

type revokeOwnerAuth struct{}

func (revokeOwnerAuth) OwnerSubjects(context.Context, string) ([]db.OwnerSubject, error) {
	return []db.OwnerSubject{{Subject: "owner-1"}}, nil
}
func (revokeOwnerAuth) AdmitOwner(context.Context, string, string) (db.OwnerBinding, func(), error) {
	subject := "owner-1"
	return db.OwnerBinding{CredentialID: "cred-1", Subject: &subject, Revision: 1}, func() {}, nil
}

type revokeRouting struct{ h *revokeGuardHost }

func (r revokeRouting) ShareRouting(_ context.Context, _, machine, _ string) (db.ShareRoute, error) {
	r.h.routeLookups++
	return db.ShareRoute{Authority: devicewire.ShareAuthority{Issuer: "hub-1", Machine: machine, Generation: "gen-1"}}, nil
}
func (revokeRouting) ShareManagerByHandle(context.Context, []byte) (string, error) {
	return "mgr-1", nil
}
func (revokeRouting) VerifyShareAuthority(context.Context, string, devicewire.ShareAuthority) error {
	return nil
}

func TestShareHandlersRejectRevokedMachineBeforeShareRouting(t *testing.T) {
	host := &revokeGuardHost{
		revoked: map[wireids.MachineID]bool{"rev-1": true},
	}
	s := NewSharing(host)

	assertRevoked := func(t *testing.T, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status=%d body=%s, want 403", rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("unmarshal %q: %v", rec.Body.String(), err)
		}
		if out["code"] != "machine_revoked" {
			t.Fatalf("code=%v, want machine_revoked (body=%s)", out["code"], rec.Body.String())
		}
	}

	t.Run("forwardShareManagement_POST_agent_shares", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/agent-shares", strings.NewReader(`{"machine":"rev-1"}`))
		req.Header.Set("Authorization", "Bearer tok-1")
		req.Header.Set(assistantwire.ManagerHeader, "mgr-1")
		rec := httptest.NewRecorder()
		s.forwardShareManagement(rec, req)
		assertRevoked(t, rec)
	})

	t.Run("forwardShareManagement_path_mid", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/machines/rev-1/sessions/s1/share-catalog", nil)
		req.SetPathValue("mid", "rev-1")
		req.SetPathValue("sid", "s1")
		req.Header.Set("Authorization", "Bearer tok-1")
		req.Header.Set(assistantwire.ManagerHeader, "mgr-1")
		rec := httptest.NewRecorder()
		s.forwardShareManagement(rec, req)
		assertRevoked(t, rec)
	})

	t.Run("AdminSessionOwner", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/machines/rev-1/sessions/s1/owner", nil)
		req.SetPathValue("mid", "rev-1")
		req.SetPathValue("sid", "s1")
		rec := httptest.NewRecorder()
		s.AdminSessionOwner(rec, req)
		assertRevoked(t, rec)
	})

	if host.routeLookups != 0 {
		t.Fatalf("route lookups = %d for revoked machine, want 0", host.routeLookups)
	}
}
