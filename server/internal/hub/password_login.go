package hub

import (
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The protocol lifetime/capacity constants moved to hub/httpauth with the routes (H12, #34788); these
// aliases keep the root flow state and the browser handshake capacity check under their old names.
const (
	passwordFlowLifetime = httpauth.PasswordFlowLifetime
	passwordFlowLimit    = httpauth.PasswordFlowLimit
)

type passwordFlow struct {
	until                                     time.Time
	registration                              *db.ClientPassword
	admin, previous                           string
	mac                                       []byte
	revision, name, kind, challenge, replaces string
}

type passwordLoginState struct {
	mu                    sync.Mutex
	flows                 map[string]passwordFlow
	limits, global, peers authLimiter
}

func (s *passwordLoginState) put(f passwordFlow) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, p := range s.flows {
		if !time.Now().Before(p.until) {
			delete(s.flows, id)
		}
	}
	if len(s.flows) >= passwordFlowLimit {
		return "", false
	}
	if s.flows == nil {
		s.flows = make(map[string]passwordFlow)
	}
	id := randomToken()
	f.until = time.Now().Add(passwordFlowLifetime)
	s.flows[id] = f
	return id, true
}

// take always consumes the state, including failed proofs and wrong PKCE verifiers.
func (s *passwordLoginState) take(id string) (passwordFlow, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.flows[id]
	delete(s.flows, id)
	return f, ok && time.Now().Before(f.until)
}

func (h *Hub) passwordLimited(w http.ResponseWriter, r *http.Request, count bool) bool {
	now := time.Now()
	s := &h.passwordLogin
	type budget struct {
		limiter *authLimiter
		key     string
		cfg     SecurityConfig
	}
	entries := []budget{
		{&s.limits, authSourceKey(r), h.cfg.Security}, {&s.global, "all", h.publicAdminLimits()},
	}
	if peer := authProxyPeerKey(r); peer != "" {
		entries = append(entries, budget{&s.peers, peer, h.publicAdminLimits()})
	}
	for _, entry := range entries {
		if d := entry.limiter.retry(entry.key, now, entry.cfg); d > 0 {
			retryAfter(w, d)
			writeErrCode(w, 429, "rate_limited", i18n.Err("hub-password_login.rate_limited"))
			return true
		}
	}
	// Charge starts, since a wrong password is normally detected by the client before KE3 is sent.
	if count {
		s.limits.fail(authSourceKey(r), now, h.cfg.Security)
		s.global.fail("all", now, h.publicAdminLimits())
		if peer := authProxyPeerKey(r); peer != "" {
			s.peers.fail(peer, now, h.publicAdminLimits())
		}
	}
	return false
}

// passwordLoginRoutes mounts the unauthenticated password surface through hub/httpauth, which owns
// registration, parsing, validation, typed wire records and error mapping (H12, #34788).
func (h *Hub) passwordLoginRoutes(mux *http.ServeMux) {
	h.registerPasswordLoginRoutes(mux, h.passwordLoginHandler())
}

func (h *Hub) passwordLoginHandler() http.Handler {
	return httpauth.NewPasswordLoginHandler(h.passwordDeps())
}

func (h *Hub) registerPasswordLoginRoutes(mux *http.ServeMux, handler http.Handler) {
	httpauth.RegisterPasswordPrefix(mux, h.passwordDeps(), handler)
}

func (h *Hub) adminPasswordLoginRoutes(mux *http.ServeMux) {
	httpauth.RegisterAdminPasswordRoutes(mux, h.passwordDeps())
}

// passwordDeps binds the httpauth password routes to this Hub's store, handshake state, rate budgets
// and lifecycle. The concrete root flow record is adapted to the route package's port record.
func (h *Hub) passwordDeps() httpauth.PasswordDeps {
	return httpauth.PasswordDeps{
		Store: func() httpauth.PasswordStore {
			s, _ := h.store.(httpauth.PasswordStore)
			return s
		},
		Limited:             h.passwordLimited,
		PutFlow:             h.putPasswordFlow,
		TakeFlow:            h.takePasswordFlow,
		HubID:               h.hubID,
		HubName:             h.hubName,
		RandomHex:           randomHex,
		RandomToken:         randomToken,
		HashToken:           hashToken,
		ReplaceToken:        h.replaceDeviceToken,
		NotifyPairing:       h.notifyPairing,
		Revoked:             h.revoked,
		CurrentAdminSession: h.currentAdminSession,
		MemberRefuses:       h.memberRefuses,
		Forwarded: func(r *http.Request) bool {
			_, forwarded := forwardedOf(r)
			return forwarded
		},
		PlainLinkAllowed: h.plainLinkAllowed,
		AdminWriteCheck:  adminWriteCheck,
		DRQuarantined:    h.admin.dr.Quarantined,
		DRErrorCode:      func() string { return h.admin.dr.ErrorCode() },
		QuiesceBegin:     func() bool { return h.quiesce.begin() },
		QuiesceEnd:       func() { h.quiesce.end() },
		MemberForward:    func(next http.Handler) http.Handler { return h.memberForward(next) },
	}
}

func (h *Hub) putPasswordFlow(f httpauth.PasswordFlow) (string, bool) {
	return h.passwordLogin.put(passwordFlow{
		until:        f.Until,
		registration: f.Registration,
		admin:        f.Admin,
		previous:     f.Previous,
		mac:          f.MAC,
		revision:     f.Revision,
		name:         f.Name,
		kind:         f.Kind,
		challenge:    f.Challenge,
		replaces:     f.Replaces,
	})
}

func (h *Hub) takePasswordFlow(id string) (httpauth.PasswordFlow, bool) {
	f, ok := h.passwordLogin.take(id)
	return httpauth.PasswordFlow{
		Until:        f.until,
		Registration: f.registration,
		Admin:        f.admin,
		Previous:     f.previous,
		MAC:          f.mac,
		Revision:     f.revision,
		Name:         f.name,
		Kind:         f.kind,
		Challenge:    f.challenge,
		Replaces:     f.replaces,
	}, ok
}
