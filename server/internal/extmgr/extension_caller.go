package extmgr

import (
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/extwire"
)

// setCallerHeaders replaces all incoming Persona headers with the authenticated
// caller's identity and language. Never relay credentials, scopes or call context.
func (h *Manager) setCallerHeaders(r *http.Request) {
	p := principalOf(r.Context())
	lang := h.requestLang(r)
	for k := range r.Header {
		if strings.HasPrefix(strings.ToLower(k), "x-persona-") {
			delete(r.Header, k)
		}
	}
	r.Header.Set(extwire.HeaderDevice, p.ID)
	r.Header.Set(extwire.HeaderRole, p.Role)
	r.Header.Set(extwire.HeaderLang, string(lang))
}
