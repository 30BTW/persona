package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func hardeningLoc() *time.Location {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	return loc
}

func hardeningApp(t *testing.T) *app {
	t.Helper()
	a := newTestApp(t)
	if err := a.setup(t.TempDir(), hardeningLoc(), defaultConfig(), nil); err != nil {
		t.Fatalf("setup: %v", err)
	}
	return a
}

// ---------- persistence path and strict loading ----------

func writeDataFile(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, dataFileName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestStoreLoadStrictJSONRejects(t *testing.T) {
	cases := map[string]string{
		"duplicate key":    `{"schema_version":1,"events":[{"id":"a"}],"events":[{"id":"b"}]}`,
		"folded key":       `{"schema_version":1,"events":[{"id":"a"}],"Events":[{"id":"b"}]}`,
		"invalid utf8":     "{\"schema_version\":1,\"events\":[{\"title\":\"\xff\"}]}",
		"null root":        `null`,
		"trailing tokens":  `{"schema_version":1} {"x":1}`,
		"not object":       `[1,2,3]`,
		"nested duplicate": `{"schema_version":1,"events":[{"id":"a","id":"b"}]}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeDataFile(t, dir, body)
			if _, err := openStore(dir, hardeningLoc(), fixedClock); err == nil {
				t.Fatal("expected strict loader to reject payload")
			}
			// The corrupt file must be left untouched.
			got, err := os.ReadFile(filepath.Join(dir, dataFileName))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != body {
				t.Fatalf("corrupt file was modified:\n%s", got)
			}
		})
	}
}

func TestStoreLoadRejectsSymlink(t *testing.T) {
	parent := t.TempDir()
	target := filepath.Join(parent, "outside.json")
	if err := os.WriteFile(target, []byte(`{"schema_version":1,"events":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(parent, "data")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, dataFileName)); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := openStore(dir, hardeningLoc(), fixedClock); err == nil {
		t.Fatal("symlinked data file must be rejected")
	}
}

func TestStoreLoadRejectsSymlinkDirectory(t *testing.T) {
	parent := t.TempDir()
	real := filepath.Join(parent, "real")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(parent, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := ensureRealDir(link); err == nil {
		t.Fatal("symlinked data directory must be rejected")
	}
}

func TestStoreLoadOversizeRejected(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, dataFileName)
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(make([]byte, maxStoreBytes+1)); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if _, err := openStore(dir, hardeningLoc(), fixedClock); err == nil {
		t.Fatal("oversized store must be rejected")
	}
}

func TestStoreWriteFailureRollsBackMemory(t *testing.T) {
	a := hardeningApp(t)
	st := a.getStore()
	fail := errors.New("injected disk failure")
	st.writeFn = func(string, []byte) error { return fail }

	_, err := st.UpsertEvent(CustomEventInput{Title: "rollback-me", Date: "2026-12-20"})
	if !errors.Is(err, fail) {
		t.Fatalf("want injected failure, got %v", err)
	}
	for _, ev := range st.Snapshot().Events {
		if ev.Title == "rollback-me" {
			t.Fatal("failed write must roll memory back to the last durable state")
		}
	}

	// A later successful write persists and memory stays consistent.
	st.writeFn = nil
	if _, err := st.UpsertEvent(CustomEventInput{Title: "durable", Date: "2026-12-21"}); err != nil {
		t.Fatalf("recovery write failed: %v", err)
	}
	reloaded, err := openStore(a.dataDir, hardeningLoc(), fixedClock)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ev := range reloaded.Snapshot().Events {
		if ev.Title == "durable" {
			found = true
		}
	}
	if !found {
		t.Fatal("reloaded store missing durable event")
	}
}

func TestTokenRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(target, []byte("0123456789abcdef0123456789abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "api-token")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := loadOrCreateToken(dir); err == nil {
		t.Fatal("symlinked token file must be rejected")
	}
}

// ---------- HTTP fetch hardening ----------

type trackingBody struct {
	io.ReadCloser
	closed bool
}

func (b *trackingBody) Close() error {
	b.closed = true
	return b.ReadCloser.Close()
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDoGetClosesBodyOnErrorStatus(t *testing.T) {
	body := &trackingBody{ReadCloser: io.NopCloser(bytes.NewBufferString("payload"))}
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusInternalServerError, Body: body}, nil
	})}
	f := newFetcher()
	f.Client = client
	if _, err := f.doGet(context.Background(), "http://example.invalid/"); err == nil {
		t.Fatal("expected HTTP status error")
	}
	if !body.closed {
		t.Fatal("response body must be closed after a non-2xx status")
	}
}

func TestDoGetRejectsOversizeBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, maxFetchBytes+1024))
	}))
	defer srv.Close()
	f := newFetcher()
	f.Client = srv.Client()
	if _, err := f.doGet(context.Background(), srv.URL); err == nil {
		t.Fatal("oversized body must error")
	}
}

func TestUpstreamEmptyAndNullFailClosed(t *testing.T) {
	for _, payload := range []string{"", "   ", "null"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(payload))
		}))
		f := newFetcher()
		f.Client = srv.Client()
		f.FaireconomyURL = srv.URL
		if _, err := f.fetchFaireconomy(context.Background(), defaultConfig(), defaultThemeRules(), hardeningLoc()); err == nil {
			t.Fatalf("payload %q must fail closed", payload)
		}
		srv.Close()
	}

	// WSCN object endpoint rejects null too.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`null`))
	}))
	defer srv.Close()
	f := newFetcher()
	f.Client = srv.Client()
	f.WSCNBaseURL = srv.URL
	if _, err := f.fetchWSCN(context.Background(), 1, 2, defaultConfig(), defaultThemeRules(), hardeningLoc()); err == nil {
		t.Fatal("wscn null payload must fail closed")
	}
}

// ---------- connector argument contracts ----------

func TestConnectorStrictArgsPerTool(t *testing.T) {
	a := hardeningApp(t)
	ctx := context.Background()

	valid := []struct {
		name string
		args json.RawMessage
	}{
		{connectorID + "_upcoming", json.RawMessage(`{"days":30,"watch_only":true}`)},
		{connectorID + "_recent", json.RawMessage(`{"days":7}`)},
		{connectorID + "_status", json.RawMessage(`{}`)},
		{connectorID + "_impact_trend", json.RawMessage(`{"month":"2026-12"}`)},
	}
	for _, tc := range valid {
		if _, err := a.connToolsCall(ctx, wire.ConnectorCallParams{Name: tc.name, Args: tc.args}); err != nil {
			t.Fatalf("valid args for %s rejected: %v", tc.name, err)
		}
	}

	invalid := []struct {
		name string
		args json.RawMessage
	}{
		{connectorID + "_upcoming", json.RawMessage(`{"days":5,"bogus":1}`)},
		{connectorID + "_upcoming", json.RawMessage(`{"Days":5}`)},
		{connectorID + "_upcoming", json.RawMessage(`{"days":"nope"}`)},
		{connectorID + "_upcoming", json.RawMessage(`{"days":5} {"x":1}`)},
		{connectorID + "_upcoming", json.RawMessage(`{"days":5,"days":6}`)},
		{connectorID + "_status", json.RawMessage(`{"extra":1}`)},
		{connectorID + "_detail", json.RawMessage(`{"id":"bad\x00id"}`)},
		{connectorID + "_impact_trend", json.RawMessage(`{"month":"2026-13"}`)},
		{connectorID + "_upcoming", json.RawMessage("{\"theme\":\"bad\u202e\"}")},
	}
	for _, tc := range invalid {
		_, err := a.connToolsCall(ctx, wire.ConnectorCallParams{Name: tc.name, Args: tc.args})
		if err == nil {
			t.Fatalf("invalid args accepted for %s: %s", tc.name, string(tc.args))
		}
		var coded *ext.Error
		if errors.As(err, &coded) && coded.Code != "invalid" {
			t.Fatalf("want invalid code, got %q for %s", coded.Code, tc.name)
		}
	}

	// Empty / null / omitted args stay valid parameterless envelopes.
	for _, args := range []json.RawMessage{nil, []byte(``), []byte(`null`)} {
		if _, err := a.connToolsCall(ctx, wire.ConnectorCallParams{Name: connectorID + "_status", Args: args}); err != nil {
			t.Fatalf("empty envelope rejected: %v", err)
		}
	}

	// Unknown tool is rejected before decoding (and is not confused with known keys).
	if _, err := a.connToolsCall(ctx, wire.ConnectorCallParams{Name: connectorID + "_nope", Args: json.RawMessage(`{}`)}); err == nil {
		t.Fatal("unknown tool must be rejected")
	}
}

func TestConnectorStatusRedactsAndClipsErrors(t *testing.T) {
	a := hardeningApp(t)
	st := a.getStore()
	longErr := "Get \"https://user:pa" + strings.Repeat("ss", 300) + "@127.0.0.1/x\": boom"
	_, _, err := st.MergeSynced(nil, nil, map[string]SourceSync{
		sourceWSCN: {LastError: longErr},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.connToolsCall(context.Background(), wire.ConnectorCallParams{
		Name: connectorID + "_status", Args: json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Text, "pa"+strings.Repeat("ss", 20)) {
		t.Fatal("status tool leaked URL userinfo")
	}
	if !strings.Contains(res.Text, "[REDACTED]") {
		t.Fatal("status tool should mark redacted credentials")
	}
}

// ---------- redaction ----------

func TestRedactSecretsScansOriginalBytes(t *testing.T) {
	token := "tok-abc-123"
	cases := []struct{ in, wantGone string }{
		{"Get https://user:pa@ssword@host/path?x=1", "pa@ssword"},
		{"Authorization: Bearer abc.def.ghi", "abc.def.ghi"},
		{"Proxy-Authorization: Basic dXNlcjpw", "dXNlcjpw"},
		{"token is " + token, token},
	}
	for _, tc := range cases {
		out := redactSecrets(tc.in, token)
		if strings.Contains(out, tc.wantGone) {
			t.Fatalf("redaction leaked %q in %q", tc.wantGone, out)
		}
		if !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("expected marker in %q", out)
		}
	}
	// An '@' inside the path must not be treated as userinfo.
	out := redactSecrets("https://host/path@place?a=1", "")
	if !strings.Contains(out, "path@place") {
		t.Fatalf("path '@' was wrongly stripped: %q", out)
	}
}

func TestStatusErrorIsBoundedTo200Runes(t *testing.T) {
	a := hardeningApp(t)
	a.mu.Lock()
	a.lastSyncErr = strings.Repeat("界", 250)
	a.mu.Unlock()
	status, err := a.connStatus(context.Background(), wire.ConnectorParams{Contribution: connectorID})
	if err != nil {
		t.Fatal(err)
	}
	if len([]rune(status.Error)) > 200 {
		t.Fatalf("status error length %d > 200", len([]rune(status.Error)))
	}
}

// ---------- UI state and rendering safety ----------

func TestNormalizePageStateRejectsBadFields(t *testing.T) {
	bad := pageState{
		Page: "evil", ID: "bad id", Month: "2026-13", SelectedDay: "abc",
		Region: "US\x00", Q: "ok\u202e", Tab: "nope", ChartMode: "evil",
	}
	got := normalizePageState(bad)
	if got.Page != "" || got.ID != "" || got.Month != "" || got.SelectedDay != "" ||
		got.Region != "" || got.Q != "" || got.Tab != "calendar" || got.ChartMode != marketUS10Y {
		t.Fatalf("bad state not fully normalized: %+v", got)
	}
}

func TestRenderSurvivesMalformedStateAndDates(t *testing.T) {
	a := hardeningApp(t)
	// Malformed selected day used to panic at ps.SelectedDay[5:].
	req := &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: uiNavID, Action: "select_day:abc",
		State: ext.EncodeState(pageState{Month: "2026-12"}),
	}}
	if _, err := a.homeAction(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if _, err := a.renderHome(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: uiNavID, State: req.State, UIVersion: 10,
	}}); err != nil {
		t.Fatalf("render after malformed day: %v", err)
	}

	// A stored event with a short Date used to panic on ev.Date[5:].
	dir := a.dataDir
	ev := `{"id":"bad-date","title":"x","source":"wallstreetcn","region":"US","kind":"data",` +
		`"scheduled_at":"2026-12-01T10:00:00+08:00","date":"x","importance":3,"actual":"5"}`
	writeDataFile(t, dir, `{"schema_version":1,"events":[`+ev+`]}`)
	loc := hardeningLoc()
	st, err := openStore(dir, loc, fixedClock)
	if err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	a.store = st
	a.mu.Unlock()
	if _, err := a.renderHome(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: uiNavID,
		State:        ext.EncodeState(pageState{Tab: "releases", Month: "2026-12"}),
		UIVersion:    10,
	}}); err != nil {
		t.Fatalf("render releases with short date: %v", err)
	}
}

func TestInvalidChartRefRejected(t *testing.T) {
	a := hardeningApp(t)
	_, err := a.serveChartImage(context.Background(), &ext.ImageRequest{
		UIImageParams: wire.UIImageParams{Contribution: uiNavID, Ref: "chart_us_10y/../../x", Width: 1280},
	})
	if err == nil {
		t.Fatal("invalid chart ref must be rejected")
	}
}

// ---------- numeric safety ----------

func TestNonFiniteValuesAreRejectedOrClamped(t *testing.T) {
	if v := clampImpact(math.NaN()); v != 0 {
		t.Fatalf("NaN impact = %v", v)
	}
	if v := clampImpact(math.Inf(1)); v > 3 {
		t.Fatalf("Inf impact = %v", v)
	}
	if _, ok := parseSingleNumber("NaN"); ok {
		t.Fatal("NaN number accepted")
	}
	if _, ok := parseSingleNumber("1e999"); ok {
		t.Fatal("overflow number accepted")
	}
	if round2(math.Inf(1)) != 0 {
		t.Fatal("round2(Inf) should be 0")
	}
	if finitePositive(0) || finitePositive(-1) || finitePositive(math.NaN()) || finitePositive(math.Inf(1)) {
		t.Fatal("finitePositive accepted an invalid value")
	}
}

// ---------- recurring rule cap ----------

func TestRecurringRuleCountHardCap(t *testing.T) {
	a := hardeningApp(t)
	st := a.getStore()
	existingRules := len(st.Snapshot().RecurringRules)
	for i := 0; i < maxRecurringRules-existingRules; i++ {
		if _, err := st.UpsertRecurring(RecurringRule{
			ID:    fmt.Sprintf("rule_%02d", i),
			Title: "rule", DayOfMonth: 1, Hour: 9, Minute: 0, Enabled: true,
		}); err != nil {
			t.Fatalf("seed rule %d: %v", i, err)
		}
	}
	_, err := st.UpsertRecurring(RecurringRule{Title: "one too many", DayOfMonth: 2, Enabled: true})
	if err == nil {
		t.Fatal("expected recurring rule cap error")
	}
}

// ---------- local HTTP query validation ----------

func TestHTTPQueryAndMarketValidation(t *testing.T) {
	a := hardeningApp(t)
	h := a.httpHandler()
	get := func(path string) int {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+a.token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := get("/events?region=US%00"); code != http.StatusBadRequest {
		t.Fatalf("nul region code = %d, want 400", code)
	}
	if code := get("/events?q=" + strings.Repeat("x", maxFilterRunes+1)); code != http.StatusBadRequest {
		t.Fatalf("overlong query code = %d, want 400", code)
	}
	if code := get("/impact?month=2026-13"); code != http.StatusBadRequest {
		t.Fatalf("bad month code = %d, want 400", code)
	}
	if code := get("/chart?market=evil"); code != http.StatusBadRequest {
		t.Fatalf("bad market code = %d, want 400", code)
	}
	if code := get("/events?region=US&days=30"); code != http.StatusOK {
		t.Fatalf("valid request code = %d, want 200", code)
	}
}

// ---------- review round 1 regressions ----------

func TestHTTPWriteRejectsEmptyAndNullBody(t *testing.T) {
	// Unit boundary: HTTP write decoding must reject empty/null explicitly;
	// the connector envelope decoder keeps accepting them by design.
	var in CustomEventInput
	if err := decodeStrict([]byte(""), &in); err == nil || !strings.Contains(err.Error(), "不能为空") {
		t.Fatalf("empty body error = %v", err)
	}
	if err := decodeStrict([]byte("   \n\t"), &in); err == nil || !strings.Contains(err.Error(), "不能为空") {
		t.Fatalf("whitespace body error = %v", err)
	}
	if err := decodeStrict([]byte("null"), &in); err == nil || !strings.Contains(err.Error(), "JSON 对象") {
		t.Fatalf("null body error = %v", err)
	}
	var envelope map[string]any
	if err := decodeStrictObject([]byte(""), &envelope); err != nil {
		t.Fatalf("connector envelope empty body must remain allowed: %v", err)
	}
	if err := decodeStrictObject([]byte("null"), &envelope); err != nil {
		t.Fatalf("connector envelope null body must remain allowed: %v", err)
	}
	if err := decodeStrict([]byte(`{"title":"valid","date":"2026-12-20"}`), &in); err != nil {
		t.Fatalf("valid object rejected: %v", err)
	}

	a := hardeningApp(t)
	h := a.httpHandler()
	post := func(body string) (int, string) {
		req := httptest.NewRequest(http.MethodPost, "/events", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+a.token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	for _, body := range []string{"", "   ", "null"} {
		code, resp := post(body)
		if code != http.StatusBadRequest {
			t.Fatalf("body %q code = %d, want 400 (body=%s)", body, code, resp)
		}
		if !strings.Contains(resp, "不能为空") && !strings.Contains(resp, "JSON 对象") {
			t.Fatalf("body %q was rejected by field validation instead of the empty/null guard: %s", body, resp)
		}
	}
	code, resp := post(`{"title":"valid","date":"2026-12-20"}`)
	if code != http.StatusOK {
		t.Fatalf("valid object code = %d, want 200 (body=%s)", code, resp)
	}
}

func TestDoGetHandlesTransportError(t *testing.T) {
	f := newFetcher()
	f.Client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		// A response paired with an error must not be leaked or dereferenced.
		return &http.Response{StatusCode: http.StatusInternalServerError, Body: io.NopCloser(strings.NewReader("x"))}, errors.New("transport boom")
	})}
	if _, err := f.doGet(context.Background(), "http://example.invalid/"); err == nil {
		t.Fatal("expected transport error")
	}
}

func TestDoGetClosesResponseWhenRedirectCheckFails(t *testing.T) {
	// net/http returns the last response together with the CheckRedirect
	// error; doGet must close that response without panicking on an
	// already-closed body.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/target", http.StatusFound)
	}))
	defer srv.Close()
	f := newFetcher()
	f.Client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return errors.New("redirect blocked by test")
	}}
	if _, err := f.doGet(context.Background(), srv.URL+"/start"); err == nil {
		t.Fatal("expected CheckRedirect error")
	}
}

func TestRedactURLInsideParenthesesStopsAtClose(t *testing.T) {
	// No path segment: the closing parenthesis is the only authority
	// terminator, so without it the scanner swallows "):foo@bar" and the last
	// '@' shifts redaction past the password.
	in := "proxy(https://user:secret@host.example):foo@bar"
	out := redactSecrets(in, "")
	if strings.Contains(out, "secret") {
		t.Fatalf("password leaked: %q", out)
	}
	if !strings.Contains(out, "host.example") {
		t.Fatalf("host must survive authority scan: %q", out)
	}
	if !strings.Contains(out, "):foo@bar") {
		t.Fatalf("text after the closing parenthesis must be preserved: %q", out)
	}

	// Bracketed IPv6 authority is scanned through ']' and redacted at '@'.
	in6 := "url=https://user:secret@[::1]:8443/x"
	out6 := redactSecrets(in6, "")
	if strings.Contains(out6, "secret") {
		t.Fatalf("IPv6 password leaked: %q", out6)
	}
	if !strings.Contains(out6, "[::1]:8443/x") {
		t.Fatalf("IPv6 host/path must survive: %q", out6)
	}
}

// TestRedactURLUserInfoPasswordWithParen covers a password containing ')',
// which must not truncate the authority before the real '@' separator.
func TestRedactURLUserInfoPasswordWithParen(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{
			"https://user:sec)ret@host.example/x",
			"https://[REDACTED]@host.example/x",
		},
		{
			"https://user:sec)ret@host.example",
			"https://[REDACTED]@host.example",
		},
		{
			"proxy(https://user:secret@host.example):foo@bar",
			"proxy(https://[REDACTED]@host.example):foo@bar",
		},
		{
			"url=https://user:secret@[::1]:8443/x",
			"url=https://[REDACTED]@[::1]:8443/x",
		},
	}
	for _, tc := range cases {
		if got := redactURLUserInfo(tc.in); got != tc.want {
			t.Errorf("redactURLUserInfo(%q) = %q, want %q", tc.in, got, tc.want)
		}
		for _, leaked := range []string{"sec)ret", "secret"} {
			if strings.Contains(redactSecrets(tc.in, ""), leaked) {
				t.Errorf("credential %q leaked from %q", leaked, tc.in)
			}
		}
	}
}

// TestRedactURLUserInfoAdjacentURLAfterWrapper ensures a second URL glued to
// the closing wrapper bracket is still scanned and redacted, and that passwords
// containing ')' or ']' are not truncated before the real separator.
func TestRedactURLUserInfoAdjacentURLAfterWrapper(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{
			"proxy(https://user:secret@host.example)https://admin:hunter2@second.example/x",
			"proxy(https://[REDACTED]@host.example)https://[REDACTED]@second.example/x",
		},
		{
			"[https://user:secret@host.example]https://admin:hunter2@second.example/x",
			"[https://[REDACTED]@host.example]https://[REDACTED]@second.example/x",
		},
		{
			"https://user:sec)ret@host.example/x",
			"https://[REDACTED]@host.example/x",
		},
		{
			"https://user:sec]ret@host.example/x",
			"https://[REDACTED]@host.example/x",
		},
		{
			"url=https://user:secret@[::1]:8443/x",
			"url=https://[REDACTED]@[::1]:8443/x",
		},
		{
			"proxy(https://user:secret@host.example):foo@bar",
			"proxy(https://[REDACTED]@host.example):foo@bar",
		},
	}
	for _, tc := range cases {
		if got := redactURLUserInfo(tc.in); got != tc.want {
			t.Errorf("redactURLUserInfo(%q) = %q, want %q", tc.in, got, tc.want)
		}
		scrubbed := redactSecrets(tc.in, "")
		for _, leaked := range []string{"secret", "hunter2", "sec)ret", "sec]ret", "admin"} {
			if strings.Contains(scrubbed, leaked) {
				t.Errorf("credential or user %q leaked from %q: %q", leaked, tc.in, scrubbed)
			}
		}
	}
}

func TestUITextLocaleNormalization(t *testing.T) {
	if got := uiText("EN-US", "recurring_limit", 1); !strings.Contains(got, "Showing") {
		t.Fatalf("EN-US should map to English: %q", got)
	}
	if got := uiText("JA-JP", "recurring_limit", 1); !strings.Contains(got, "最初の") {
		t.Fatalf("JA-JP should map to Japanese: %q", got)
	}
	if got := uiText("zh-Hans", "recurring_limit", 1); !strings.Contains(got, "仅展示前") {
		t.Fatalf("zh-Hans should map to Simplified Chinese: %q", got)
	}
	if got := uiText("zh-hans-CN", "recurring_limit", 1); !strings.Contains(got, "仅展示前") {
		t.Fatalf("zh-hans-CN should map to Simplified Chinese: %q", got)
	}
	if got := uiText("", "recurring_limit", 1); !strings.Contains(got, "仅展示前") {
		t.Fatalf("unknown locale should fall back to Simplified Chinese: %q", got)
	}
}

func TestResetRuntimeClearsCredentials(t *testing.T) {
	a := hardeningApp(t)
	tok := a.token
	if !a.authorized("Bearer " + tok) {
		t.Fatal("token should authorize before reset")
	}
	a.resetRuntime()
	if a.token != "" || a.dataDir != "" {
		t.Fatalf("reset must clear token and data dir: token=%q dir=%q", a.token, a.dataDir)
	}
	if a.authorized("Bearer " + tok) {
		t.Fatal("old bearer token must not authorize after reset")
	}
}

func TestLoadTokenRejectsOversizeWithoutOverwrite(t *testing.T) {
	dir := t.TempDir()
	big := strings.Repeat("a", maxTokenBytes+1)
	p := filepath.Join(dir, "api-token")
	if err := os.WriteFile(p, []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadOrCreateToken(dir); err == nil {
		t.Fatal("oversized token file must be rejected")
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != big {
		t.Fatal("oversized or replaced token file must not be silently overwritten")
	}
}

func TestLoadTokenRejectsSwapInLstatOpenGap(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "api-token")
	original := strings.Repeat("a", 64)
	if err := os.WriteFile(p, []byte(original+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "other-token-file")
	if err := os.WriteFile(other, []byte("different-inode"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Simulate the path being replaced between Lstat and Open: the descriptor
	// returned by Open refers to a different file than the one we lstat'ed.
	oldOpener := openTokenFile
	openTokenFile = func(name string) (*os.File, error) {
		if name != p {
			t.Fatalf("unexpected open path %q", name)
		}
		return os.Open(other)
	}
	t.Cleanup(func() { openTokenFile = oldOpener })

	if _, err := loadOrCreateToken(dir); !errors.Is(err, errUnsafeTokenFile) {
		t.Fatalf("swap in the Lstat-to-Open gap must be rejected, got %v", err)
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(got)) != original {
		t.Fatalf("replaced token file must not be regenerated/overwritten: %q", got)
	}
}

// ---------- upstream review follow-ups (store cap, legacy colon ids) ----------

func TestSaveLockedRejectsOversizedPayloadBeforeWrite(t *testing.T) {
	a := hardeningApp(t)
	st := a.getStore()
	before := len(st.Snapshot().Events)
	writes := 0
	st.writeFn = func(path string, data []byte) error {
		writes++
		return nil
	}
	oversized := strings.Repeat("x", int(maxStoreBytes)+1)

	err := st.commitLocked(func() {
		st.data.Events = append(st.data.Events, Event{
			ID: "oversized-event", Title: oversized, Date: "2026-12-20",
		})
	})
	if !errors.Is(err, errStoreTooLarge) {
		t.Fatalf("oversized payload must fail with errStoreTooLarge, got %v", err)
	}
	if writes != 0 {
		t.Fatalf("writer must not run before the size check, got %d calls", writes)
	}
	if got := len(st.Snapshot().Events); got != before {
		t.Fatalf("commitLocked must roll memory back: events %d -> %d", before, got)
	}

	// The previous good file must still load (the failed write never touched it).
	reloaded, err := openStore(a.dataDir, hardeningLoc(), fixedClock)
	if err != nil {
		t.Fatalf("durable store must remain loadable after rejected save: %v", err)
	}
	if got := len(reloaded.Snapshot().Events); got != before {
		t.Fatalf("durable file must keep %d events, got %d", before, got)
	}
}

func TestValidIDAcceptsLegacyColonAndRejectsTraversal(t *testing.T) {
	for _, id := range []string{
		"wscn:123456",
		"legacy:rule:v1",
		"a:b-c_d.e",
		"2026:01:02",
	} {
		if !validID(id) {
			t.Fatalf("legacy colon id %q must be accepted", id)
		}
	}
	for _, id := range []string{
		"", " ", "a/b", `a\b`, "..", "a..b", "../x", `a\..\b`,
		"a b", "a\x00b", "bad\u202e",
	} {
		if validID(id) {
			t.Fatalf("id %q must be rejected", id)
		}
	}
}

// TestLegacyColonIDsRemainOperable covers records written by older builds,
// whose ids contain ':'. They must load, update, archive over HTTP and persist.
func TestLegacyColonIDsRemainOperable(t *testing.T) {
	dir := t.TempDir()
	legacy := `{
  "schema_version": 1,
  "events": [{
    "id": "legacy:wscn:1", "title": "old colon event", "region": "US",
    "kind": "data", "source": "wallstreetcn", "date": "2026-12-20",
    "scheduled_at": "2026-12-20T10:00:00+08:00", "importance": 3
  }],
  "recurring_rules": [{
    "id": "legacy:rule:1", "title": "old colon rule",
    "day_of_month": 1, "hour": 9, "minute": 0, "enabled": true
  }]
}`
	if err := os.WriteFile(filepath.Join(dir, dataFileName), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	a := newTestApp(t)
	if err := a.setup(dir, hardeningLoc(), defaultConfig(), nil); err != nil {
		t.Fatal(err)
	}
	st := a.getStore()

	snap := st.Snapshot()
	found := false
	for _, ev := range snap.Events {
		if ev.ID == "legacy:wscn:1" {
			found = true
		}
	}
	if !found {
		t.Fatal("legacy colon event did not load")
	}
	if _, err := st.MutateEvent("legacy:wscn:1", func(e *Event) { e.Pinned = true }); err != nil {
		t.Fatalf("update colon-id event: %v", err)
	}
	updated, err := st.UpsertRecurring(RecurringRule{
		ID: "legacy:rule:1", Title: "old colon rule updated",
		DayOfMonth: 2, Hour: 10, Minute: 30,
	})
	if err != nil {
		t.Fatalf("update colon-id recurring rule: %v", err)
	}
	if updated.Title != "old colon rule updated" {
		t.Fatalf("rule title not updated: %q", updated.Title)
	}

	// Archive through the real HTTP route, matching macro-radar-api.sh.
	req := httptest.NewRequest(http.MethodPost, "/events/legacy:wscn:1/archive", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+a.token)
	rec := httptest.NewRecorder()
	a.httpHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("archive via HTTP code = %d, body=%s", rec.Code, rec.Body.String())
	}

	reloaded, err := openStore(dir, hardeningLoc(), fixedClock)
	if err != nil {
		t.Fatal(err)
	}
	var event Event
	haveEvent := false
	for _, ev := range reloaded.Snapshot().Events {
		if ev.ID == "legacy:wscn:1" {
			event = ev
			haveEvent = true
		}
	}
	if !haveEvent || !event.Archived || !event.Pinned {
		t.Fatalf("archived/pinned state did not persist: %+v", event)
	}
	ruleFound := false
	for _, r := range reloaded.Snapshot().RecurringRules {
		if r.ID == "legacy:rule:1" && r.Title == "old colon rule updated" {
			ruleFound = true
		}
	}
	if !ruleFound {
		t.Fatal("colon-id recurring rule update did not persist")
	}
}
