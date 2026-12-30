package publicshare

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/shareproof"
)

type fakeBusCaller struct {
	fn func(ctx context.Context, method string, params any) (any, error)
}

func (f fakeBusCaller) Call(ctx context.Context, method string, params, out any) error {
	res, err := f.fn(ctx, method, params)
	if err != nil {
		return err
	}
	b, err := json.Marshal(res)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

// boundaryHost supplies only hub-core facts. Admission, route authority and
// ingress decisions run in publicshare/httpauth with their real rules.
type boundaryHost struct {
	Host
	cfg         *ConfigView
	isMember    bool
	ownerAuth   httpauth.ShareOwnerAuthStore
	routing     *boundaryRoutingStore
	machineOn   bool
	machineOwn  string
	admitAdmin  func(w http.ResponseWriter, r *http.Request) (string, bool)
	isAssistant bool
	caller      buswire.Caller
}

func (h *boundaryHost) HubID() string                                 { return "hub-1" }
func (h *boundaryHost) IsMember() bool                                { return h.isMember }
func (h *boundaryHost) Config() *ConfigView                           { return h.cfg }
func (h *boundaryHost) OtherOriginChecksValid() bool                  { return true }
func (h *boundaryHost) RequestLang(*http.Request) i18n.Lang           { return i18n.En }
func (h *boundaryHost) MemberRefuses(http.ResponseWriter) bool        { return false }
func (h *boundaryHost) AdminWriteCheck(*http.Request) (string, error) { return "", nil }
func (h *boundaryHost) MeshCenterHubs() []HubRecordView               { return nil }
func (h *boundaryHost) TLSPin() (int, string)                         { return 0, "" }
func (h *boundaryHost) ManagerPresence(string) (bool, bool)           { return true, true }
func (h *boundaryHost) ManagerCaller(string) buswire.Caller           { return h.caller }
func (h *boundaryHost) IsAssistantSession(string, string) bool        { return h.isAssistant }
func (h *boundaryHost) IsMachineRevoked(string) bool                  { return false }
func (h *boundaryHost) OwnerAuthStore() httpauth.ShareOwnerAuthStore  { return h.ownerAuth }
func (h *boundaryHost) SingleOwnerFenceStore() httpauth.ShareSingleOwnerFenceStore {
	return nil
}
func (h *boundaryHost) FirstShareEnrollStore() httpauth.ShareFirstEnrollStore { return nil }
func (h *boundaryHost) GatewayRoutingStore() httpauth.ShareRoutingStore {
	if h.routing == nil {
		return nil
	}
	return h.routing
}
func (h *boundaryHost) ShareMachineState(string) (bool, bool, string) {
	return h.machineOn, false, h.machineOwn
}
func (h *boundaryHost) SharePrincipal(context.Context) (string, string, string, bool) {
	return "", "", "", false
}
func (h *boundaryHost) AdmitAdmin(w http.ResponseWriter, r *http.Request) (string, bool) {
	return h.admitAdmin(w, r)
}

type boundaryOwnerAuth struct {
	subjects []db.OwnerSubject
}

func (f *boundaryOwnerAuth) OwnerSubjects(context.Context, string) ([]db.OwnerSubject, error) {
	return f.subjects, nil
}
func (f *boundaryOwnerAuth) AdmitOwner(context.Context, string, string) (db.OwnerBinding, func(), error) {
	return db.OwnerBinding{}, func() {}, db.ErrOwnerAdmission
}

type boundaryRoutingStore struct {
	manager       string
	route         db.ShareRoute
	verifyErr     error
	handleLookups atomic.Int32
}

func (s *boundaryRoutingStore) ShareRouting(context.Context, string, string, string) (db.ShareRoute, error) {
	return s.route, nil
}
func (s *boundaryRoutingStore) RetireShareMachine(context.Context, string, string) error { return nil }
func (s *boundaryRoutingStore) ShareManagerByHandle(context.Context, []byte) (string, error) {
	s.handleLookups.Add(1)
	return s.manager, nil
}
func (s *boundaryRoutingStore) VerifyShareAuthority(context.Context, string, devicewire.ShareAuthority) error {
	return s.verifyErr
}

func TestPublicShareBoundaryRefusalConcurrencyAndResponseAuthority(t *testing.T) {
	t.Run("management propagates gateway 429 busy with Retry-After and does not invoke relay", func(t *testing.T) {
		var relayed atomic.Int32
		host := &boundaryHost{
			ownerAuth: &boundaryOwnerAuth{},
			caller: fakeBusCaller{fn: func(context.Context, string, any) (any, error) {
				relayed.Add(1)
				return assistantwire.HTTPResponse{Status: 200, Body: []byte(`{}`)}, nil
			}},
		}
		s := NewSharing(host)
		for range cap(managementSlots) {
			managementSlots <- struct{}{}
		}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/agent-shares", nil)
		req.Header.Set(assistantwire.ManagerHeader, "mgr-1")
		req.Header.Set("Authorization", "Bearer synthetic-token")
		rec := httptest.NewRecorder()
		s.ForwardShareManagement(rec, req)
		if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "1" || relayed.Load() != 0 {
			t.Fatalf("status=%d retry=%q relayed=%d, want 429 Retry-After=1 relayed=0", rec.Code, rec.Header().Get("Retry-After"), relayed.Load())
		}
		<-managementSlots
		<-managementSlots
	})

	t.Run("public share ingress 429 rate_limited short-circuits before route resolution", func(t *testing.T) {
		routing := &boundaryRoutingStore{manager: "mgr-1"}
		host := &boundaryHost{
			cfg:     &ConfigView{HasSharing: true, SharingPublicOrigin: "https://share.example.test"},
			routing: routing,
		}
		s := NewSharing(host)
		s.ingress.active = 32
		req := httptest.NewRequest(http.MethodGet, AgentSharePrefix+strings.Repeat("A", 64), nil)
		rec := httptest.NewRecorder()
		s.ForwardSharePublic(rec, req)
		if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "15" || routing.handleLookups.Load() != 0 {
			t.Fatalf("status=%d retry=%q lookups=%d, want 429 Retry-After=15 lookups=0", rec.Code, rec.Header().Get("Retry-After"), routing.handleLookups.Load())
		}
	})

	t.Run("public share rejects stale or revoked response authority as 404 and releases ingress", func(t *testing.T) {
		routing := &boundaryRoutingStore{
			manager:   "mgr-1",
			verifyErr: errors.New("authority revoked"),
		}
		host := &boundaryHost{
			cfg:        &ConfigView{HasSharing: true, SharingPublicOrigin: "https://share.example.test", SharingIngressKey: strings.Repeat("12", 32)},
			routing:    routing,
			machineOn:  true,
			machineOwn: "mgr-1",
			caller: fakeBusCaller{fn: func(context.Context, string, any) (any, error) {
				return assistantwire.HTTPResponse{
					Status:         http.StatusOK,
					Body:           []byte(`{"title":"secret"}`),
					ShareAuthority: &devicewire.ShareAuthority{Issuer: "hub-1", Machine: "rev-box", Generation: "old"},
				}, nil
			}},
		}
		s := NewSharing(host)
		now := time.Now()
		req := httptest.NewRequest(http.MethodGet, AgentSharePrefix+strings.Repeat("A", 64), nil)
		req.RemoteAddr = "127.0.0.1:12345"
		key := shareproof.DecodeKey(host.cfg.SharingIngressKey)
		req.Header.Set(shareproof.Header, shareproof.Sign(key, req, netip.MustParseAddr("192.0.2.7"), now))
		rec := httptest.NewRecorder()
		s.ForwardSharePublic(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status=%d body=%s, want 404", rec.Code, rec.Body.String())
		}
		if rec.Header().Get(shareproof.Acknowledgement) != shareproof.Accepted {
			t.Fatalf("missing shareproof acknowledgement header")
		}
		if strings.Contains(rec.Body.String(), "secret") {
			t.Fatalf("revoked share payload leaked into response body")
		}
		s.ingress.mu.Lock()
		active := s.ingress.active
		s.ingress.mu.Unlock()
		if active != 0 {
			t.Fatalf("ingress active = %d after refusal, want 0 (release called)", active)
		}
	})

	t.Run("AdminSessionOwner refuses missing authority store and unknown owner_subject", func(t *testing.T) {
		auth := devicewire.ShareAuthority{Issuer: "hub-1", Machine: "box-1", Generation: "g1"}
		routing := &boundaryRoutingStore{
			route: db.ShareRoute{Authority: auth},
		}
		host := &boundaryHost{
			admitAdmin: func(http.ResponseWriter, *http.Request) (string, bool) { return "admin-1", true },
			routing:    routing,
			machineOn:  true,
			machineOwn: "mgr-1",
		}
		s := NewSharing(host)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/sessions/box-1/s1/owner", strings.NewReader(`{"owner_subject":"sub-unknown"}`))
		req.SetPathValue("mid", "box-1")
		req.SetPathValue("sid", "s1")
		rec := httptest.NewRecorder()
		s.AdminSessionOwner(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("missing authority store status=%d, want 503", rec.Code)
		}

		host.ownerAuth = &boundaryOwnerAuth{subjects: []db.OwnerSubject{{Subject: "sub-1", Label: "Alice"}}}
		req2 := httptest.NewRequest(http.MethodPost, "/api/v1/admin/sessions/box-1/s1/owner", strings.NewReader(`{"owner_subject":"sub-unknown"}`))
		req2.SetPathValue("mid", "box-1")
		req2.SetPathValue("sid", "s1")
		rec2 := httptest.NewRecorder()
		s.AdminSessionOwner(rec2, req2)
		if rec2.Code != http.StatusBadRequest {
			t.Fatalf("unknown owner_subject status=%d, want 400", rec2.Code)
		}
	})

	t.Run("route predicates match claim and catalog routes strictly", func(t *testing.T) {
		if !IsClaimRoute(httptest.NewRequest(http.MethodPost, "/api/v1/sessions/m1/s1/ownership-claim", nil)) {
			t.Fatal("expected valid claim route")
		}
		if IsClaimRoute(httptest.NewRequest(http.MethodPost, "/api/v1/sessions/m1/s1/extra/ownership-claim", nil)) {
			t.Fatal("unexpected extra segment matched claim route")
		}
		if !IsCatalogRoute(httptest.NewRequest(http.MethodGet, "/api/v1/sessions/m1/s1/share-catalog", nil)) {
			t.Fatal("expected valid catalog route")
		}
		if IsCatalogRoute(httptest.NewRequest(http.MethodGet, "/api/v1/sessions/m1/share-catalog", nil)) {
			t.Fatal("unexpected short path matched catalog route")
		}
	})
}
