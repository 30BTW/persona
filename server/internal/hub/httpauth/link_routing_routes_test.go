package httpauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/linkwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type fakeLinkMachine struct {
	announced  bool
	callErr    error
	lastMethod string
	lastParams any
	calls      int
}

func (m *fakeLinkMachine) Call(_ context.Context, method string, params any, out any) error {
	m.calls++
	m.lastMethod, m.lastParams = method, params
	if m.callErr != nil {
		return m.callErr
	}
	if r, ok := out.(*linkwire.BrowsersListReply); ok {
		r.Browsers = []linkwire.BrowserInfo{{ID: "chromium-x", Vendor: linkwire.BrowserVendorChromium}}
	}
	if r, ok := out.(*linkwire.OpenURLReply); ok {
		r.Opened = true
	}
	return nil
}

func (m *fakeLinkMachine) Announces(string) bool { return m.announced }

type auditRow struct {
	mid    string
	action string
	detail map[string]any
}

type linkTestDeps struct {
	machine *fakeLinkMachine
	own     bool
	allow   bool
	audits  []auditRow
}

func (d *linkTestDeps) WithMachine(fn func(http.ResponseWriter, *http.Request, LinkMachine)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { fn(w, r, d.machine) }
}
func (d *linkTestDeps) OwnDevice(*http.Request) bool           { return d.own }
func (d *linkTestDeps) OpenAllowed(*http.Request, string) bool { return d.allow }
func (d *linkTestDeps) Audit(_ *http.Request, mid, action string, detail map[string]any) {
	d.audits = append(d.audits, auditRow{mid: mid, action: action, detail: detail})
}
func (d *linkTestDeps) CallErr(w http.ResponseWriter, _ *http.Request, _ error) {
	writeErrCode(w, http.StatusBadGateway, "node_error", errors.New("node failed"))
}

func newLinkMux(t *testing.T, d *linkTestDeps) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	RegisterLinkRoutingRoutes(mux, d)
	return mux
}

func bodyCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("json body %q: %v", rec.Body.String(), err)
	}
	code, _ := body["code"].(string)
	return code
}

func TestBrowsersRequiresOwnDeviceAndCapability(t *testing.T) {
	d := &linkTestDeps{machine: &fakeLinkMachine{announced: true}, own: false, allow: true}
	rec := httptest.NewRecorder()
	newLinkMux(t, d).ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/machines/m1/browsers", nil))
	if rec.Code != http.StatusForbidden || bodyCode(t, rec) != "forbidden" {
		t.Fatalf("own-device gate: %d %s", rec.Code, rec.Body.String())
	}
	if d.machine.calls != 0 {
		t.Fatal("must not call node when forbidden")
	}

	d.own = true
	d.machine.announced = false
	rec = httptest.NewRecorder()
	newLinkMux(t, d).ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/machines/m1/browsers", nil))
	if rec.Code != http.StatusConflict || bodyCode(t, rec) != "node_outdated" {
		t.Fatalf("outdated: %d %s", rec.Code, rec.Body.String())
	}

	d.machine.announced = true
	rec = httptest.NewRecorder()
	newLinkMux(t, d).ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/machines/m1/browsers", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("browsers: %d %s", rec.Code, rec.Body.String())
	}
	if d.machine.calls != 1 || d.machine.lastMethod != nodeproto.MethodBrowsersList {
		t.Fatalf("unexpected call %+v", d.machine.lastMethod)
	}
}

func TestOpenURLValidationAndAudit(t *testing.T) {
	d := &linkTestDeps{machine: &fakeLinkMachine{announced: true}, own: true, allow: true}
	h := newLinkMux(t, d)

	post := func(payload string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/v1/machines/m1/open-url", strings.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, req)
		return rec
	}

	// Invalid scheme: 400 and no node call.
	rec := post(`{"url":"file:///etc/passwd","request_id":"req_12345678"}`)
	if rec.Code != http.StatusBadRequest || bodyCode(t, rec) != nodeproto.CodeLinkURLInvalid {
		t.Fatalf("file scheme: %d %s", rec.Code, rec.Body.String())
	}
	if d.machine.calls != 0 {
		t.Fatal("node must not be called for invalid URL")
	}
	if len(d.audits) != 1 || d.audits[0].action != "open_url_blocked" {
		t.Fatalf("audit: %+v", d.audits)
	}

	// Metadata hard-blocked even with explicit private flag.
	rec = post(`{"url":"http://169.254.169.254/x","request_id":"req_12345678","allow_private_network":true}`)
	if rec.Code != http.StatusForbidden || bodyCode(t, rec) != nodeproto.CodeLinkMetadataBlocked {
		t.Fatalf("metadata: %d %s", rec.Code, rec.Body.String())
	}

	// Private blocked by default.
	rec = post(`{"url":"http://10.0.0.1/","request_id":"req_12345679"}`)
	if rec.Code != http.StatusForbidden || bodyCode(t, rec) != nodeproto.CodeLinkPrivateNetwork {
		t.Fatalf("private: %d %s", rec.Code, rec.Body.String())
	}

	// Public URL succeeds; audit stores host only, never query/fragment.
	rec = post(`{"url":"https://example.com/a?secret=token#frag","request_id":"req_12345680","browser_id":"chromium-x","profile_id":"p1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("open: %d %s", rec.Code, rec.Body.String())
	}
	if d.machine.calls != 1 {
		t.Fatalf("node calls=%d", d.machine.calls)
	}
	in, ok := d.machine.lastParams.(linkwire.OpenURLRequest)
	if !ok || in.URL != "https://example.com/a?secret=token#frag" {
		t.Fatalf("params %#v", d.machine.lastParams)
	}
	last := d.audits[len(d.audits)-1]
	if last.action != "open_url" || last.detail["host"] != "example.com" {
		t.Fatalf("audit row %+v", last)
	}
	for k := range last.detail {
		if strings.Contains(k, "query") || k == "url" || k == "fragment" {
			t.Fatalf("audit leaked URL field %q: %+v", k, last.detail)
		}
	}
}

func TestOpenURLRateLimitAndUnknownBrowser(t *testing.T) {
	d := &linkTestDeps{machine: &fakeLinkMachine{announced: true}, own: true, allow: false}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/v1/machines/m1/open-url",
		strings.NewReader(`{"url":"https://example.com/","request_id":"req_12345681"}`))
	newLinkMux(t, d).ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests || bodyCode(t, rec) != "rate_limited" {
		t.Fatalf("rate limit: %d %s", rec.Code, rec.Body.String())
	}

	d.allow = true
	d.machine.callErr = &rpc.Error{Code: nodeproto.CodeBrowserUnknown, Message: "no such profile"}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("POST", "/api/v1/machines/m1/open-url",
		strings.NewReader(`{"url":"https://example.com/","request_id":"req_12345682"}`))
	newLinkMux(t, d).ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound || bodyCode(t, rec) != nodeproto.CodeBrowserUnknown {
		t.Fatalf("unknown browser mapping: %d %s", rec.Code, rec.Body.String())
	}
}
