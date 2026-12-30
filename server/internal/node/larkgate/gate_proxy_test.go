package larkgate

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// servingNode is a connection the proxy asks: its policy is the test's, and it confirms the writes of the
// conversations in remote and tainted.
type servingNode struct {
	t               *testing.T
	policy          execpolicy.PolicyStore
	remote, tainted string
}

func (n *servingNode) GatePolicy(context.Context, string) execpolicy.Snapshot {
	return n.policy.Snapshot()
}
func (n *servingNode) Policy() *execpolicy.PolicyStore { return &n.policy }
func (n *servingNode) ObserveTransport()               {}
func (n *servingNode) RemoteSession(s string) bool     { return s != "" && s == n.remote }
func (n *servingNode) TaintConfirms(s string) bool     { return s != "" && s == n.tainted }
func (n *servingNode) Peer() *rpc.Peer                 { return nil }
func (n *servingNode) Logf(f string, a ...any)         { n.t.Logf(f, a...) }
func (n *servingNode) SpendBatch(context.Context, uint64, string, proto.CommandGate, LarkCall) (proto.LarkLetThrough, bool) {
	return proto.LarkLetThrough{}, false
}
func (n *servingNode) ApproveLarkCLI(w http.ResponseWriter, _ *http.Request, session string, space, remote bool) {
	_ = json.NewEncoder(w).Encode(map[string]any{"session": session, "space": space, "remote": remote})
}

// publish makes gate the only one of n's config.
func (n *servingNode) publish(gate proto.CommandGate) {
	n.policy.Publish(n.policy.Snapshot(), proto.AssistantLark{Gates: []proto.CommandGate{gate}}, time.Now())
}

// proxyRig is a proxy serving one connection in front of an example API, which notes what reached it.
type proxyRig struct {
	*Proxy
	t    *testing.T
	node *servingNode
	mu   sync.Mutex
	seen []string // METHOD PATH ACCOUNT AUTH BODY
}

func newProxyRig(t *testing.T, rules ...proto.LarkRule) *proxyRig {
	t.Helper()
	r := &proxyRig{t: t, node: &servingNode{t: t}}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.seen = append(r.seen, strings.Join([]string{req.Method, req.URL.Path, req.Header.Get("X-Example-Account"), req.Header.Get("Authorization"), string(body)}, " "))
		r.mu.Unlock()
	}))
	t.Cleanup(api.Close)
	gate := proxiedGate(api.URL, rules...)
	gate.PathPrefix = "/agent/v1"
	r.node.publish(gate)
	r.Proxy = new(Gates).Use()
	t.Cleanup(r.Close)
	r.Serve(r.node)
	return r
}

func (r *proxyRig) reached() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.seen)
}

// confirm is what larkCheck does once the phone said yes to c in session.
func (r *proxyRig) confirm(session string, c LarkCall) {
	r.Issue(r.node.policy.Snapshot(), session, []LarkCall{c}, proto.LarkLetThrough{Kind: proto.LarkThroughCard}, time.Now())
}

func (r *proxyRig) post(url, account, body string) int {
	r.t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if account != "" {
		req.Header.Set("X-Example-Account", account)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	_ = res.Body.Close()
	return res.StatusCode
}

func (r *proxyRig) lease(session string, space, remote bool) string {
	r.t.Helper()
	base, err := r.OpenSession("ex", session, space, remote)
	if err != nil {
		r.t.Fatal(err)
	}
	return base
}

func note(body string) LarkCall { return LarkCall{Method: "POST", Path: "/notes", Body: body} }

// The whole life of an address: a conversation gets it, a write needs a confirmation, a confirmation sends one, and the
// address goes with the conversation.
func TestProxyAddressSendsOneConfirmedCallAndGoesWithItsConversation(t *testing.T) {
	r := newProxyRig(t)
	base := r.lease("conv", false, false)
	url := base + "/agent/v1/notes"
	if code := r.post(url, "", `{"text":"hi"}`); code != http.StatusForbidden || len(r.reached()) != 0 {
		t.Fatalf("a write nobody confirmed: %d, reached %q", code, r.reached())
	}
	r.confirm("conv", note(`{"text":"hi"}`))
	if code := r.post(url, "", `{"text":"hi"}`); code != http.StatusOK {
		t.Fatalf("the confirmed write: %d", code)
	}
	if code := r.post(url, "", `{"text":"hi"}`); code != http.StatusForbidden {
		t.Fatalf("the same confirmation used twice: %d", code)
	}
	if got := r.reached(); !slices.Equal(got, []string{`POST /agent/v1/notes  Bearer test-token {"text":"hi"}`}) {
		t.Fatalf("the API got %q", got)
	}
	r.ReleaseSession("conv")
	if code := r.post(url, "", `{"text":"hi"}`); code != http.StatusNotFound {
		t.Fatalf("the address of a conversation that ended: %d", code)
	}
	r.Proxy.mu.Lock()
	defer r.Proxy.mu.Unlock()
	if len(r.keys) != 0 || len(r.sessionLeases) != 0 {
		t.Fatalf("held after the end: %d addresses, %d leases", len(r.keys), len(r.sessionLeases))
	}
}

func TestProxyRefusesABodyOtherThanTheConfirmedOne(t *testing.T) {
	r := newProxyRig(t)
	url := r.lease("conv", false, false) + "/agent/v1/notes"
	r.confirm("conv", note(`{"text":"hi"}`))
	for _, body := range []string{`{"text":"bye"}`, `{"text":"hi","to":"all"}`, `{"text":"hi","text":"bye"}`} {
		if code := r.post(url, "", body); code != http.StatusForbidden {
			t.Errorf("%s with a confirmation of another body: %d", body, code)
		}
	}
	if len(r.reached()) != 0 || len(r.Pending()) != 1 {
		t.Fatalf("reached %q, %d confirmations left", r.reached(), len(r.Pending()))
	}
}

// switchingBody is a request body that changes the request's account while it is read.
type switchingBody struct {
	io.Reader
	header http.Header
	to     string
}

func (b switchingBody) Read(p []byte) (int, error) {
	b.header.Set("X-Example-Account", b.to)
	return b.Reader.Read(p)
}
func (switchingBody) Close() error { return nil }

// A request acts as the account it came in with. That is settled before its body is read, and a confirmation for one
// account sends nothing as another.
func TestProxyDecidesTheAccountAsTheRequestComesIn(t *testing.T) {
	r := newProxyRig(t)
	base := r.lease("conv", false, false)
	c := note(`{"text":"hi"}`)
	c.Account = "3"
	r.confirm("conv", c)
	if code := r.post(base+"/agent/v1/notes", "2", c.Body); code != http.StatusForbidden {
		t.Fatalf("account 2 with account 3's confirmation: %d", code)
	}
	req := httptest.NewRequest(http.MethodPost, base+"/agent/v1/notes", nil)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Example-Account", "2")
	req.Body, req.ContentLength = switchingBody{strings.NewReader(c.Body), req.Header, "3"}, int64(len(c.Body))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden || len(r.reached()) != 0 {
		t.Fatalf("an account named only after the request came in: %d, reached %q", w.Code, r.reached())
	}
	if code := r.post(base+"/agent/v1/notes", "3", c.Body); code != http.StatusOK {
		t.Fatalf("account 3 with its own confirmation: %d", code)
	}
}

// A conversation in a space, on a remote runtime or reached by external content confirms each write, whatever a rule
// allows; the first two stay so for every address it gets later.
func TestProxyRuleDoesNotStandInForThePhone(t *testing.T) {
	allow := proto.LarkRule{Method: "POST", Path: "/notes", Action: "allow"}
	for _, tc := range []struct {
		name string
		mark func(r *proxyRig) string // the address to write at
		want int
	}{
		{"ordinary", func(r *proxyRig) string { return r.lease("conv", false, false) }, http.StatusOK},
		{"space", func(r *proxyRig) string { return r.lease("conv", true, false) }, http.StatusForbidden},
		{"remote", func(r *proxyRig) string { return r.lease("conv", false, true) }, http.StatusForbidden},
		{"space once", func(r *proxyRig) string { r.lease("conv", true, false); return r.lease("conv", false, false) }, http.StatusForbidden},
		{"remote once", func(r *proxyRig) string { r.lease("conv", false, true); return r.lease("conv", false, false) }, http.StatusForbidden},
		{"space marked, then ended", func(r *proxyRig) string {
			r.MarkSpace("conv")
			r.lease("conv", false, false)
			r.ReleaseSession("conv")
			return r.lease("conv", false, false)
		}, http.StatusForbidden},
		{"remote marked, then ended", func(r *proxyRig) string {
			r.MarkRemote("conv")
			r.lease("conv", false, false)
			r.ReleaseSession("conv")
			return r.lease("conv", false, false)
		}, http.StatusForbidden},
		{"named remote later", func(r *proxyRig) string {
			base, _, err := r.OpenIn("ex", "", false, false)
			if err != nil {
				r.t.Fatal(err)
			}
			r.NameAddr(base, "conv", true)
			r.NameAddr(base, "conv", false)
			return base
		}, http.StatusForbidden},
		{"runs remotely", func(r *proxyRig) string { r.node.remote = "conv"; return r.lease("conv", false, false) }, http.StatusForbidden},
		{"external content", func(r *proxyRig) string { r.node.tainted = "conv"; return r.lease("conv", false, false) }, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newProxyRig(t, allow)
			url := tc.mark(r) + "/agent/v1/notes"
			if code := r.post(url, "", `{}`); code != tc.want {
				t.Fatalf("a write a rule allows: %d, want %d", code, tc.want)
			}
			if tc.want == http.StatusOK {
				return
			}
			r.confirm("other", note(`{}`))
			if code := r.post(url, "", `{}`); code != http.StatusForbidden {
				t.Fatalf("with another conversation's confirmation: %d", code)
			}
			r.confirm("conv", note(`{}`))
			if code := r.post(url, "", `{}`); code != http.StatusOK {
				t.Fatalf("with its own: %d", code)
			}
		})
	}
}

// After a hand-over the next connection answers for the addresses the last one gave out, and the last one can neither
// take them back nor leave them without a connection.
func TestProxyGoesByTheConnectionServingNow(t *testing.T) {
	r := newProxyRig(t)
	url := r.lease("conv", false, false) + "/agent/v1/notes"
	first := r.Serve(r.node)
	next := &servingNode{t: t}
	gate := r.node.policy.Snapshot().Config().Gates[0]
	gate.Env["EXAMPLE_TOKEN"] = "next-token"
	next.publish(gate)
	last := r.Serve(next)
	if first() || r.Serving() != Endpoint(next) {
		t.Fatal("the replaced connection ended the one after it")
	}
	r.Issue(next.policy.Snapshot(), "conv", []LarkCall{note(`{}`)}, proto.LarkLetThrough{Kind: proto.LarkThroughCard}, time.Now())
	if code := r.post(url, "", `{}`); code != http.StatusOK || !strings.Contains(r.reached()[0], "Bearer next-token") {
		t.Fatalf("through the next connection: %d, reached %q", code, r.reached())
	}
	if !last() || r.post(url, "", `{}`) != http.StatusNotFound {
		t.Fatal("an address works with no connection serving")
	}
}

// takingOver is a request body during which another connection takes over.
type takingOver struct {
	io.Reader
	take func()
}

func (b takingOver) Read(p []byte) (int, error) { b.take(); return b.Reader.Read(p) }
func (takingOver) Close() error                 { return nil }

func TestProxyRefusesARequestItsConnectionOrAddressDidNotOutlive(t *testing.T) {
	for name, lose := range map[string]func(r *proxyRig){
		"connection": func(r *proxyRig) { r.Serve(&servingNode{t: r.t}) },
		"address":    func(r *proxyRig) { r.ReleaseSession("conv") },
		"mark":       func(r *proxyRig) { r.lease("conv", true, false) },
		"policy":     func(r *proxyRig) { r.node.policy.Invalidate() },
	} {
		t.Run(name, func(t *testing.T) {
			r := newProxyRig(t)
			base := r.lease("conv", false, false)
			r.confirm("conv", note(`{}`))
			req := httptest.NewRequest(http.MethodPost, base+"/agent/v1/notes", nil)
			req.Header.Set("Content-Type", "application/json")
			req.Body, req.ContentLength = takingOver{strings.NewReader(`{}`), sync.OnceFunc(func() { lose(r) })}, 2
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != http.StatusServiceUnavailable || len(r.reached()) != 0 {
				t.Fatalf("%d, reached %q", w.Code, r.reached())
			}
		})
	}
}

// Asking about a conversation makes no proxy, and none knows nothing.
func TestGatesAreMadeOnlyByUse(t *testing.T) {
	var g Gates
	p := g.Existing()
	if p != nil || p.SpaceSession("conv") || p.RemoteSession("conv") || p.AsksLarkCLI("conv") || p.Sources().Existing() != nil {
		t.Fatal("a proxy nobody used knows something")
	}
	p.ReleaseSession("conv")
	p.ReleaseSessions([]string{"conv", "other"})
	if g.Existing() != nil {
		t.Fatal("a question made the proxy")
	}
	if made := g.Use(); made == nil || g.Existing() != made || g.Use() != made {
		t.Fatal("more than one proxy")
	}
}

// lark-cli's shim asks at an address of its own conversation, which the connection answers with the address's marks.
func TestProxyHandsTheShimItsAddressesConversation(t *testing.T) {
	r := newProxyRig(t)
	base, err := r.OpenSession("lark-cli", "conv", true, false)
	if err != nil {
		t.Fatal(err)
	}
	if !r.AsksLarkCLI("conv") || r.AsksLarkCLI("other") || r.AsksLarkCLI("") {
		t.Fatal("which conversation has a shim")
	}
	for path, want := range map[string]int{"": http.StatusOK, "/more": http.StatusBadRequest} {
		if code := r.post(base+path, "", `{}`); code != want {
			t.Errorf("POST %q: %d, want %d", path, code, want)
		}
	}
	res, err := http.Post(base, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if got, _ := io.ReadAll(res.Body); string(got) != `{"remote":false,"session":"conv","space":true}`+"\n" {
		t.Fatalf("the connection was asked for %s", got)
	}
	r.ReleaseSession("conv")
	if r.AsksLarkCLI("conv") {
		t.Fatal("a conversation that ended still has a shim")
	}
}

// The user's "always" covers one route of one conversation, until it is taken back.
func TestAlwaysCoversOneRouteOfOneConversation(t *testing.T) {
	var a Always
	a.Forget("conv")
	a.Remember("conv", "POST /messages")
	a.Remember("other", "POST /messages")
	if !a.Covers("conv", "POST /messages") || a.Covers("conv", "POST /notes") || a.Covers("", "POST /messages") {
		t.Fatal("covers a route the user did not allow there")
	}
	a.Forget("conv")
	if a.Covers("conv", "POST /messages") || !a.Covers("other", "POST /messages") {
		t.Fatal("taking one conversation's back")
	}
}
