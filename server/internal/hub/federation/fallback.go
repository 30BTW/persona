package federation

import (
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

// AdmitFallback admits a request this member may answer in the primary's
// stead: by a credential of its own (local), by the primary's just-issued
// verdict (verified), or, with the primary unreachable, by what it said before
// (a remembered identity). A nil request means the fallback replay already
// answered. The Hub core owns token lookup, the device permission rule and
// client admission through narrow ports; federation orders the checks.
func (h *peer) AdmitFallback(w http.ResponseWriter, r *http.Request, verified *PeerIdentity, unreachable bool, replay func()) (admitted *http.Request, local, signed bool) {
	tok, signed, cleaned := httpauth.Credential(r)
	if signed {
		if verified == nil || verified.Signed == nil || time.Now().Unix() >= verified.Signed.Exp || !h.Host.ManagerKnownForRequest(r) {
			replay()
			return nil, false, false
		}
	} else if tok == "" {
		if unreachable {
			h.Host.SecurityError(w, r, http.StatusUnauthorized, "", 0)
		} else {
			replay()
		}
		return nil, false, false
	}

	var credential any
	var fact Principal
	if tok != "" {
		credential, fact, local = h.Host.LookupCredential(r.Context(), tok)
	}
	if !local {
		switch {
		case verified != nil:
			credential = h.Host.PeerCredential(*verified)
			fact = peerPrincipal(*verified)
		case unreachable && !signed:
			if known, ok := h.KnownIdentity(tok); ok {
				credential = h.Host.PeerCredential(known)
				fact = peerPrincipal(known)
			}
		}
		if fact.Role != roleFull || h.Host.IsDeviceRevoked(fact.ID) {
			replay()
			return nil, false, false
		}
	}

	if h.Host.SourceIsPublic(r) && fact.ID == "" {
		h.Host.SecurityError(w, r, http.StatusForbidden, "master_token_local_only", 0)
		return nil, false, false
	}
	if !h.Host.RequestAllowed(fact, r.Method, r.URL.Path) {
		h.Host.DeviceAccessDenied(w)
		return nil, false, false
	}
	if !local {
		r = cleaned
	}
	if r = h.Host.AdmitClient(w, r, credential); r == nil {
		return nil, false, false
	}
	return r, local, h.Host.RequestSigned(r)
}

func peerPrincipal(id PeerIdentity) Principal {
	pair := ""
	if id.Pair {
		pair = "peer"
	}
	return Principal{ID: id.ID, Name: id.Name, Role: id.Role, PairHash: pair}
}
