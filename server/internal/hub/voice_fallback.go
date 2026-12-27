package hub

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

// Standby member voice fallback (Refs #21994): the primary-first forwarding, status predicates and local-list merging
// are in hub/federation (voice_fallback.go). This file keeps which paths and lists it is for, which voice extensions
// run here, and what federation asks of the Hub for it. Admission without the primary is peer_http.go's.

// isVoiceExtensionPath is the thin root forwarder peer_http.go and voice_origin.go call; the predicate and its full
// boundary table live in hub/federation (backed by extwire.VoiceExtensionPath).
func isVoiceExtensionPath(path string) (extID, leaf string, ok bool) {
	return federation.IsVoiceExtensionPath(path)
}

// isExtensionListRequest is the thin root forwarder peer_http.go calls.
func isExtensionListRequest(r *http.Request) (key string, ok bool) {
	return federation.IsExtensionListRequest(r)
}

// localRunningVoiceItems queries this member's own extmgr for locally running kind == "voice" extensions.
func (h *Hub) localRunningVoiceItems(ctx context.Context, p principal, key string, acceptLang string) ([]json.RawMessage, []string) {
	authed := h.localAuthedAPIHandler()
	if authed == nil {
		return nil, nil
	}
	path := "/api/v1/extensions"
	if key == "plugins" {
		path = "/api/v1/plugins"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, nil
	}
	if acceptLang != "" {
		req.Header.Set("Accept-Language", acceptLang)
	}
	req = req.WithContext(context.WithValue(req.Context(), principalKey{}, p))
	bw := newBufferedWriter()
	authed.ServeHTTP(bw, req)
	if bw.status != http.StatusOK {
		return nil, nil
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(bw.body.Bytes(), &top) != nil {
		return nil, nil
	}
	var items []json.RawMessage
	if json.Unmarshal(top[key], &items) != nil {
		return nil, nil
	}
	var out []json.RawMessage
	var ids []string
	for _, raw := range items {
		var meta struct {
			ID     string `json:"id"`
			Kind   string `json:"kind"`
			Status string `json:"status"`
		}
		if json.Unmarshal(raw, &meta) == nil && meta.Kind == "voice" && meta.Status == "running" && meta.ID != "" {
			out = append(out, raw)
			ids = append(ids, meta.ID)
		}
	}
	return out, ids
}

// serveMemberVoiceRoute is the thin root forwarder peer_http.go calls; the primary-first forwarding and local
// fallback orchestration lives in hub/federation.
func (h *Hub) serveMemberVoiceRoute(w http.ResponseWriter, r, r2 *http.Request, next http.Handler, extID, leaf string) {
	h.peerComponent().ServeMemberVoiceRoute(w, r, r2, next, extID, leaf, h.voiceFallbackDeps())
}

// serveMemberExtensionList is the thin root forwarder peer_http.go calls; the list merge orchestration lives in
// hub/federation.
func (h *Hub) serveMemberExtensionList(w http.ResponseWriter, r, r2 *http.Request, key string) {
	h.peerComponent().ServeMemberExtensionList(w, r, r2, key, h.voiceFallbackDeps())
}

// voiceFallbackDeps adapts the root Hub to the narrow federation voice fallback port. The Hub, its machines and the
// root principal never cross into the federation package.
func (h *Hub) voiceFallbackDeps() federation.VoiceFallbackDeps {
	return federation.VoiceFallbackDeps{
		MeshTTLOf:                meshTTLOf,
		AdmitFallback:            h.admitFallback,
		LocalAuthedAPIHandler:    h.localAuthedAPIHandler,
		StripUnknownLocalManager: h.stripUnknownLocalManager,
		LocalRunningVoiceItems: func(ctx context.Context, r *http.Request, key, acceptLang string) ([]json.RawMessage, []string) {
			return h.localRunningVoiceItems(ctx, principalOf(r.Context()), key, acceptLang)
		},
		ObserveLocalRequest: func(authed http.Handler, w http.ResponseWriter, r *http.Request) {
			p := principalOf(r.Context())
			h.observeClientRequest(authed, httpauth.AuthenticatedWriter(w, p.signed != nil), r, p)
		},
		NamedManager: namedManager,
		KnownManager: h.knownManager,
	}
}
