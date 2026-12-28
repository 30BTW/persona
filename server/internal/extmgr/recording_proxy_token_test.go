package extmgr

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension/host"
)

type proxySeamsFake struct {
	token string
}

func (proxySeamsFake) Start() func() (func(), bool)   { return nil }
func (proxySeamsFake) Close()                         {}
func (proxySeamsFake) BindRun(string, *host.Spec)     {}
func (proxySeamsFake) SandboxSockets(string) []string { return nil }
func (proxySeamsFake) RevokeRun(string, uint64)       {}
func (p proxySeamsFake) RunCredential(string, uint64) (string, string, bool) {
	return "run", p.token, p.token != ""
}
func (proxySeamsFake) RunBinding(string) (string, string) { return "", "" }
func (proxySeamsFake) ChoiceChanged()                     {}

func TestRecordingProxyInjectsSeamsTokenOnlyWhenTrusted(t *testing.T) {
	hp := &hubExtension{id: recordingExtensionID, seams: proxySeamsFake{token: "run-token"}}
	hp.setProxy(recordingExtensionID)
	var got []string
	hp.proxy.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		got = append(got, r.Header.Get("Authorization"))
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
			Body: io.NopCloser(strings.NewReader("ok")), Request: r}, nil
	})
	serve := func(id string, trusted bool) {
		req := httptest.NewRequest(http.MethodPut, "http://hub/api/v1/extensions/"+id+"/recordings/x", nil)
		req.Header.Set("Authorization", "Bearer caller-secret")
		if trusted {
			req = withTrustedRecordingProxy(req)
		}
		w := httptest.NewRecorder()
		hp.proxy.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
		}
	}
	serve(recordingExtensionID, true)
	serve(recordingExtensionID, false)
	other := &hubExtension{id: "other", seams: proxySeamsFake{token: "run-token"}}
	other.setProxy("other")
	other.proxy.Transport = hp.proxy.Transport
	req := httptest.NewRequest(http.MethodGet, "http://hub/api/v1/extensions/other/page", nil)
	req = withTrustedRecordingProxy(req)
	w := httptest.NewRecorder()
	other.proxy.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("other status = %d", w.Code)
	}
	want := []string{"Bearer run-token", "", ""}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("authorization headers = %q, want %q", got, want)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
