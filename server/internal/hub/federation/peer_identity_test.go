package federation

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// identityMember is a member hub: group moves it to a center and term, revoked marks a device revoked at the hub.
type identityMember struct {
	*peer
	host *identityHost
}

type identityHost struct {
	Host
	gone map[string]bool
}

func (h *identityHost) HubID() string                  { return "hub-a" }
func (h *identityHost) IsDeviceRevoked(id string) bool { return h.gone[id] }

func newIdentityMember(*testing.T) identityMember {
	host := &identityHost{gone: map[string]bool{}}
	p := NewPeer(host, &TunnelState{}, nil)
	p.running = true
	return identityMember{p, host}
}
func (m identityMember) revoked(id string) { m.host.gone[id] = true }
func (m identityMember) group(center string, term int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.peer.group = Group{Center: center, Term: term}
}

// The verdict's wire form is read by hubs of other versions: these are its exact bytes.
func TestPeerIdentityOnTheWire(t *testing.T) {
	for _, c := range []struct {
		id   PeerIdentity
		wire string
	}{
		{PeerIdentity{Role: "full"}, `{"r":"full"}`},
		{PeerIdentity{Role: "full", ID: "dev_1", Name: "Phone", RegisteredDevice: true}, `{"r":"full","id":"dev_1","n":"Phone","reg":true}`},
		{PeerIdentity{Role: "readonly", ID: "dev_2", ExpiresAt: time.Unix(5, 7)}, `{"r":"readonly","id":"dev_2","exp":5000000007}`},
		{PeerIdentity{Role: "full", ID: "pair_1", Pair: true}, `{"r":"full","id":"pair_1","p":true}`},
		{PeerIdentity{Role: "full", Signed: &SignedClient{Exp: 9, Platform: "ios", Channel: "beta", ClientProtocol: 2, MinHubProtocol: 1, Build: 52, Web: true}},
			`{"signed":{"e":9,"platform":"ios","channel":"beta","client_protocol":2,"min_hub_protocol":1,"app_build":52,"web":true},"r":"full"}`},
	} {
		raw := EncodePeerAuth(c.id)
		if b, err := base64.RawURLEncoding.DecodeString(raw); err != nil || string(b) != c.wire {
			t.Errorf("encoded %s (%v), want %s", b, err, c.wire)
		}
		if got, ok := DecodePeerAuth(raw); !ok || EncodePeerAuth(got) != raw || !got.ExpiresAt.Equal(c.id.ExpiresAt) {
			t.Errorf("%s decodes as %+v %v", c.wire, got, ok)
		}
	}
	for _, raw := range []string{"", "refused", "!", base64.RawURLEncoding.EncodeToString([]byte(`{"id":"dev_1"}`)), base64.RawURLEncoding.EncodeToString([]byte(`[]`))} {
		if id, ok := DecodePeerAuth(raw); ok {
			t.Errorf("%q decodes as %+v", raw, id)
		}
	}
}

// The verdict header says what the hub's own auth layer decided and nothing a handler wrote.
func TestPeerVerdictHeader(t *testing.T) {
	const header = "X-Persona-Peer-Auth" // the literal other hubs know
	id := PeerIdentity{Role: "full", ID: "dev_1"}
	verified := EncodePeerAuth(id)
	for name, c := range map[string]struct {
		serve func(http.ResponseWriter, *http.Request)
		want  string
	}{
		"nothing decided": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }, ""},
		"a handler's own value": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set(header, verified)
			w.WriteHeader(http.StatusOK)
		}, ""},
		"verified": {func(w http.ResponseWriter, r *http.Request) {
			NotePeerAuth(r.Context(), id)
			w.WriteHeader(http.StatusOK)
		}, verified},
		"verified, by writing":  {func(w http.ResponseWriter, r *http.Request) { NotePeerAuth(r.Context(), id); _, _ = w.Write(nil) }, verified},
		"verified, by flushing": {func(w http.ResponseWriter, r *http.Request) { NotePeerAuth(r.Context(), id); w.(http.Flusher).Flush() }, verified},
		"refused": {func(w http.ResponseWriter, r *http.Request) {
			NotePeerAuthRefused(r.Context())
			w.WriteHeader(http.StatusUnauthorized)
		}, "refused"},
		"verified, then refused": {func(w http.ResponseWriter, r *http.Request) {
			NotePeerAuth(r.Context(), id)
			NotePeerAuthRefused(r.Context())
			w.WriteHeader(http.StatusUnauthorized)
		}, "refused"},
		"decided after an informational answer": {func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusEarlyHints)
			NotePeerAuth(r.Context(), id)
			w.WriteHeader(http.StatusOK)
		}, verified},
		"decided after the answer": {func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			NotePeerAuth(r.Context(), id)
			_, _ = w.Write(nil)
		}, ""},
	} {
		rec := httptest.NewRecorder()
		w, r := WithPeerVerdict(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		c.serve(w, r)
		if got := rec.Header().Get(header); got != c.want {
			t.Errorf("%s: header %q, want %q", name, got, c.want)
		}
	}
	NotePeerAuth(context.Background(), id) // a request no member passed on: nothing to note it in
	NotePeerAuthRefused(context.Background())
}

// A kept answer goes out with its refusal, for the member to count, and never with an identity.
func TestReplayStripsAnIdentity(t *testing.T) {
	for verdict, want := range map[string]string{"refused": "refused", EncodePeerAuth(PeerIdentity{Role: "full", ID: "dev_1"}): "", "other": ""} {
		rec := httptest.NewRecorder()
		WriteReplay(rec, http.StatusNotFound, http.Header{hdrPeerAuth: {verdict}, "X-Kept": {"yes"}, "Content-Length": {"9"}}, []byte("gone"))
		if got := rec.Header().Get(hdrPeerAuth); got != want || rec.Code != http.StatusNotFound || rec.Body.String() != "gone" ||
			rec.Header().Get("X-Kept") != "yes" || rec.Header().Get("Content-Length") != "" {
			t.Errorf("verdict %q replayed as %q: %d %v %q", verdict, got, rec.Code, rec.Header(), rec.Body)
		}
	}
}

const identityCenter = "00000000-0000-4000-8000-0000000000cc"

func device(n int) PeerIdentity {
	return PeerIdentity{Role: "full", ID: fmt.Sprintf("dev_%d", n), RegisteredDevice: true}
}

// Only a full device credential the center verified is remembered, and only for the center and term it was verified in.
func TestRememberedIdentities(t *testing.T) {
	m := newIdentityMember(t)
	known := func(token string) bool { _, ok := m.KnownIdentity(token); return ok }
	m.RememberIdentity("early", device(1))
	m.group(identityCenter, 1)
	if known("early") {
		t.Error("remembered while this hub was the center")
	}
	for name, change := range map[string]func(*PeerIdentity){
		"signed URL":       func(id *PeerIdentity) { id.Signed = &SignedClient{} },
		"no paired device": func(id *PeerIdentity) { id.RegisteredDevice = false },
		"may only answer":  func(id *PeerIdentity) { id.Role = "answer" },
		"no id":            func(id *PeerIdentity) { id.ID = "" },
		"expires":          func(id *PeerIdentity) { id.ExpiresAt = time.Now().Add(time.Hour) },
	} {
		id := device(1)
		change(&id)
		if m.RememberIdentity("odd", id); known("odd") {
			t.Errorf("%s: remembered", name)
		}
	}
	if m.RememberIdentity("", device(1)); known("") {
		t.Error("remembered without a credential")
	}
	m.RememberIdentity("a", device(1))
	if id, ok := m.KnownIdentity("a"); !ok || id != device(1) {
		t.Fatalf("known %+v %v", id, ok)
	}
	m.group(identityCenter, 2)
	if known("a") {
		t.Error("known in another term")
	}
	for i := range 257 {
		m.RememberIdentity(fmt.Sprint("t", i), device(i))
	}
	n := 0
	for i := range 257 {
		if known(fmt.Sprint("t", i)) {
			n++
		}
	}
	if n != 256 || known("t0") || !known("t1") || !known("t256") {
		t.Errorf("%d of 257 known, the first %v, the last %v; want all but the first", n, known("t0"), known("t256"))
	}
}

// A revoked device or credential is forgotten at once and never remembered again, whoever says so.
func TestRevokedIdentitiesStayForgotten(t *testing.T) {
	for name, revoke := range map[string]func(m identityMember){
		"by device":             func(m identityMember) { m.RevokeIdentity("dev_1") },
		"by the center, device": func(m identityMember) { m.revokeIdentities([]db.ExportedToken{{ID: "dev_1"}}) },
		"by the center, hash":   func(m identityMember) { m.revokeIdentities([]db.ExportedToken{{Hash: hashToken("a")}}) },
		"at this hub":           func(m identityMember) { m.revoked("dev_1") },
	} {
		m := newIdentityMember(t)
		m.group(identityCenter, 1)
		m.RememberIdentity("a", device(1))
		m.RememberIdentity("b", device(2))
		m.RevokeIdentity("")
		m.revokeIdentities(nil)
		revoke(m)
		if _, ok := m.KnownIdentity("a"); ok {
			t.Errorf("%s: still known", name)
		}
		m.RememberIdentity("a", device(1))
		if _, ok := m.KnownIdentity("a"); ok {
			t.Errorf("%s: remembered again", name)
		}
		if _, ok := m.KnownIdentity("b"); !ok {
			t.Errorf("%s: another device was forgotten", name)
		}
	}
}

// A revocation is asked for twice, and either check holds without the other: what is revoked is not kept, and an entry
// that is there all the same is not used.
func TestRevocationIsCheckedWhenKeptAndWhenUsed(t *testing.T) {
	for name, gone := range map[string]db.ExportedToken{"device": {ID: "dev_1"}, "credential": {Hash: hashToken("a")}} {
		m := newIdentityMember(t)
		m.group(identityCenter, 1)
		m.revokeIdentities([]db.ExportedToken{gone})
		if m.RememberIdentity("a", device(1)); len(m.identities.known) != 0 {
			t.Errorf("%s: kept after its revocation", name)
		}
		m.identities.known = map[string]knownIdentity{hashToken("a"): {center: identityCenter, term: 1, id: device(1)}}
		if _, ok := m.KnownIdentity("a"); ok {
			t.Errorf("%s: used after its revocation", name)
		}
	}
}

// A revocation wins over the answers still being remembered for the same device.
func TestRevocationWinsOverConcurrentAnswers(t *testing.T) {
	m := newIdentityMember(t)
	m.group(identityCenter, 1)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for range 200 {
				m.RememberIdentity(fmt.Sprint("t", i), device(1))
				m.KnownIdentity(fmt.Sprint("t", i))
			}
		})
	}
	m.RevokeIdentity("dev_1")
	for i := range 8 {
		if _, ok := m.KnownIdentity(fmt.Sprint("t", i)); ok {
			t.Error("known after its revocation")
		}
	}
	wg.Wait()
	for i := range 8 {
		if _, ok := m.KnownIdentity(fmt.Sprint("t", i)); ok {
			t.Error("remembered after its revocation")
		}
	}
}
