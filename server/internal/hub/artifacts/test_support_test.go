package artifacts

import (
	"context"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/secretkey"
)

const (
	testRoleScoped   = "scoped"
	testRoleAnswer   = "answer"
	testRoleReadOnly = "readonly"
	testRoleLink     = "link"
	roleLink         = testRoleLink
	roleAnswer       = testRoleAnswer
	roleScoped       = testRoleScoped
	roleReadOnly     = testRoleReadOnly
)

type Config = testConfig

type Store any

type testConfig struct {
	dir       string
	Token     string
	PublicURL string
	Artifacts *ArtifactsConfig
	Security  struct {
		AllowReadOnlySessions bool
	}
}

type testPublicState struct {
	mu   sync.RWMutex
	id   string
	port int
}

type testDR struct {
	mu          sync.Mutex
	quarantined bool
}

func (d *testDR) Quarantined() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.quarantined
}

func (d *testDR) EnterSelfFence(_ context.Context, _ any, _, _ int64, _, _ string, _ any) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.quarantined = true
}

type testQuiesce struct {
	mu       sync.Mutex
	paused   bool
	inflight int
}

func (q *testQuiesce) pause(context.Context) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.paused = true
	return nil
}

func (q *testQuiesce) resume() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.paused = false
}

func (q *testQuiesce) begin() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.paused {
		return false
	}
	q.inflight++
	return true
}

func (q *testQuiesce) end() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.inflight > 0 {
		q.inflight--
	}
}

type testPrincipal struct {
	ID               string
	Role             string
	RegisteredDevice bool
	PairHash         string
	Extension        string
	Machine          string
}

type testPrincipalKey struct{}

type testCardStore struct {
	mu    sync.Mutex
	cards map[string]proto.Interaction
}

type testMesh struct{}

func (testMesh) IsMember() bool                               { return false }
func (testMesh) IsCenter() bool                               { return false }
func (testMesh) CenterID() string                             { return "" }
func (testMesh) RecordOf(string) *federation.Record           { return nil }
func (testMesh) RecordsForCenter(string) []*federation.Record { return nil }
func (testMesh) MeshCall(context.Context, string, string, any, any) error {
	return nil
}
func (testMesh) RegisterMeshHandler(string, federation.MeshHandler, time.Duration) {}

type testHub struct {
	*Service
	cfg     *testConfig
	store   any
	logger  *log.Logger
	public  testPublicState
	admin   struct{ dr *testDR }
	quiesce testQuiesce
	cards   testCardStore
}

type testAdminConfig struct{ access string }

const accessAny = "any"

func setAdmin(*testHub, testAdminConfig) {}

func randomToken() string { return "tok_" + randomHex(24) }

func newTestHub(t *testing.T) *testHub { return newHub() }

func newHub() *testHub {
	h := &testHub{
		cfg:    &testConfig{},
		logger: log.New(os.Stderr, "", 0),
	}
	h.admin.dr = &testDR{}
	h.cards.cards = map[string]proto.Interaction{}
	h.Service = New(h)
	return h
}

func (h *testHub) ConfigView() ConfigView {
	c := h.cfg
	return &configView{
		artifacts: c.Artifacts,
		dir:       c.dir,
		publicURL: c.PublicURL,
	}
}

func (h *testHub) SettingsStore() SettingsStore {
	s, _ := h.store.(SettingsStore)
	return s
}
func (h *testHub) HubID() string {
	h.public.mu.Lock()
	defer h.public.mu.Unlock()
	if h.public.id == "" {
		h.public.id = randomHex(12)
	}
	return h.public.id
}
func (h *testHub) Mesh() Mesh { return testMesh{} }
func (h *testHub) RequestLang(r *http.Request) i18n.Lang {
	return i18n.FromRequest(r).Or(i18n.En)
}
func (h *testHub) Principal(r *http.Request) Principal {
	p, ok := r.Context().Value(testPrincipalKey{}).(testPrincipal)
	return Principal{
		ok: ok, registered: p.RegisteredDevice, id: p.ID, role: p.Role,
		pairHash: p.PairHash, extension: p.Extension, machine: p.Machine,
	}
}
func (h *testHub) ForwardedLocal(*http.Request) bool      { return false }
func (h *testHub) IsForwarded(*http.Request) bool         { return false }
func (h *testHub) StripPeerHeaders(*http.Request)         {}
func (h *testHub) MemberRefuses(http.ResponseWriter) bool { return false }
func (h *testHub) AdminSession(http.ResponseWriter, *http.Request) (*db.AdminSession, bool) {
	return nil, false
}
func (h *testHub) MemberForward(next http.Handler) http.Handler { return next }
func (h *testHub) Logf(format string, args ...any) {
	if h.logger != nil {
		h.logger.Printf(format, args...)
	}
}
func (h *testHub) DB() (*db.DB, bool) {
	s, ok := h.store.(*db.DB)
	return s, ok && s != nil
}
func (h *testHub) MaintenanceStore() (MaintenanceStore, bool) {
	s, ok := h.store.(MaintenanceStore)
	return s, ok && s != nil
}
func (h *testHub) SecretKey() ([]byte, error) {
	return secretkey.New(filepath.Join(h.cfg.dir, "secret.key")).Key()
}
func (h *testHub) OwnerLabels(context.Context) map[string]string { return map[string]string{} }
func (h *testHub) MachineDisplay(machineID, sessionID, machineName, sessionTitle string) (string, string) {
	return machineName, sessionTitle
}
func (h *testHub) DRQuarantined() bool                 { return h.admin.dr.Quarantined() }
func (h *testHub) QuiesceBegin() bool                  { return h.quiesce.begin() }
func (h *testHub) QuiesceEnd()                         { h.quiesce.end() }
func (h *testHub) NotifyBus(string, string, any) error { return nil }
func (h *testHub) ManagerConnected(string) bool        { return false }
func (h *testHub) PublishConfirmation(managerID string, ix proto.Interaction) (proto.Interaction, bool) {
	h.cards.mu.Lock()
	defer h.cards.mu.Unlock()
	if existing, ok := h.cards.cards[ix.ID]; ok && existing.Manager != "" && existing.Manager != managerID {
		return proto.Interaction{}, false
	}
	ix.Manager = managerID
	h.cards.cards[ix.ID] = ix
	return ix, true
}
func (h *testHub) EndConfirmation(managerID, interactionID string, _ time.Time) (proto.Interaction, bool) {
	h.cards.mu.Lock()
	defer h.cards.mu.Unlock()
	ix, ok := h.cards.cards[interactionID]
	if !ok || ix.Manager != managerID {
		return proto.Interaction{}, false
	}
	delete(h.cards.cards, interactionID)
	return ix, true
}
func (h *testHub) FindPendingInteraction(interactionID string) bool {
	h.cards.mu.Lock()
	defer h.cards.mu.Unlock()
	_, ok := h.cards.cards[interactionID]
	return ok
}
func (h *testHub) BroadcastEvent(any)                                                             {}
func (h *testHub) BroadcastResolvedInteraction(proto.Interaction, proto.InteractionResolvedEvent) {}
func (h *testHub) WithdrawInteractionPush(string, time.Time)                                      {}
func (h *testHub) PushCredentialAlert(string, string, bool, string, LocalizedPayload, map[string]bool) {
}
func (h *testHub) NotifyCredentials(string, LocalizedPayload, map[string]bool) {}

type busConn struct{ ident db.BusIdentity }

func (c *busConn) IsManager() bool   { return c != nil && c.ident.Role == bus.RoleManager }
func (c *busConn) ManagerID() string { return c.ident.ID }

func setupTestDB(t *testing.T) *db.DB {
	t.Helper()
	dsn := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := db.Open(ctx, dsn, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	if err := store.TruncateForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	return store
}

func newBusHub(t *testing.T) (*testHub, *httptest.Server, *db.DB) {
	t.Helper()
	dsn := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := db.Open(ctx, dsn, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	h := newHub()
	h.store = store
	srv := httptest.NewServer(h.routes())
	t.Cleanup(srv.Close)
	return h, srv, store
}

func (h *testHub) routes() http.Handler {
	api := http.NewServeMux()
	h.RegisterOwnerRoutes(api)
	h.RegisterStateRoutes(api)
	api.HandleFunc("POST /api/v1/interactions/{id}/resolve", func(w http.ResponseWriter, r *http.Request) {
		var resolution proto.Resolution
		if err := json.NewDecoder(r.Body).Decode(&resolution); err != nil {
			h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.unavailable")
			return
		}
		if h.InteractionGate(w, r, r.PathValue("id"), resolution) {
			return
		}
		http.NotFound(w, r)
	})
	center := h.CenterArtifacts(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		artifactNotFound(w, r)
	}))
	root := http.NewServeMux()
	root.Handle("/api/", h.testAuth(api))
	root.Handle("/", center)
	return h.Dispatcher(root)
}

func (h *testHub) testAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := bearerToken(r)
		if tok == "" {
			writeAuthError(w, http.StatusUnauthorized, "invalid_token")
			return
		}
		if tok == h.cfg.Token {
			if !isLoopbackRemote(r.RemoteAddr) {
				writeAuthError(w, http.StatusForbidden, "master_token_local_only")
				return
			}
			ctx := context.WithValue(r.Context(), testPrincipalKey{}, testPrincipal{Role: roleFull})
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		if len(tok) >= 3 && tok[:3] == "jp_" {
			ctx := context.WithValue(r.Context(), testPrincipalKey{}, testPrincipal{
				ID: "pair_" + hashToken(tok), Role: roleFull, PairHash: hashToken(tok),
			})
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		if len(tok) < 3 || tok[:3] != "jd_" {
			writeAuthError(w, http.StatusUnauthorized, "invalid_token")
			return
		}
		database, ok := h.DB()
		if !ok || database == nil {
			writeAuthError(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		row, err := database.DeviceTokenByHash(r.Context(), hashToken(tok))
		if err != nil {
			writeAuthError(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		if row == nil {
			writeAuthError(w, http.StatusUnauthorized, "invalid_token")
			return
		}
		switch row.Role {
		case testRoleAnswer, testRoleLink, federation.RolePeer:
			writeAuthError(w, http.StatusForbidden, "forbidden")
			return
		case testRoleScoped:
			writeAuthError(w, http.StatusForbidden, "permission_denied")
			return
		case testRoleReadOnly:
			if !h.cfg.Security.AllowReadOnlySessions {
				writeAuthError(w, http.StatusForbidden, "readonly_sessions_disabled")
				return
			}
		}
		extension := ""
		if row.Kind == "extension" {
			extension = row.Kind
		}
		ctx := context.WithValue(r.Context(), testPrincipalKey{}, testPrincipal{
			ID: row.ID, Role: row.Role, RegisteredDevice: true,
			Extension: extension, Machine: row.MachineID,
		})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func bearerToken(r *http.Request) string {
	auth := r.Header.Get("Authorization")
	if len(auth) > 7 && auth[:7] == "Bearer " && len(r.Header.Values("Authorization")) == 1 && !r.URL.Query().Has("token") {
		return auth[7:]
	}
	return ""
}

func isLoopbackRemote(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	return host == "127.0.0.1" || host == "::1" || host == "localhost"
}

func writeAuthError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"code":"` + code + `"}`))
}

func assertNoHubTopologyLeak(t *testing.T, label, text string) {
	t.Helper()
	low := strings.ToLower(text)
	for _, forbidden := range []string{"primary hub", "center hub", "member hub", "entry hub", "member_hub", "center_unreachable", "hub_unreachable", "syntheticprimary", "syntheticentry", "other hub"} {
		if strings.Contains(low, forbidden) {
			t.Fatalf("%s leaked hub topology %q in %q", label, forbidden, text)
		}
	}
}
