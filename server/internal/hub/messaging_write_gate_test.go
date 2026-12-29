package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/hub/federation/voice"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/proto"
)

// The hub's auth layer holds outward messaging writes to the user's own signed-in devices: the hub's token is refused
// on loopback too (any process that read hub.json has it), an extension's token even when its manager says the route
// is open, a pairing code not yet traded and an answer-only device; the user's phone passes. Reads stay open to the
// hub's token and the phone, and the approval chain (a card the phone resolves) and other writes are not this gate's.
func TestMessagingWriteGate(t *testing.T) {
	h := newTestHub(t)
	store := newPairStore()
	h.store = store
	h.cfg.Token = "synthetic-master"
	ctx := t.Context()
	if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: "dev_phone", Name: "Phone", Role: roleFull}, hashToken("synthetic-phone")); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: "dev_watch", Name: "Watch", Role: roleAnswer}, hashToken("synthetic-watch")); err != nil {
		t.Fatal(err)
	}
	if err := store.CreatePairToken(ctx, hashToken("jp_synthetic-pair"), time.Now().Add(time.Hour), ""); err != nil {
		t.Fatal(err)
	}
	f := extTokensOf(t, h)
	extTok := f.issue("example-sender", "Example sender", extension.HubScopes)
	f.mu.Lock()
	f.openAll = true // even a manager that says the route is open does not make an extension the user's hand
	f.mu.Unlock()

	var reached []string
	gate := h.auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = append(reached, r.Method+" "+r.URL.Path+" "+principalOf(r.Context()).ID)
		w.WriteHeader(http.StatusNoContent)
	}))
	do := func(method, path, token string) *httptest.ResponseRecorder {
		t.Helper()
		reached = nil
		return securityRequest(gate, method, path, token, `{"text":"hi"}`, "127.0.0.1:1", false)
	}
	refused := func(what string, w *httptest.ResponseRecorder) {
		t.Helper()
		var body map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		if w.Code != http.StatusForbidden || body["code"] != httpauth.CodeMessagingWriteNeedsDevice || len(reached) != 0 {
			t.Fatalf("%s: %d %s, reached %v", what, w.Code, w.Body.String(), reached)
		}
		if msg, _ := body["error"].(string); strings.Contains(msg, "synthetic") {
			t.Fatalf("%s: the refusal names a credential: %s", what, msg)
		}
	}
	passed := func(what string, w *httptest.ResponseRecorder) {
		t.Helper()
		if w.Code != http.StatusNoContent || len(reached) != 1 {
			t.Fatalf("%s: %d %s", what, w.Code, w.Body.String())
		}
	}
	writes := []struct{ method, path string }{
		{"POST", "/api/v1/messaging/lark/conversations/c1/messages"},
		{"POST", "/api/v1/messaging/lark/conversations/c1/outbound"},
		{"POST", "/api/v1/messaging/lark/conversations/c1/attachments"},
		{"POST", "/api/v1/messaging/lark/messages/m1/reactions"},
		{"POST", "/api/v1/messaging/lark/documents/comments/t1/replies"},
		{"POST", "/api/v1/lark/messages/m1/replies"},
		{"POST", "/api/v1/lark/documents/comments"},
		{"POST", "/api/v1//lark/messages/m1/forward"},
	}
	for _, wr := range writes {
		what := wr.method + " " + wr.path
		refused("the hub's token on loopback: "+what, do(wr.method, wr.path, "synthetic-master"))
		refused("an extension's token: "+what, do(wr.method, wr.path, extTok))
		refused("a pairing code: "+what, do(wr.method, wr.path, "jp_synthetic-pair"))
		w := do(wr.method, wr.path, "synthetic-watch")
		if w.Code != http.StatusForbidden || len(reached) != 0 {
			t.Fatalf("an answer-only device: %s: %d", what, w.Code)
		}
		passed("the user's phone: "+what, do(wr.method, wr.path, "synthetic-phone"))
		if !strings.HasSuffix(reached[0], " dev_phone") {
			t.Fatalf("the phone's write reached the handler as %q", reached[0])
		}
	}
	// The phone's own write is refused when it was spoken.
	r := httptest.NewRequest("POST", "/api/v1/messaging/lark/conversations/c1/messages?input_source=voice", strings.NewReader("{}"))
	r.Header.Set("Authorization", "Bearer synthetic-phone")
	w, before := httptest.NewRecorder(), len(reached)
	if gate.ServeHTTP(w, r); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), voice.CodeGestureRequired) || len(reached) != before {
		t.Fatalf("a spoken write: %d %s", w.Code, w.Body.String())
	}
	// From the internet the hub's token is refused as ever (master_token_local_only), before this gate.
	if w := securityRequest(gate, "POST", "/api/v1/messaging/lark/conversations/c1/messages", "synthetic-master", "{}", "198.51.100.8:1", true); w.Code != http.StatusForbidden {
		t.Fatalf("the hub's token from the internet: %d %s", w.Code, w.Body.String())
	}

	// Reads are not this gate's: the hub's token and the phone read the chats as before.
	for _, path := range []string{"/api/v1/messaging", "/api/v1/messaging/lark/conversations", "/api/v1/messaging/lark/conversations/c1/messages", "/api/v1/messaging/lark/conversations/c1/senders", "/api/v1/lark/status", "/api/v1/lark/media/k"} {
		passed("the hub's token reads "+path, do("GET", path, "synthetic-master"))
		passed("the phone reads "+path, do("GET", path, "synthetic-phone"))
	}
	// The approval chain: the phone resolves the card that holds an agent's send (the connector gate runs it after),
	// and the hub's own writes elsewhere are not held here.
	passed("the phone approves the card", do("POST", "/api/v1/interactions/card-1/resolve", "synthetic-phone"))
	passed("the hub's token writes elsewhere", do("POST", "/api/v1/sessions/m/s/messages", "synthetic-master"))
}

// Voice may not approve a high-risk card: neither the phone's spoken answer nor a voice extension reaches the manager.
func TestVoiceNeedsGestureForHighRiskCard(t *testing.T) {
	h, m := handoffBusHub(t)
	mux := http.NewServeMux()
	h.fleetRoutesRelayed(mux)
	h.reported.cards.Announce(proto.Interaction{ID: "ix", Manager: assistantwire.AssistantID, Kind: proto.IxQuestion, DecisionClass: proto.DecisionMoney})
	phone := principal{ID: "d1", Role: roleFull}
	for _, c := range []struct {
		name, body string
		who        principal
		code       int
	}{
		{"spoken", `{"allow":true,"source":"voice"}`, phone, http.StatusForbidden},
		{"voice extension", `{"allow":true}`, principal{ID: "x1", Role: roleExtension, Extension: "voice", Manager: assistantwire.AssistantID}, http.StatusForbidden},
		{"spoken no", `{"allow":false,"source":"voice"}`, phone, http.StatusOK},
		{"pinch", `{"allow":true}`, phone, http.StatusOK},
	} {
		r := httptest.NewRequest("POST", "/api/v1/interactions/ix/resolve", strings.NewReader(c.body))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, c.who)))
		relayed, _, _ := m.took()
		if w.Code != c.code || (len(relayed) == 1) != (c.code == http.StatusOK) || strings.Contains(w.Body.String(), voice.CodeGestureRequired) == (c.code == http.StatusOK) {
			t.Errorf("%s: %d %s, relayed %d", c.name, w.Code, w.Body.String(), len(relayed))
		}
	}
}
