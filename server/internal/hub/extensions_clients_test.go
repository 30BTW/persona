package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extwire"
)

func TestExtensionUIPlatformIsRelayedToTheManager(t *testing.T) {
	h, _, _, srv := relayTestHub(t)
	for _, tc := range []struct{ path, client, want string }{
		{"/api/v1/extensions/-/ui", "desktop/1", "web"},
		{"/api/v1/extensions/-/ui?platform=ios", "android/1", "ios"},
		{"/api/v1/plugins/-/ui", "macos-app/1", "mac"},
		{"/api/v1/extensions/-/ui", "", ""},
	} {
		r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+tc.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer "+h.cfg.Token)
		r.Header.Set(extwire.HeaderClient, tc.client)
		r.Header.Set(extwire.HeaderUIPlatform, "untrusted")
		res, err := srv.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		var headers map[string]string
		decodeErr := json.NewDecoder(res.Body).Decode(&headers)
		res.Body.Close()
		got := headers[http.CanonicalHeaderKey(extwire.HeaderUIPlatform)]
		if res.StatusCode != http.StatusOK || decodeErr != nil || got != tc.want {
			t.Errorf("%s from %q -> %d, platform %q, want %q (%v)", tc.path, tc.client, res.StatusCode, got, tc.want, decodeErr)
		}
	}
}

func TestExtensionUIKeptAnswersByPlatform(t *testing.T) {
	h := newTestHub(t)
	const manager = "fixture-manager"
	const path = "/api/v1/extensions/-/ui?placement=nav_page"
	request := func(path, client string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		return r.WithContext(context.WithValue(r.Context(), requestClientKey{}, parseRequestClient(client)))
	}

	h.ext.kept = map[string]keptAnswer{}
	for client, body := range map[string]string{
		"":            "unfiltered",
		"ios-app/1":   "iOS",
		"macos-app/1": "Mac",
		"web/1":       "Web",
	} {
		r := request(path, client)
		h.ext.kept[keptAnswerKey(r, manager, relayedUIPlatform(r))] = keptAnswer{body: []byte(body)}
	}
	override := path + "&platform=ios"
	r := request(override, "web/1")
	h.ext.kept[keptAnswerKey(r, manager, relayedUIPlatform(r))] = keptAnswer{body: []byte("explicit iOS")}
	for _, tc := range []struct {
		path, client, want string
		status             int
	}{
		{path, "", "unfiltered", http.StatusOK},
		{path, "ios-app/2", "iOS", http.StatusOK},
		{path, "watchos-widget/2", "iOS", http.StatusOK},
		{path, "macos-app/2", "Mac", http.StatusOK},
		{path, "desktop/1", "Web", http.StatusOK},
		{path, "android/1", "assistant_offline", http.StatusServiceUnavailable},
		{path, "unknown/1", "unfiltered", http.StatusOK},
		{override, "desktop/1", "explicit iOS", http.StatusOK},
		{override, "android/1", "explicit iOS", http.StatusOK},
	} {
		w := httptest.NewRecorder()
		h.relayTo(w, request(tc.path, tc.client), false, manager)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("%s from %q -> %d %q, want %d %q", tc.path, tc.client, w.Code, w.Body, tc.status, tc.want)
		}
	}
}
