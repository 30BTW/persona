package devices

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/linkwire"
)

func newLinkRoutingMux(t *testing.T) (*Devices, *settingsStore, http.Handler) {
	t.Helper()
	d := newTestDevices(t)
	st := &settingsStore{vals: map[string][]byte{}}
	d.opts.Store = st
	mux := http.NewServeMux()
	d.linkRoutingRoutes(mux)
	return d, st, mux
}

func serveLink(t *testing.T, h http.Handler, method, path, body, role string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	if role != "" {
		r.Header.Set(assistantwire.RoleHeader, role)
	}
	h.ServeHTTP(rec, r)
	return rec
}

func TestLinkRoutingConfigDefaultAndRevision(t *testing.T) {
	_, st, h := newLinkRoutingMux(t)

	rec := serveLink(t, h, "GET", "/api/v1/link-routing/config", "", "")
	if rec.Code != 200 {
		t.Fatalf("GET default: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"revision":0`) || !strings.Contains(rec.Body.String(), `"default_action":"open_local"`) {
		t.Fatalf("unexpected default body %s", rec.Body.String())
	}

	body := `{"revision":0,"default_action":"ask","rules":[{"id":"r1","action":"open_machine","target_machine_id":"mac","host_pattern":"^example\\.com$","priority":5}]}`
	rec = serveLink(t, h, "PUT", "/api/v1/link-routing/config", body, "")
	if rec.Code != 200 {
		t.Fatalf("PUT: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"revision":1`) {
		t.Fatalf("revision not incremented: %s", rec.Body.String())
	}
	if st.puts != 1 {
		t.Fatalf("expected one settings write, got %d", st.puts)
	}

	// Stale revision is a 409 and does not write.
	rec = serveLink(t, h, "PUT", "/api/v1/link-routing/config", body, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"code":"revision_conflict"`) {
		t.Fatalf("conflict code missing: %s", rec.Body.String())
	}
	if st.puts != 1 {
		t.Fatalf("stale write must not persist, puts=%d", st.puts)
	}
}

func TestLinkRoutingConfigValidation(t *testing.T) {
	_, _, h := newLinkRoutingMux(t)

	cases := []struct {
		name string
		body string
		code string
	}{
		{"bad default action", `{"revision":0,"default_action":"weird","rules":[]}`, "link_routing_invalid"},
		{"bad regex", `{"revision":0,"default_action":"open_local","rules":[{"id":"r","action":"ask","host_pattern":"["}]}`, "link_routing_invalid"},
		{"machine rule without target", `{"revision":0,"default_action":"open_local","rules":[{"id":"r","action":"open_machine"}]}`, "link_routing_invalid"},
		{"session without source", `{"revision":0,"default_action":"open_local","rules":[{"id":"r","action":"ask","session_id":"s1"}]}`, "link_routing_invalid"},
		{"duplicate ids", `{"revision":0,"default_action":"open_local","rules":[{"id":"r","action":"ask"},{"id":"r","action":"ask"}]}`, "link_routing_invalid"},
		{"whitespace in machine id", `{"revision":0,"default_action":"open_local","rules":[{"id":"r","action":"ask","source_machine_id":"m 1"}]}`, "link_routing_invalid"},
		{"whitespace in rule id", `{"revision":0,"default_action":"open_local","rules":[{"id":"r 1","action":"ask"}]}`, "link_routing_invalid"},
	}
	for _, tc := range cases {
		rec := serveLink(t, h, "PUT", "/api/v1/link-routing/config", tc.body, "")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":"`+tc.code+`"`) {
			t.Errorf("%s: %d %s", tc.name, rec.Code, rec.Body.String())
		}
	}

	// 101 rules rejected.
	var b strings.Builder
	b.WriteString(`{"revision":0,"default_action":"open_local","rules":[`)
	for i := 0; i < 101; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"id":"r` + itoaTest(i) + `","action":"ask"}`)
	}
	b.WriteString(`]}`)
	rec := serveLink(t, h, "PUT", "/api/v1/link-routing/config", b.String(), "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("101 rules: %d %s", rec.Code, rec.Body.String())
	}
}

func TestLinkRoutingConfigRejectsReadOnlyRole(t *testing.T) {
	_, _, h := newLinkRoutingMux(t)
	body := `{"revision":0,"default_action":"open_local","rules":[]}`
	rec := serveLink(t, h, "PUT", "/api/v1/link-routing/config", body, "readonly")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("readonly PUT: %d %s", rec.Code, rec.Body.String())
	}
}

func TestLinkRoutingConfigAutoIDsAndOpaqueBrowser(t *testing.T) {
	_, st, h := newLinkRoutingMux(t)
	body := `{"revision":0,"default_action":"open_local","rules":[{"action":"ask","browser_id":"chromium-x","profile_id":"p1"}]}`
	rec := serveLink(t, h, "PUT", "/api/v1/link-routing/config", body, "")
	if rec.Code != 200 {
		t.Fatalf("PUT: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"id":"rule_`) {
		t.Fatalf("server should assign a rule id: %s", rec.Body.String())
	}

	// A path-like browser id is rejected: rules never store local paths.
	bad := `{"revision":1,"default_action":"open_local","rules":[{"id":"r","action":"open_machine","target_machine_id":"m","browser_id":"/Users/x/Chrome"}]} `
	rec = serveLink(t, h, "PUT", "/api/v1/link-routing/config", bad, "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("path browser id: %d %s", rec.Code, rec.Body.String())
	}
	_ = st
}

func TestLinkRoutingConfigHostPatternIsCaseInsensitive(t *testing.T) {
	_, _, h := newLinkRoutingMux(t)
	// The client matcher uses the JS "i" flag; the server must compile the same case-insensitive semantics.
	body := `{"revision":0,"default_action":"open_local","rules":[{"id":"r1","action":"ask","host_pattern":"EXAMPLE\\.COM"}]}`
	rec := serveLink(t, h, "PUT", "/api/v1/link-routing/config", body, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("mixed-case host pattern should compile: %d %s", rec.Code, rec.Body.String())
	}
}

func itoaTest(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}

func TestLinkRoutingPortZeroAndPatternSubset(t *testing.T) {
	base := func() linkwire.LinkRoutingConfigInput {
		return linkwire.LinkRoutingConfigInput{
			Revision:      0,
			DefaultAction: linkwire.LinkRoutingDefaultChoiceAsk,
			Rules:         []linkwire.LinkRoutingRuleInput{},
		}
	}
	// Omitted port decodes to zero and is valid.
	in := base()
	in.Rules = []linkwire.LinkRoutingRuleInput{{Action: linkwire.LinkRoutingRuleKind("ask"), HostPattern: `^example\.com$`}}
	if _, err := validateLinkRoutingInput(in); err != nil {
		t.Fatalf("omitted port should be valid: %v", err)
	}
	// Explicit port 0 is rejected even though the generated int also decodes an omitted port to 0.
	in.Rules[0].Port = 0
	if _, err := validateLinkRoutingInput(in, map[int]bool{0: true}); err == nil {
		t.Fatal("explicit port 0 must be rejected")
	}
	// RE2-only constructs are rejected for JS parity.
	for _, pattern := range []string{`\Aexample`, `example\z`, `(?i)example`, `(?P<host>example)`} {
		in := base()
		in.Rules = []linkwire.LinkRoutingRuleInput{{Action: linkwire.LinkRoutingRuleKind("ask"), HostPattern: pattern}}
		if _, err := validateLinkRoutingInput(in); err == nil {
			t.Fatalf("pattern %q should be rejected", pattern)
		}
	}
	// Common safe constructs are accepted.
	for _, pattern := range []string{`^example\.com$`, `(?:^|\.)example\.com$`, `[a-z0-9-]+\.example\.com`} {
		in := base()
		in.Rules = []linkwire.LinkRoutingRuleInput{{Action: linkwire.LinkRoutingRuleKind("ask"), HostPattern: pattern}}
		if _, err := validateLinkRoutingInput(in); err != nil {
			t.Fatalf("pattern %q should be accepted: %v", pattern, err)
		}
	}
}

func TestLinkRoutingRulesFieldRequired(t *testing.T) {
	_, _, h := newLinkRoutingMux(t)
	base := `{"revision":0,"default_action":"open_local"`
	cases := []struct {
		name string
		body string
		want int
	}{
		{"missing rules", base + `}`, http.StatusBadRequest},
		{"null rules", base + `,"rules":null}`, http.StatusBadRequest},
		{"explicit empty array", base + `,"rules":[]}`, http.StatusOK},
	}
	for _, tc := range cases {
		rec := serveLink(t, h, "PUT", "/api/v1/link-routing/config", tc.body, "")
		if rec.Code != tc.want {
			t.Errorf("%s: want %d, got %d: %s", tc.name, tc.want, rec.Code, rec.Body.String())
		}
	}
}

func TestLinkRoutingUnicodeAndPOSIXClassesRejected(t *testing.T) {
	for _, pattern := range []string{
		`\p{L}`, `\P{L}`, `\pL`, `\PL`,
		`[[:alpha:]]`, `[[:digit:]]`, `[a-z[:^digit:]]`,
	} {
		if err := validateHostPatternSubset(pattern); err == nil {
			t.Fatalf("pattern %q should be rejected", pattern)
		}
	}
}
