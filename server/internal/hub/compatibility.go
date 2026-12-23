package hub

import (
	"maps"
	"net/http"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
)

var contractHeaders = []string{"X-Persona-Client", "X-Persona-Op-Id", "X-Persona-CSRF",
	hdrPeerTTL, hdrPeerSource, hdrPeerNode, hdrPeerTunnel, hdrPeerClient, hdrPeerFrom}

// compatibilityRequests normalizes names before authentication and receipt
// admission. Conflicting aliases cannot be used to present two different facts
// to an older and a newer hop. It does not buffer bodies or streaming responses.
func compatibilityRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, name := range contractHeaders {
			if compat.HeaderConflict(r.Header, name) {
				writeErrCode(w, http.StatusBadRequest, "bad_request", i18n.Err("hub-compatibility.header_conflict"))
				return
			}
			if value := compat.Header(r.Header, name); value != "" {
				compat.SetHeader(r.Header, name, value)
			}
		}
		next.ServeHTTP(w, r)
	})
}

// Push capabilities are persisted at device registration; a socket hello alone
// cannot identify an offline device or its push-to-start token.
func compatibleStartPayload(d Device, payload map[string]any) map[string]any {
	if hasFeature(d, compat.Feature) {
		return payload
	}
	out := maps.Clone(payload)
	if aps, ok := payload["aps"].(map[string]any); ok {
		copy := maps.Clone(aps)
		if copy["event"] == "start" {
			copy["attributes-type"] = compat.ActivityAttributes
		}
		out["aps"] = copy
	}
	return out
}
