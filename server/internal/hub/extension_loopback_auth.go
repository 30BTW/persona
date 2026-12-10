package hub

import (
	"context"
	"html"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	loopbackCallbackMaxParamLen = 4096
	loopbackCallbackTimeout     = 70 * time.Second
)

// extensionLoopbackAuthRoutes registers the hub's unauthenticated, loopback-only OAuth callback route for
// same-machine Web extension sign-in. It never reflects any user, query, or extension string into HTML.
func (h *Hub) extensionLoopbackAuthRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/auth/extension-loopback/{token}", h.handleExtensionLoopbackCallback)
}

func (h *Hub) handleExtensionLoopbackCallback(w http.ResponseWriter, r *http.Request) {
	lang := h.requestLang(r)
	setLoopbackCallbackHeaders(w)
	if _, fwd := forwardedOf(r); fwd || h.sourceOf(r) != sourceLoopback || r.TLS != nil {
		writeLoopbackCallbackHTML(w, http.StatusForbidden, lang, "hub-extension_auth.loopback_cb_forbidden_title", "hub-extension_auth.loopback_cb_forbidden_body")
		return
	}
	if _, ok := extwire.LoopbackOriginFromHost(r.Host); !ok {
		writeLoopbackCallbackHTML(w, http.StatusForbidden, lang, "hub-extension_auth.loopback_cb_forbidden_title", "hub-extension_auth.loopback_cb_forbidden_body")
		return
	}
	token := r.PathValue("token")
	if !extwire.ValidLoopbackToken(token) {
		writeLoopbackCallbackHTML(w, http.StatusGone, lang, "hub-extension_auth.loopback_cb_expired_title", "hub-extension_auth.loopback_cb_expired_body")
		return
	}
	q := r.URL.Query()
	code := q.Get("code")
	state := q.Get("state")
	errCode := q.Get("error")
	if len(code) > loopbackCallbackMaxParamLen || len(state) > loopbackCallbackMaxParamLen || len(errCode) > loopbackCallbackMaxParamLen {
		writeLoopbackCallbackHTML(w, http.StatusBadRequest, lang, "hub-extension_auth.loopback_cb_failed_title", "hub-extension_auth.loopback_cb_failed_body")
		return
	}
	params := extwire.LoopbackAuthCallbackParams{
		Token:       token,
		Code:        strings.TrimSpace(code),
		State:       wire.AuthPromptState(strings.TrimSpace(state)),
		ErrorReason: strings.TrimSpace(errCode),
	}
	ctx, cancel := context.WithTimeout(r.Context(), loopbackCallbackTimeout)
	defer cancel()
	outcome := h.dispatchLoopbackAuthCallback(ctx, params)
	switch outcome {
	case extwire.LoopbackOutcomeCompleted:
		writeLoopbackCallbackHTML(w, http.StatusOK, lang, "hub-extension_auth.loopback_cb_done_title", "hub-extension_auth.loopback_cb_done_body")
	case extwire.LoopbackOutcomeNextStep:
		writeLoopbackCallbackHTML(w, http.StatusOK, lang, "hub-extension_auth.loopback_cb_next_title", "hub-extension_auth.loopback_cb_next_body")
	case extwire.LoopbackOutcomeOAuthError:
		writeLoopbackCallbackHTML(w, http.StatusBadRequest, lang, "hub-extension_auth.loopback_cb_denied_title", "hub-extension_auth.loopback_cb_denied_body")
	case extwire.LoopbackOutcomeStateMismatch:
		writeLoopbackCallbackHTML(w, http.StatusBadRequest, lang, "hub-extension_auth.loopback_cb_state_title", "hub-extension_auth.loopback_cb_state_body")
	case extwire.LoopbackOutcomeInvalidOrExpired:
		writeLoopbackCallbackHTML(w, http.StatusGone, lang, "hub-extension_auth.loopback_cb_expired_title", "hub-extension_auth.loopback_cb_expired_body")
	default:
		writeLoopbackCallbackHTML(w, http.StatusBadGateway, lang, "hub-extension_auth.loopback_cb_failed_title", "hub-extension_auth.loopback_cb_failed_body")
	}
}

func (h *Hub) dispatchLoopbackAuthCallback(ctx context.Context, params extwire.LoopbackAuthCallbackParams) extwire.LoopbackAuthOutcome {
	candidates := h.loopbackCallbackManagers(ctx)
	if len(candidates) == 0 {
		return extwire.LoopbackOutcomeFailed
	}
	anyOffline := false
	for _, c := range candidates {
		var res extwire.LoopbackAuthCallbackResult
		if err := callExtensionManager(ctx, busConnCaller{c: c}, extwire.HubExtensionAuthLoopbackCallback, params, &res); err != nil {
			anyOffline = true
			continue
		}
		if res.Outcome == extwire.LoopbackOutcomeInvalidOrExpired {
			continue
		}
		if res.Outcome.Valid() {
			return res.Outcome
		}
		return extwire.LoopbackOutcomeFailed
	}
	if anyOffline {
		return extwire.LoopbackOutcomeFailed
	}
	return extwire.LoopbackOutcomeInvalidOrExpired
}

type busConnCaller struct {
	c *busConn
}

func (b busConnCaller) Call(ctx context.Context, method string, params, out any) error {
	if b.c == nil || b.c.ident.Role != bus.RoleManager {
		return errBusOffline
	}
	return b.c.peer.Call(ctx, method, params, out)
}

func (h *Hub) loopbackCallbackManagers(ctx context.Context) []*busConn {
	seen := map[string]bool{}
	var out []*busConn
	add := func(id string) {
		if id == "" || seen[id] {
			return
		}
		if c := h.busConnOf(id); c != nil && c.ident.Role == bus.RoleManager {
			seen[id] = true
			out = append(out, c)
		}
	}
	add(h.defaultOwner(ctx))
	for _, p := range h.busRoster() {
		if p.Role == bus.RoleManager {
			add(p.ID)
		}
	}
	return out
}

func setLoopbackCallbackHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
}

func writeLoopbackCallbackHTML(w http.ResponseWriter, status int, lang i18n.Lang, titleKey, bodyKey string) {
	title := html.EscapeString(i18n.T(lang, titleKey))
	body := html.EscapeString(i18n.T(lang, bodyKey))
	w.WriteHeader(status)
	_, _ = w.Write([]byte("<!doctype html><html><head><meta charset=\"utf-8\"><title>" + title + "</title></head><body><h1>" + title + "</h1><p>" + body + "</p></body></html>"))
}
