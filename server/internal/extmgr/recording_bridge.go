package extmgr

import (
	"context"
	"net/http"
)

// The trusted recording proxy context marks requests that already passed the
// recording candidate admission. The route pipeline that owns this marker
// moves with the recording HTTP routes in the second PR; the bridge and token
// lifecycle no longer live in the manager package.

type trustedRecordingProxyContext struct{}

func withTrustedRecordingProxy(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), trustedRecordingProxyContext{}, true))
}

func trustedRecordingProxyRequest(r *http.Request) bool {
	trusted, _ := r.Context().Value(trustedRecordingProxyContext{}).(bool)
	return trusted
}
