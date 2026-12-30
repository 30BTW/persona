package httpauth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

const (
	probeLabel       = "web-public-probe"
	probeIDPrefix    = "probe_"
	probeTokenPrefix = "jd_probe_"
	probeSelf        = "/api/v1/auth/readonly-sessions/self"
)

// ProbeSessions owns one ephemeral credential per hub. Never put it into the device
// store: a previous hub version would interpret a persisted readonly row as a reader.
// Only the digest is retained. Restart, rotation and switch-off end the session.
type ProbeSessions struct {
	mu      sync.Mutex
	stopped bool
	current *probeSession
}

type probeSession struct {
	id       string
	digest   [sha256.Size]byte
	expires  time.Time
	lifetime context.Context
	cancel   context.CancelFunc
}

func (r *readOnlySessionHandlers) createProbe(w http.ResponseWriter, body readOnlySessionCreateRequest, ttl time.Duration) {
	if body.Scopes == nil || len(body.Scopes) != 0 {
		WriteReadOnlyError(w, http.StatusBadRequest, "invalid_readonly_scopes", "probe scopes must be an empty array", "")
		return
	}
	if body.Label != "" && body.Label != probeLabel {
		WriteReadOnlyError(w, http.StatusBadRequest, "invalid_label", "invalid probe label", "")
		return
	}
	if ttl < time.Millisecond || ttl > ReadOnlyMaxTTL {
		WriteReadOnlyError(w, http.StatusBadRequest, "invalid_ttl", "probe ttl must be between 1ms and 4h", "")
		return
	}
	p := r.d.Probes
	if p == nil {
		WriteReadOnlyError(w, http.StatusServiceUnavailable, "probe_unavailable", "probe unavailable", "")
		return
	}
	token := probeTokenPrefix + r.d.RandomHex(24)
	id := probeIDPrefix + r.d.RandomHex(12)
	p.mu.Lock()
	if p.stopped || !r.d.SessionsAllowed() {
		p.mu.Unlock()
		WriteReadOnlyError(w, http.StatusForbidden, "readonly_sessions_disabled", "read-only sessions are disabled", "")
		return
	}
	now := time.Now().UTC()
	expires := now.Add(ttl)
	lifetime, cancel := context.WithDeadline(context.Background(), expires)
	if p.current != nil {
		p.current.cancel()
	}
	p.current = &probeSession{id: id, digest: sha256.Sum256([]byte(token)), expires: expires, lifetime: lifetime, cancel: cancel}
	p.mu.Unlock()

	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, readOnlySessionCreated{
		ID: id, Token: token, Label: probeLabel, Role: readOnlyCredentialRole, Kind: readOnlyCredentialRole,
		Scopes: []string{}, Isolated: true, ReadOnly: true,
		IssuedAt: now.UnixMilli(), ValidUntil: expires.UnixMilli(), CreatedAt: now, ExpiresAt: expires,
	})
}

// Revoke ends only the probe, including sockets already past the handshake.
func (p *ProbeSessions) Revoke() bool { return p.revokeID("") }

func (p *ProbeSessions) revokeID(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.current == nil || id != "" && p.current.id != id {
		return false
	}
	p.current.cancel()
	p.current = nil
	return true
}

// Stop prevents concurrent issuance from outliving hub shutdown.
func (p *ProbeSessions) Stop() {
	p.mu.Lock()
	p.stopped = true
	p.mu.Unlock()
	p.Revoke()
}

func (p *ProbeSessions) authenticate(token string) *probeSession {
	if p == nil {
		return nil
	}
	digest := sha256.Sum256([]byte(token))
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.current
	if p.stopped || s == nil || subtle.ConstantTimeCompare(s.digest[:], digest[:]) != 1 ||
		s.lifetime.Err() != nil || !time.Now().Before(s.expires) {
		return nil
	}
	return s
}

// ProbeIngress reserves a disjoint credential namespace before even public health,
// sign-in and extension handlers. A prefix can only select the stricter verifier.
// The transport and private-network gates still apply.
func ProbeIngress(next, probe http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Avoid parsing query strings or cloning upgrades on ordinary bearer requests.
		token, present := extractBearerAuthorization(r.Header)
		if !present && (r.URL.RawQuery != "" || r.Header.Get("Upgrade") != "") {
			token, _, _ = Credential(r)
		}
		if !strings.HasPrefix(token, probeTokenPrefix) {
			next.ServeHTTP(w, r)
			return
		}
		probe.ServeHTTP(w, r)
	})
}

// This wire type deliberately shares no fields with the hub's rich application hello.
type probeStatus struct {
	Type       string    `json:"type,omitempty"`
	Role       string    `json:"role"`
	Kind       string    `json:"kind"`
	ReadOnly   bool      `json:"read_only"`
	Isolated   bool      `json:"isolated"`
	Scopes     []string  `json:"scopes"`
	ExpiresAt  time.Time `json:"expires_at"`
	ValidUntil int64     `json:"validUntil"`
	Features   []string  `json:"features"`
}

// ProbeHandler serves only the identity itself and the built-in static shell.
// It has no continuation to the authenticated application or a custom shell.
func (d readOnlyDeps) ProbeHandler(static http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		token, _, r := Credential(r)
		s := d.Probes.authenticate(token)
		if s == nil {
			WriteReadOnlyError(w, http.StatusUnauthorized, "invalid_token", "invalid probe credential", "")
			return
		}
		if !d.SessionsAllowed() {
			WriteReadOnlyError(w, http.StatusForbidden, "readonly_sessions_disabled", "read-only sessions are disabled", "")
			return
		}
		status := probeStatus{Role: readOnlyCredentialRole, Kind: readOnlyCredentialRole, ReadOnly: true, Isolated: true,
			Scopes: []string{}, ExpiresAt: s.expires, ValidUntil: s.expires.UnixMilli(), Features: []string{}}
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			switch name := r.URL.EscapedPath(); {
			case name == probeSelf:
				writeJSON(w, status)
				return
			case name == "/api/v1/ws" && r.Method == http.MethodGet:
				s.socket(w, r, status)
				return
			case name == "/" || name == "/index.html" || probeAsset(name):
				static.ServeHTTP(w, r)
				return
			}
		}
		WriteReadOnlyError(w, http.StatusForbidden, "readonly_forbidden", "this probe cannot access this route", "")
	})
}

func probeAsset(name string) bool {
	file, ok := strings.CutPrefix(name, "/assets/")
	return ok && !strings.ContainsAny(file, "/%\\") && !strings.HasPrefix(file, ".") &&
		(path.Ext(file) == ".js" || path.Ext(file) == ".css")
}

// Never register a probe as an application client. Discard all client messages,
// including subscriptions and resume requests. Only transport control frames
// can follow the single hello.
func (s *probeSession) socket(w http.ResponseWriter, r *http.Request, status probeStatus) {
	// Reverse proxies must preserve the original Host for Accept's same-origin check.
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{WSAuthSubprotocol}})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(16 << 10)
	helloCtx, cancelHello := context.WithTimeout(r.Context(), 10*time.Second)
	stop := context.AfterFunc(s.lifetime, func() {
		cancelHello()
		_ = conn.Close(websocket.StatusCode(4001), "read-only session ended")
	})
	defer stop()
	status.Type = "hello"
	if s.lifetime.Err() != nil || wsjson.Write(helloCtx, conn, status) != nil {
		cancelHello()
		return
	}
	cancelHello()
	for {
		if _, _, err := conn.Read(r.Context()); err != nil {
			return
		}
	}
}
