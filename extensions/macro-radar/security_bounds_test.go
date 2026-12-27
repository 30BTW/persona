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
		{connectorID + "_upcoming", json.RawMessage(`{"theme":"bad‮"}`)},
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
		Region: "US\x00", Q: "ok‮", Tab: "nope", ChartMode: "evil",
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
