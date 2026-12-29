package hub

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
)

// compat.TestCleanHeaders covers the values; this covers that both entry points clean every contract header.
func TestContractHeaderAdmissionAndConflict(t *testing.T) {
	for _, name := range contractHeaders {
		for current, want := range map[string][2]int{"": {http.StatusNoContent, http.StatusLoopDetected}, "new": {http.StatusBadRequest, http.StatusBadRequest}} {
			r := httptest.NewRequest("POST", "/api/v1/sessions", nil)
			r.Header = http.Header{http.CanonicalHeaderKey(name): {current}, compat.HeaderName(name): {"1"}}
			w, peer := httptest.NewRecorder(), httptest.NewRecorder()
			(&Hub{}).servePeerHTTP(peer, r.Clone(r.Context())) // A TTL under its old name counts as no TTL.
			compatibilityRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get(name) != "" || r.Header.Get(compat.HeaderName(name)) != "" {
					t.Errorf("%s reached the handler: %v", name, r.Header)
				}
				w.WriteHeader(http.StatusNoContent)
			})).ServeHTTP(w, r)
			if got := [2]int{w.Code, peer.Code}; got != want {
				t.Errorf("%s %q with the old name set: request and peer status %v, want %v", name, current, got, want)
			}
		}
	}
}

func TestPushStartUsesPersistedDeviceCapability(t *testing.T) {
	p := startPayload(FleetState{NeedsYou: 1}, time.Unix(1, 0), false)
	old := compatibleStartPayload(Device{}, p)
	if old["aps"].(map[string]any)["attributes-type"] != "JarvisActivityAttributes" {
		t.Fatal(old)
	}
	if p["aps"].(map[string]any)["attributes-type"] != "PersonaActivityAttributes" {
		t.Fatal("shared payload mutated")
	}
	current := compatibleStartPayload(Device{Features: []string{compat.Feature}}, p)
	if current["aps"].(map[string]any)["attributes-type"] != "PersonaActivityAttributes" {
		t.Fatal(current)
	}
	if got := cleanFeatures([]string{compat.Feature, "unknown"}); len(got) != 1 || got[0] != compat.Feature {
		t.Fatal(got)
	}
}
