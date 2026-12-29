package deepseekspeech

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTranscriptionWSRejectsCrossOrigin(t *testing.T) {
	pl := newPlugin(settingsForm{}, "", "en", nil)
	r := httptest.NewRequest(http.MethodGet, "http://192.0.2.1/", nil)
	r.SetPathValue("cid", TranscriptionContribution)
	r.Header.Set("Connection", "Upgrade")
	r.Header.Set("Upgrade", "websocket")
	r.Header.Set("Sec-WebSocket-Version", "13")
	r.Header.Set("Sec-WebSocket-Key", base64.StdEncoding.EncodeToString(make([]byte, 16)))
	r.Header.Set("Origin", "https://example.com")

	// Check the response without opening a network connection.
	w := httptest.NewRecorder()
	pl.serveTranscriptionWS(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("cross-origin handshake status = %d, want 403; body: %s", w.Code, w.Body.String())
	}
}
