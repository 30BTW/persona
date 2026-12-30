package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/reviewshares"
	"github.com/nwverse/persona/server/internal/hub/reviewshares/reviewsections"
	"github.com/nwverse/persona/server/internal/hub/reviewshares/reviewtest"
)

func TestShareLogMasksCapabilityShapes(t *testing.T) {
	for _, p := range []string{"/share/synthetic-secret", "/api/public/agent-shares/synthetic-secret", "/share/synthetic-secret/extra"} {
		if strings.Contains(loggedPath(p), "synthetic-secret") || strings.Contains(routeOf(httptest.NewRequest("GET", p, nil)), "synthetic-secret") {
			t.Fatal("capability in logs")
		}
	}
}

type fakeReviewHubStore struct {
	Store
	*reviewtest.Memory
}

func newTestReviewHub(t *testing.T) (*Hub, reviewtest.Fixture) {
	t.Helper()
	mem := reviewtest.NewMemory()
	h := withLive(&Hub{
		cfg:    &Config{dir: reviewtest.SiteDir(t), PublicURL: "https://hub.example.test", Token: "master-secret-token"},
		store:  &fakeReviewHubStore{Memory: mem},
		logger: log.New(io.Discard, "", 0),
	})
	setDefaultManagerFeatures(h, []string{"modules", "module.external-review"})
	return h, reviewtest.Fixture{
		Handler: withProtocol2(h.routes()), Token: h.cfg.Token, Store: mem,
		Flush: func(window time.Duration) (int, error) {
			return h.review.digests.Flush(t.Context(), mem, reviewHost{h}, window)
		},
	}
}

func readOnlyReviewRoutes(hub *Hub) http.Handler {
	return reviewRoutesAs(hub, principal{ID: "dev1", Role: roleReadOnly})
}

func reviewRoutesAs(hub *Hub, caller principal) http.Handler {
	mux := http.NewServeMux()
	reviewshares.RegisterOwnerRoutes(mux, hub.reviewOwnerDeps())
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		ctx := context.WithValue(request.Context(), principalKey{}, caller)
		mux.ServeHTTP(writer, request.WithContext(ctx))
	})
}

func TestReviewOwnerRejectsPairedAndExtensionCredentials(t *testing.T) {
	h := new(Hub)
	setDefaultManagerFeatures(h, []string{"modules", "module.external-review"})
	for _, caller := range []principal{{Role: roleFull, PairHash: "paired"}, {Role: roleFull, Extension: "extension"}} {
		response := httptest.NewRecorder()
		reviewRoutesAs(h, caller).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/review-shares", nil))
		if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "permission_denied") {
			t.Fatalf("expected denial before store access, got %d %s", response.Code, response.Body)
		}
	}
}

func reviewNotifications(t *testing.T, hub *Hub) <-chan []byte {
	hub.push = newPusher(t.TempDir(), nil, t.Logf)
	disablePushGradingForTest(t, hub.push)
	phone := &client{device: "phone", out: make(chan []byte, 8), meta: clientMeta{features: map[string]bool{"ws_notify": true}}}
	hub.clients = map[*client]struct{}{phone: {}}
	return phone.out
}

func TestReviewRedactionInLogsAndRoutes(t *testing.T) {
	tok := "abcdefghijklmnopqrstuvwxyz0123456789ABCD"
	for _, p := range []string{
		"/r/" + tok,
		"/api/public/reviews/" + tok,
		"/api/public/reviews/" + tok + "/comments",
		"/api/public/reviews/" + tok + "/assets/asset12345",
	} {
		if got := loggedPath(p); strings.Contains(got, tok) || strings.Contains(got, "asset12345") {
			t.Fatalf("loggedPath(%q) leaked secret/id: %q", p, got)
		}
		if got := routeOf(httptest.NewRequest(http.MethodGet, p, nil)); strings.Contains(got, tok) {
			t.Fatalf("routeOf(%q) leaked secret: %q", p, got)
		}
	}

	h, _ := newTestReviewHub(t)
	var logBuf bytes.Buffer
	h.logger = log.New(&logBuf, "", 0)
	panicking := recoverPanics(h, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("sensitive-panic-token-" + tok)
	}))
	w := httptest.NewRecorder()
	panicking.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/public/reviews/"+tok, nil))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("panic status = %d", w.Code)
	}
	reviewtest.AssertHeaders(t, w)
	if strings.Contains(w.Body.String(), tok) || strings.Contains(logBuf.String(), tok) {
		t.Fatal("panic response or log leaked token")
	}
}

func TestReviewLifecyclePasscodeLockRevokeAndIdentityIsolation(t *testing.T) {
	_, fixture := newTestReviewHub(t)
	reviewtest.CheckLifecycle(t, fixture)
}

func TestReviewExpirationSharingOriginAndAuthIsolation(t *testing.T) {
	hub, fixture := newTestReviewHub(t)
	hub.cfg.Sharing = &SharingConfig{PublicOrigin: "https://share.example.test"}
	fixture.Handler = withProtocol2(hub.routes())
	reviewtest.CheckExpiration(t, fixture, readOnlyReviewRoutes(hub))
}

func TestReviewQuoteAnchors(t *testing.T) {
	_, fixture := newTestReviewHub(t)
	reviewtest.CheckQuoteAnchors(t, fixture)
}

func TestReviewSignedInvitesLifecycleAndVerification(t *testing.T) {
	hub, fixture := newTestReviewHub(t)
	reviewtest.CheckInvites(t, fixture, readOnlyReviewRoutes(hub), func() []byte {
		restarted := &Hub{cfg: &Config{dir: hub.cfg.dir, Token: "different-fallback"}, logger: log.New(io.Discard, "", 0)}
		return restarted.reviewInviteKey()
	})
}

func TestReviewDigestBatchingCoalescingAndManualFlush(t *testing.T) {
	hub, fixture := newTestReviewHub(t)
	reviewtest.CheckBatching(t, fixture, reviewNotifications(t, hub))
}

func reviewManagers(t *testing.T) (*Hub, reviewtest.Fixture) {
	hub, fixture := newTestReviewHub(t)
	hub.cfg.Machines = []MachineConfig{{ID: "m-a"}, {ID: "m-b"}}
	for mid, owner := range map[string]string{"m-a": assistantwire.AssistantID, "m-b": "mgr-b"} {
		_ = hub.devices.owners.Transfer(context.Background(), nil, mid, owner, "")
	}
	hub.bus.current["mgr-b"] = &busConn{presence: busPresence{ID: "mgr-b", Features: []string{"modules", "module.external-review"}}}
	return hub, fixture
}

func TestAssistantAppReviewsBridge(t *testing.T) {
	hub, fixture := reviewManagers(t)
	reviewtest.CheckBridge(t, fixture, hub.assistantAppCall, hub.reviewInviteKey())
}

func TestAssistantAppReviewsSecondaryManagerIsolationAndPreLimitScope(t *testing.T) {
	hub, fixture := reviewManagers(t)
	reviewtest.CheckManagerScope(t, fixture, hub.assistantAppCall)
}

func TestReviewSectionLabelsSeenAndPersistentEcho(t *testing.T) {
	h, fixture := newTestReviewHub(t)
	h.store = &fakeReviewHubStore{Store: newPairStore(), Memory: fixture.Store}
	_ = h.devices.owners.Transfer(context.Background(), nil, "m-1", assistantwire.AssistantID, "")
	messages := reviewNotifications(t, h)
	mgr, _ := connectInboxManager(t, h)
	h.bus.mu.Lock()
	h.bus.current[assistantwire.AssistantID].presence.Features = []string{"modules", "module.external-review"}
	h.bus.mu.Unlock()
	var gotQuiet assistantwire.HTTPRequest
	mgr.mu.Lock()
	mgr.http = func(_ context.Context, r assistantwire.HTTPRequest) (any, error) {
		mgr.mu.Lock()
		gotQuiet = r
		mgr.mu.Unlock()
		return assistantwire.HTTPResponse{Status: http.StatusAccepted, Body: json.RawMessage(`{"kept":true}`)}, nil
	}
	mgr.mu.Unlock()

	reviewtest.CheckEcho(t, fixture, reviewsections.Labels, messages, func() (assistantwire.InboxRound, assistantwire.HTTPRequest) {
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		if len(mgr.rounds) != 1 {
			t.Fatalf("got %d inbox rounds", len(mgr.rounds))
		}
		return mgr.rounds[0], gotQuiet
	})
}

func TestReviewCenterOwnerReplyResolutionAndAnchorRecovery(t *testing.T) {
	_, fixture := newTestReviewHub(t)
	reviewtest.CheckResolution(t, fixture)
}

func TestOwnerReviewAssetEndpoint(t *testing.T) {
	_, fixture := newTestReviewHub(t)
	reviewtest.CheckOwnerAsset(t, fixture)
}

func TestExternalReviewPluginOptInGate(t *testing.T) {
	h, fixture := newTestReviewHub(t)
	h.cfg.Machines = []MachineConfig{{ID: "m-1"}}
	_ = h.devices.owners.Transfer(context.Background(), nil, "m-1", assistantwire.AssistantID, "")
	reviewtest.CheckOptInGate(t, fixture, reviewNotifications(t, h), func(f []string) { setDefaultManagerFeatures(h, f) }, h.assistantAppCall)
}

func TestReviewDigestFitsByteBudgetAndDoesNotBlockNextBatch(t *testing.T) {
	_, fixture := newTestReviewHub(t)
	reviewtest.CheckDefaultByteBudget(t, fixture)
}
