package main

import (
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

type digestFixtureServer struct {
	srv      *httptest.Server
	mu       sync.Mutex
	requests []string
	bodies   []string
	entries  []fileEntry
	user     string
	pass     string
}

func newDigestFixtureServer(t *testing.T, entries []fileEntry) *digestFixtureServer {
	return newDigestFixtureServerCreds(t, testUsername, testPassword, entries)
}

func newDigestFixtureServerCreds(t *testing.T, user, pass string, entries []fileEntry) *digestFixtureServer {
	t.Helper()
	f := &digestFixtureServer{entries: entries, user: user, pass: pass}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != f.user || p != f.pass {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.requests = append(f.requests, r.Method+" "+r.URL.RequestURI())
		f.bodies = append(f.bodies, string(body))
		entries := append([]fileEntry(nil), f.entries...)
		f.mu.Unlock()
		if r.Method != "SEARCH" || r.URL.Path != "/remote.php/dav/" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		data, _ := xml.Marshal(multistatus{Responses: entries})
		_, _ = w.Write(data)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *digestFixtureServer) app() *app {
	return &app{client: newClient(f.srv.URL, f.user, f.pass), receipts: newWriteStore("")}
}

func (f *digestFixtureServer) recorded() ([]string, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...), append([]string(nil), f.bodies...)
}

func digestItem(rel, displayName, contentType, modified string, id, size int64) fileEntry {
	return fileEntry{
		Href:          "/remote.php/dav/files/" + testUsername + "/" + rel,
		DisplayName:   displayName,
		ContentType:   contentType,
		ContentLength: size,
		LastModified:  modified,
		FileID:        id,
	}
}

func digestHeaderField(t *testing.T, out, name string) string {
	t.Helper()
	line, _, _ := strings.Cut(out, "\n")
	for _, part := range strings.Split(line, " | ") {
		if value, ok := strings.CutPrefix(part, name+": "); ok {
			return value
		}
	}
	t.Fatalf("digest header missing %s: %q", name, line)
	return ""
}

func digestOutputPaths(out string) []string {
	var paths []string
	for _, line := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(line, "- File "); ok {
			path, _, _ := strings.Cut(rest, ": ")
			paths = append(paths, path)
		}
	}
	return paths
}

func TestDigestRejectsMalformedArgumentsBeforeConfigurationAndRequests(t *testing.T) {
	badArgs := []string{
		`{}`,
		`{"query":""}`,
		`{"query":"   "}`,
		`{"query":"\u202e\u200b\u0000"}`,
		`{"query":"` + strings.Repeat("a", 201) + `"}`,
		`{"query":"bad%wildcard"}`,
		`{"query":123}`,
		`{"query":true}`,
		`{"query":["a"]}`,
		`{"query":null}`,
		`{"QUERY":"reading"}`,
		`{"query":"reading","extra":1}`,
		`{"query":"reading","query":"other"}`,
		`{"query":"reading","Query":"other"}`,
		`{"query":"reading","kind":null}`,
		`{"query":"reading","kind":""}`,
		`{"query":"reading","kind":"image"}`,
		`{"query":"reading","kind":"Markdown"}`,
		`{"query":"reading","kind":5}`,
		`{"query":"reading","days":null}`,
		`{"query":"reading","days":0}`,
		`{"query":"reading","days":366}`,
		`{"query":"reading","days":-1}`,
		`{"query":"reading","days":1.5}`,
		`{"query":"reading","days":1e2}`,
		`{"query":"reading","days":"5"}`,
		`{"query":"reading","days":true}`,
		`{"query":"reading","days":999999999999999999999999}`,
		`{"query":"reading","limit":null}`,
		`{"query":"reading","limit":0}`,
		`{"query":"reading","limit":51}`,
		`{"query":"reading","limit":2.5}`,
		`{"query":"reading","limit":2e1}`,
		`{"query":"reading","limit":"20"}`,
		`{"query":"reading","limit":999999999999999999999999}`,
		`{"query":"reading"}{"query":"other"}`,
		`{"query":"reading"} trailing`,
		`[]`,
		`null`,
		`{"query":"\ud800"}`,
		`{"query":"\ud800x"}`,
		`{"query":"\udc00"}`,
		`{"query":"\ud800\u0041"}`,
		`{"query":"a` + "\xff" + `b"}`,
		`{"query":"a","kind":"all","days":1,"limit":1,"days":2}`,
		`{"query":"a","extra":{"x":1}}`,
		`{"\ud800":"a"}`,
		`{"query":"a","\udc00":"b"}`,
	}
	unconfigured := newApp()
	for _, raw := range badArgs {
		if out, err := unconfigured.callTool(t.Context(), "nextcloud_digest", []byte(raw)); err == nil || out != "" {
			t.Errorf("unconfigured accepted %q -> %q", raw[:min(len(raw), 80)], out)
			continue
		} else if strings.Contains(err.Error(), "instance URL") || !strings.Contains(err.Error(), "invalid arguments") {
			t.Errorf("args %q were checked after configuration or rejected without an argument error: %v", raw[:min(len(raw), 80)], err)
		}
	}
	// Valid arguments on an unconfigured extension fail with the configuration error.
	if _, err := unconfigured.callTool(t.Context(), "nextcloud_digest", []byte(`{"query":"reading"}`)); err == nil || !strings.Contains(err.Error(), "instance URL") {
		t.Fatalf("valid args on unconfigured app: %v", err)
	}
	// Invalid arguments never reach a configured server.
	f := newDigestFixtureServer(t, nil)
	a := f.app()
	for _, raw := range badArgs {
		if out, err := a.callTool(t.Context(), "nextcloud_digest", []byte(raw)); err == nil || out != "" {
			t.Errorf("configured accepted %q", raw[:min(len(raw), 80)])
		}
	}
	if reqs, _ := f.recorded(); len(reqs) != 0 {
		t.Fatalf("invalid arguments made %d requests: %v", len(reqs), reqs)
	}
}

func TestDigestAcceptsBoundaryQueryAndCleansControls(t *testing.T) {
	entry := digestItem("Notes/reading.md", "reading.md", "text/markdown", "Tue, 10 Nov 2026 10:00:00 GMT", 42, 45)
	f := newDigestFixtureServer(t, []fileEntry{entry})
	a := f.app()

	query200 := strings.Repeat("字", 200)
	out, err := a.callTool(t.Context(), "nextcloud_digest", []byte(`{"query":"`+query200+`"}`))
	if err != nil || !strings.Contains(out, "matched: 1") {
		t.Fatalf("200-rune query: %v %q", err, out)
	}
	_, bodies := f.recorded()
	if len(bodies) != 1 || !strings.Contains(bodies[0], "%"+query200+"%") {
		t.Fatalf("200-rune query body = %v", bodies)
	}

	// Length is enforced after cleaning: invisible padding or surrounding
	// spaces around 200 visible runes still fit.
	if _, err := a.callTool(t.Context(), "nextcloud_digest", []byte(`{"query":"`+query200+`\u202e"}`)); err != nil {
		t.Fatalf("200 visible runes with a trailing BiDi char: %v", err)
	}
	if _, err := a.callTool(t.Context(), "nextcloud_digest", []byte(`{"query":"  `+query200+`  "}`)); err != nil {
		t.Fatalf("200 visible runes with surrounding spaces: %v", err)
	}
	xmlQuery, _ := json.Marshal(map[string]string{"query": "a & <b> \"c\""})
	if _, err := a.callTool(t.Context(), "nextcloud_digest", xmlQuery); err != nil {
		t.Fatalf("XML-special query: %v", err)
	}
	_, bodies = f.recorded()
	if len(bodies) < 3 || !strings.Contains(bodies[len(bodies)-1], "&amp;") || !strings.Contains(bodies[len(bodies)-1], "&lt;b&gt;") || strings.Contains(bodies[len(bodies)-1], "<b>") {
		t.Fatalf("XML-special query was not escaped: %v", bodies[len(bodies)-1])
	}

	for _, tc := range []struct {
		raw      string
		wantBody string
	}{
		{`{"query":"re\u202eading\u200b"}`, "%reading%"},
		{`{"query":"  notes  "}`, "%notes%"},
		{`{"query":"a\nb"}`, "%a b%"},
		{`{"query":"\ud83d\ude00"}`, "%😀%"},
	} {
		if _, err := a.callTool(t.Context(), "nextcloud_digest", []byte(tc.raw)); err != nil {
			t.Fatalf("valid query %s: %v", tc.raw, err)
		}
		_, bodies := f.recorded()
		last := bodies[len(bodies)-1]
		if !strings.Contains(last, tc.wantBody) {
			t.Fatalf("query %s body missing %q: %s", tc.raw, tc.wantBody, last)
		}
		if strings.ContainsAny(last, "\u202e\u200b") {
			t.Fatalf("query %s leaked control/BiDi into SEARCH body", tc.raw)
		}
	}
	reqs, _ := f.recorded()
	if len(reqs) != 8 {
		t.Fatalf("requests = %v", reqs)
	}
	for _, req := range reqs {
		if !strings.HasPrefix(req, "SEARCH /remote.php/dav/") {
			t.Fatalf("unexpected request %q", req)
		}
	}
}

func TestDigestUsesScopedSearchAndClassifiesKinds(t *testing.T) {
	entries := []fileEntry{
		digestItem("Notes/a.md", "a.md", "text/markdown", "Tue, 10 Nov 2026 10:00:00 GMT", 1, 10),
		digestItem("Notes/b.markdown", "b.markdown", "application/octet-stream", "Tue, 10 Nov 2026 10:00:00 GMT", 2, 10),
		digestItem("Notes/c.MD", "c.MD", "", "Tue, 10 Nov 2026 10:00:00 GMT", 3, 10),
		digestItem("Notes/d.txt", "d.txt", "text/plain", "Tue, 10 Nov 2026 10:00:00 GMT", 4, 10),
		digestItem("Notes/e.json", "e.json", "application/json", "Tue, 10 Nov 2026 10:00:00 GMT", 5, 10),
		digestItem("Notes/f.csv", "f.csv", "text/csv", "Tue, 10 Nov 2026 10:00:00 GMT", 6, 10),
		digestItem("Notes/g.txt", "g.txt", "application/octet-stream", "Tue, 10 Nov 2026 10:00:00 GMT", 7, 10),
		digestItem("Notes/h.png", "h.png", "image/png", "Tue, 10 Nov 2026 10:00:00 GMT", 8, 10),
		digestItem("Notes/i.pdf", "i.pdf", "application/pdf", "Tue, 10 Nov 2026 10:00:00 GMT", 9, 10),
		digestItem("Notes/j.md", "j.md", "image/png", "Tue, 10 Nov 2026 10:00:00 GMT", 10, 10),
		digestItem("Notes/k.md", "k.md", "text/markdown; charset=utf-8", "Tue, 10 Nov 2026 10:00:00 GMT", 11, 10),
		digestItem("Notes/l.md", "evil\n- File /fake\u202e", "text/markdown\nforged", "Tue, 10 Nov 2026 10:00:00 GMT", 12, 10),
		digestItem("Notes/m", "m", "application/octet-stream", "Tue, 10 Nov 2026 10:00:00 GMT", 13, 10),
		digestItem("Notes/n.bin", "n.bin", "", "Tue, 10 Nov 2026 10:00:00 GMT", 14, 10),
	}
	f := newDigestFixtureServer(t, entries)
	a := f.app()
	out, err := a.callTool(t.Context(), "nextcloud_digest", []byte(`{"query":"notes","limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	reqs, bodies := f.recorded()
	if len(reqs) != 1 || reqs[0] != "SEARCH /remote.php/dav/" {
		t.Fatalf("requests = %v", reqs)
	}
	for _, want := range []string{"<d:href>/files/reader</d:href>", "<d:nresults>50</d:nresults>", "%notes%"} {
		if !strings.Contains(bodies[0], want) {
			t.Fatalf("SEARCH body missing %q: %s", want, bodies[0])
		}
	}
	if got := digestHeaderField(t, out, "scanned"); got != "14" {
		t.Fatalf("scanned = %q", got)
	}
	for name, want := range map[string]string{"markdown": "4", "text": "4", "other": "6", "matched": "14", "kind": "all", "limit": "50"} {
		if got := digestHeaderField(t, out, name); got != want {
			t.Fatalf("%s = %q, want %q in %q", name, got, want, out)
		}
	}
	if strings.Contains(out, "\u202e") || strings.Contains(out, "\n- File /fake") {
		t.Fatalf("forged metadata was not sanitized: %q", out)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 1+len(entries) {
		t.Fatalf("lines = %d, want %d: %q", len(lines), 1+len(entries), out)
	}
	for _, tc := range []struct {
		kind string
		want []string
	}{
		{"markdown", []string{"Notes/a.md", "Notes/b.markdown", "Notes/c.MD", "Notes/k.md"}},
		{"text", []string{"Notes/d.txt", "Notes/e.json", "Notes/f.csv", "Notes/g.txt"}},
		{"other", []string{"Notes/h.png", "Notes/i.pdf", "Notes/j.md", "Notes/l.md", "Notes/m", "Notes/n.bin"}},
	} {
		out, err := a.callTool(t.Context(), "nextcloud_digest", []byte(`{"query":"notes","kind":"`+tc.kind+`","limit":50}`))
		if err != nil {
			t.Fatal(err)
		}
		if got := digestHeaderField(t, out, "matched"); got != strconv.Itoa(len(tc.want)) {
			t.Fatalf("%s matched = %q, want %d", tc.kind, got, len(tc.want))
		}
		if got := digestHeaderField(t, out, "scanned"); got != "14" {
			t.Fatalf("%s scanned = %q", tc.kind, got)
		}
		if got := digestHeaderField(t, out, "markdown"); got != "4" {
			t.Fatalf("%s markdown count = %q", tc.kind, got)
		}
		paths := digestOutputPaths(out)
		if strings.Join(paths, ",") != strings.Join(tc.want, ",") {
			t.Fatalf("%s paths = %v, want %v", tc.kind, paths, tc.want)
		}
	}
	if reqs, _ := f.recorded(); len(reqs) != 4 {
		t.Fatalf("kind filters made %d requests, want 4", len(reqs))
	}
	_, allBodies := f.recorded()
	if len(allBodies) != 4 {
		t.Fatalf("bodies = %d", len(allBodies))
	}
	for _, body := range allBodies {
		for _, want := range []string{"<d:href>/files/reader</d:href>", "<d:nresults>50</d:nresults>", "%notes%"} {
			if !strings.Contains(body, want) {
				t.Fatalf("SEARCH body missing %q: %s", want, body)
			}
		}
	}
	for _, req := range reqs {
		if req != "SEARCH /remote.php/dav/" {
			t.Fatalf("unexpected request %q", req)
		}
	}
}

func TestDigestDaysFilterSortingAndDedupe(t *testing.T) {
	const nowText = "2026-12-29T12:00:00Z"
	fixed, err := time.Parse(time.RFC3339, nowText)
	if err != nil {
		t.Fatal(err)
	}
	entries := []fileEntry{
		digestItem("Notes/exact.md", "exact.md", "text/markdown", "Tue, 22 Dec 2026 12:00:00 GMT", 1, 10),
		digestItem("Notes/before.md", "before.md", "text/markdown", "Tue, 22 Dec 2026 11:59:59 GMT", 2, 10),
		digestItem("Notes/after.md", "after.md", "text/markdown", "Tue, 29 Dec 2026 11:59:00 GMT", 3, 10),
		digestItem("Notes/future.md", "future.md", "text/markdown", "Wed, 30 Dec 2026 00:00:00 GMT", 4, 10),
		digestItem("Notes/invalid.txt", "invalid.txt", "text/plain", "not a date", 5, 10),
		digestItem("Notes/missing.txt", "missing.txt", "text/plain", "", 6, 10),
		digestItem("Notes/b.md", "b.md", "text/markdown", "Mon, 21 Dec 2026 12:00:00 GMT", 7, 10),
		digestItem("Notes/a.md", "first-name", "text/markdown", "Mon, 21 Dec 2026 12:00:00 GMT", 8, 10),
		digestItem("Notes/a.md", "second-name", "text/plain", "Thu, 31 Dec 2026 00:00:00 GMT", 9, 10),
	}
	f := newDigestFixtureServer(t, entries)
	a := f.app()
	a.digestClock = func() time.Time { return fixed }

	out, err := a.callTool(t.Context(), "nextcloud_digest", []byte(`{"query":"notes","days":7,"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := digestHeaderField(t, out, "scanned"); got != "8" {
		t.Fatalf("scanned after dedupe = %q, want 8", got)
	}
	if got := digestHeaderField(t, out, "matched"); got != "3" {
		t.Fatalf("days=7 matched = %q, want 3: %q", got, out)
	}
	if got := digestHeaderField(t, out, "days"); got != "7" {
		t.Fatalf("days = %q", got)
	}
	if paths := digestOutputPaths(out); strings.Join(paths, ",") != "Notes/future.md,Notes/after.md,Notes/exact.md" {
		t.Fatalf("days=7 paths = %v", paths)
	}

	out, err = a.callTool(t.Context(), "nextcloud_digest", []byte(`{"query":"notes","days":1,"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := digestHeaderField(t, out, "matched"); got != "2" {
		t.Fatalf("days=1 matched = %q", got)
	}
	if paths := digestOutputPaths(out); strings.Join(paths, ",") != "Notes/future.md,Notes/after.md" {
		t.Fatalf("days=1 paths = %v", paths)
	}

	out, err = a.callTool(t.Context(), "nextcloud_digest", []byte(`{"query":"notes","limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := digestHeaderField(t, out, "days"); got != "any" {
		t.Fatalf("omitted days = %q", got)
	}
	if got := digestHeaderField(t, out, "matched"); got != "8" {
		t.Fatalf("unlimited matched = %q", got)
	}
	wantOrder := []string{
		"Notes/future.md", "Notes/after.md", "Notes/exact.md", "Notes/before.md",
		"Notes/a.md", "Notes/b.md", "Notes/invalid.txt", "Notes/missing.txt",
	}
	if paths := digestOutputPaths(out); strings.Join(paths, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("sorted paths = %v, want %v", paths, wantOrder)
	}
	if strings.Contains(out, "second-name") || !strings.Contains(out, "first-name") {
		t.Fatalf("dedupe kept wrong duplicate entry: %q", out)
	}

	// The review clock is also an injectable UTC clock fallback.
	b := f.app()
	b.reviewClock = func() time.Time { return fixed }
	out, err = b.callTool(t.Context(), "nextcloud_digest", []byte(`{"query":"notes","days":7,"limit":50}`))
	if err != nil || digestHeaderField(t, out, "matched") != "3" {
		t.Fatalf("reviewClock fallback: %v %q", err, out)
	}

	// The injected clock is converted to UTC: clocks in other fixed zones
	// representing the same instant produce identical output.
	var outputs []string
	for _, loc := range []*time.Location{
		time.UTC,
		time.FixedZone("UTC+8", 8*3600),
		time.FixedZone("UTC-8", -8*3600),
		time.FixedZone("UTC+5:45", 5*3600+45*60),
	} {
		a.digestClock = func() time.Time { return fixed.In(loc) }
		out, err := a.callTool(t.Context(), "nextcloud_digest", []byte(`{"query":"notes","days":7,"limit":50}`))
		if err != nil {
			t.Fatal(err)
		}
		outputs = append(outputs, out)
	}
	for i := 1; i < len(outputs); i++ {
		if outputs[i] != outputs[0] || digestHeaderField(t, outputs[i], "matched") != "3" {
			t.Fatalf("injected non-UTC zone changed digest output:\n%s\n%s", outputs[0], outputs[i])
		}
	}
	// The pure report builder also converts any passed clock to UTC.
	entriesForReport := collectDigestEntries(entries, testUsername)
	reportArgs := digestArgs{Query: "notes", Kind: "all", Days: 7, DaysSet: true, Limit: 50}
	baseReport := buildDigestReport(entriesForReport, reportArgs, fixed, testUsername, testPassword)
	for _, loc := range []*time.Location{time.FixedZone("UTC+8", 8*3600), time.FixedZone("UTC-8", -8*3600)} {
		if got := buildDigestReport(entriesForReport, reportArgs, fixed.In(loc), testUsername, testPassword); got != baseReport {
			t.Fatalf("report builder depends on clock location %s", loc)
		}
	}

	// The default clock is UTC and gives the same result for comfortably
	// inside and outside timestamps regardless of the process time zone.
	liveApp := newApp()
	if loc := liveApp.digestTime().Location(); loc != time.UTC {
		t.Fatalf("default digest clock location = %s, want UTC", loc)
	}
	liveNow := time.Now().UTC()
	liveEntries := []fileEntry{
		digestItem("Notes/recent.md", "recent.md", "text/markdown", liveNow.Add(-6*24*time.Hour).Format(http.TimeFormat), 1, 10),
		digestItem("Notes/old.md", "old.md", "text/markdown", liveNow.Add(-8*24*time.Hour).Format(http.TimeFormat), 2, 10),
	}
	lf := newDigestFixtureServer(t, liveEntries)
	la := lf.app()
	liveOut, err := la.callTool(t.Context(), "nextcloud_digest", []byte(`{"query":"notes","days":7}`))
	if err != nil {
		t.Fatal(err)
	}
	if digestHeaderField(t, liveOut, "matched") != "1" || !strings.Contains(liveOut, "Notes/recent.md") {
		t.Fatalf("default UTC clock digest = %q", liveOut)
	}
}

func TestDigestLimitHintsOutputBoundsAndRedaction(t *testing.T) {
	entries := make([]fileEntry, 60)
	for i := range entries {
		entries[i] = digestItem("Notes/f"+strconv.Itoa(i+100)+".md", "f"+strconv.Itoa(i+100)+".md", "text/markdown", "Tue, 10 Nov 2026 10:00:00 GMT", int64(i+1), 10)
	}
	f := newDigestFixtureServer(t, entries)
	a := f.app()

	out, err := a.callTool(t.Context(), "nextcloud_digest", []byte(`{"query":"notes"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := digestHeaderField(t, out, "limit"); got != "20" {
		t.Fatalf("default limit = %q", got)
	}
	if !strings.Contains(out, "Showing first 20 of 60 matched files; raise limit to see more.") {
		t.Fatalf("default limit hint missing: %q", out)
	}
	if got := len(digestOutputPaths(out)); got != 20 {
		t.Fatalf("default shown = %d", got)
	}

	out, err = a.callTool(t.Context(), "nextcloud_digest", []byte(`{"query":"notes","limit":49}`))
	if err != nil || !strings.Contains(out, "raise limit to see more.") || len(digestOutputPaths(out)) != 49 {
		t.Fatalf("limit 49: %v %q", err, out)
	}

	out, err = a.callTool(t.Context(), "nextcloud_digest", []byte(`{"query":"notes","limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := len(digestOutputPaths(out)); got != 50 {
		t.Fatalf("limit 50 shown = %d", got)
	}
	if strings.Contains(out, "raise limit") {
		t.Fatalf("limit 50 suggested raising past the maximum: %q", out)
	}
	if !strings.Contains(out, "Showing first 50 of 60 matched files; narrow query, kind or days to see more.") {
		t.Fatalf("limit 50 hint missing: %q", out)
	}

	fifty := entries[:50]
	f50 := newDigestFixtureServer(t, fifty)
	if out, err := f50.app().callTool(t.Context(), "nextcloud_digest", []byte(`{"query":"notes","limit":50}`)); err != nil || strings.Contains(out, "Showing first") {
		t.Fatalf("exact limit 50 produced hint: %v %q", err, out)
	}
	one := newDigestFixtureServer(t, entries[:1])
	if out, err := one.app().callTool(t.Context(), "nextcloud_digest", []byte(`{"query":"notes","limit":1}`)); err != nil || strings.Contains(out, "Showing first") {
		t.Fatalf("exact limit 1 produced hint: %v %q", err, out)
	}
	empty := newDigestFixtureServer(t, nil)
	if out, err := empty.app().callTool(t.Context(), "nextcloud_digest", []byte(`{"query":"notes"}`)); err != nil ||
		!strings.Contains(out, "No files matched.") || digestHeaderField(t, out, "matched") != "0" || strings.Contains(out, "Showing first") {
		t.Fatalf("empty result: %v %q", err, out)
	}

	// Double output bound: 90000 characters and 90000 bytes.
	longName := strings.Repeat("名", 500)
	big := make([]fileEntry, 50)
	for i := range big {
		longPath := "Notes/" + strconv.Itoa(i) + "-" + strings.Repeat("字", 150) + ".md"
		big[i] = digestItem(longPath, longName, "text/markdown", "Tue, 10 Nov 2026 10:00:00 GMT", int64(i+1), 10)
	}
	fbig := newDigestFixtureServer(t, big)
	out, err = fbig.app().callTool(t.Context(), "nextcloud_digest", []byte(`{"query":"notes","limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > maxDigestOutputBytes || utf8.RuneCountInString(out) > maxDigestOutputRunes || !utf8.ValidString(out) {
		t.Fatalf("output bound exceeded or invalid UTF-8: %d bytes, %d runes", len(out), utf8.RuneCountInString(out))
	}
	if !strings.HasSuffix(out, "…") {
		t.Fatalf("bounded output lacks ellipsis: %q", out[len(out)-20:])
	}

	// The limit hint is preserved even when large rows are clipped.
	bigHint := make([]fileEntry, 50)
	for i := range bigHint {
		longPath := "Notes/" + strconv.Itoa(i) + "-" + strings.Repeat("字", 150) + ".md"
		bigHint[i] = digestItem(longPath, longName, "text/markdown", "Tue, 10 Nov 2026 10:00:00 GMT", int64(i+1), 10)
	}
	fbigHint := newDigestFixtureServer(t, bigHint)
	out, err = fbigHint.app().callTool(t.Context(), "nextcloud_digest", []byte(`{"query":"notes","limit":26}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > maxDigestOutputBytes || utf8.RuneCountInString(out) > maxDigestOutputRunes || !utf8.ValidString(out) {
		t.Fatalf("hinted output bound exceeded: %d bytes, %d runes", len(out), utf8.RuneCountInString(out))
	}
	if !strings.HasSuffix(out, "Showing first 26 of 50 matched files; raise limit to see more.\n") {
		t.Fatalf("truncation hint was clipped away: %q", out[len(out)-120:])
	}

	// Redaction: explicit password variants, Basic Auth, proxy, URL authority
	// and bare auth tokens are hidden after normalization; prose stays intact.
	clearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	password := "p@ss/w d"
	user := "reader"
	queryEscape := url.QueryEscape(password)
	pathEscape := url.PathEscape(password)
	lowerQuery := strings.ReplaceAll(queryEscape, "%2F", "%2f")
	lowerPath := strings.ReplaceAll(pathEscape, "%2F", "%2f")
	redEntries := []fileEntry{
		digestItem("Notes/secret-"+password+".md", "name "+password, "text/markdown", "Tue, 10 Nov 2026 10:00:00 GMT", 1, 10),
		digestItem("Notes/q.md", "enc "+lowerQuery, "text/markdown", "Tue, 10 Nov 2026 10:00:00 GMT", 2, 10),
		digestItem("Notes/p.md", "enc "+lowerPath, "text/markdown", "Tue, 10 Nov 2026 10:00:00 GMT", 3, 10),
		digestItem("Notes/split.md", "sp "+password[:3]+"\u200b"+password[3:], "text/markdown", "Tue, 10 Nov 2026 10:00:00 GMT", 4, 10),
		digestItem("Notes/header.md", "Authorization: Bearer abc123456", "text/markdown", "Tue, 10 Nov 2026 10:00:00 GMT", 5, 10),
		digestItem("Notes/basic.md", "Basic dXNlcjpwYXNz", "text/markdown", "Tue, 10 Nov 2026 10:00:00 GMT", 6, 10),
		digestItem("Notes/url.md", "see https://user:secretpass@example.com/a end", "text/markdown", "Tue, 10 Nov 2026 10:00:00 GMT", 7, 10),
		digestItem("Notes/prose.md", "Basic setup instructions", "text/markdown", "Tue, 10 Nov 2026 10:00:00 GMT", 8, 10),
		digestItem("Notes/proxy.md", "proxyuser proxypass", "text/markdown", "Tue, 10 Nov 2026 10:00:00 GMT", 9, 10),
		digestItem("Notes/clean.md", "clean name", "text/markdown", "Tue, 10 Nov 2026 10:00:00 GMT", 10, 10),
	}
	fred := newDigestFixtureServerCreds(t, user, password, redEntries)
	ared := fred.app()
	rawQuery := `{"query":"find ` + password + `","limit":50}`
	out, err = ared.callTool(t.Context(), "nextcloud_digest", []byte(rawQuery))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{
		password, queryEscape, lowerQuery, pathEscape, lowerPath,
		"abc123456", "dXNlcjpwYXNz", "secretpass", "user:secretpass",
		"proxyuser", "proxypass", "\u200b", "\u202e",
	} {
		if strings.Contains(strings.ToLower(out), strings.ToLower(leak)) {
			t.Fatalf("digest output leaked %q:\n%s", leak, out)
		}
	}
	if !strings.Contains(out, "Basic setup instructions") {
		t.Fatalf("digest redaction changed ordinary prose: %q", out)
	}
	if !strings.Contains(out, "clean name") || !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("digest redaction damaged clean rows or marker: %q", out)
	}
	if len(ared.receipts.entries) != 0 {
		t.Fatalf("digest recorded write receipts: %+v", ared.receipts.entries)
	}
	reqs, _ := fred.recorded()
	for _, req := range reqs {
		if !strings.HasPrefix(req, "SEARCH ") {
			t.Fatalf("digest made a non-SEARCH request %q", req)
		}
	}
}

func TestDigestWorksThroughConnectorAndSubfolderInstall(t *testing.T) {
	a := documentedNextcloudAt(t, subfolderRoot)
	out, err := a.callTool(t.Context(), "nextcloud_digest", []byte(`{"query":"notes","limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := digestHeaderField(t, out, "matched"); got != "2" {
		t.Fatalf("subfolder digest matched = %q: %q", got, out)
	}
	paths := digestOutputPaths(out)
	if strings.Join(paths, ",") != "50% done notes.md,My Notes/读书 notes.md" {
		t.Fatalf("subfolder digest paths = %v", paths)
	}
	if strings.Contains(out, "/remote.php/dav/files/") {
		t.Fatalf("digest exposed full hrefs instead of relative paths: %q", out)
	}
	result, err := a.connector(t.Context(), "tools.call", []byte(`{"name":"nextcloud_digest","args":{"query":"notes","kind":"markdown","limit":5}}`))
	if err != nil {
		t.Fatal(err)
	}
	text := result.(connectorTextResponse).Text
	if !strings.Contains(text, "My Notes/读书 notes.md") || digestHeaderField(t, text, "matched") != "2" {
		t.Fatalf("connector digest result = %q", text)
	}

	// The existing nextcloud_search tool keeps its 100-character contract
	// while the digest accepts up to 200 characters.
	if _, err := a.callTool(t.Context(), "nextcloud_search", []byte(`{"query":"`+strings.Repeat("a", 101)+`"}`)); err == nil {
		t.Fatal("nextcloud_search accepted a 101-character query")
	}
	if _, err := a.callTool(t.Context(), "nextcloud_search", []byte(`{"query":"notes"}`)); err != nil {
		t.Fatalf("nextcloud_search regression: %v", err)
	}
}

func TestDigestOutputClipBoundaries(t *testing.T) {
	ascii := strings.Repeat("a", maxDigestOutputRunes)
	if got := clipOutput(ascii, maxDigestOutputRunes, maxDigestOutputBytes); got != ascii {
		t.Fatalf("exact bound changed: %d", len(got))
	}
	over := strings.Repeat("a", maxDigestOutputRunes+1)
	got := clipOutput(over, maxDigestOutputRunes, maxDigestOutputBytes)
	if len(got) > maxDigestOutputBytes || utf8.RuneCountInString(got) > maxDigestOutputRunes || len(got) < maxDigestOutputBytes-3 || !strings.HasSuffix(got, "…") || !utf8.ValidString(got) {
		t.Fatalf("ascii clip = %d bytes %d runes", len(got), utf8.RuneCountInString(got))
	}
	emoji := strings.Repeat("😀", 30000) // 120000 bytes, 30000 runes
	got = clipOutput(emoji, maxDigestOutputRunes, maxDigestOutputBytes)
	if len(got) > maxDigestOutputBytes || utf8.RuneCountInString(got) > maxDigestOutputRunes || !utf8.ValidString(got) || !strings.HasSuffix(got, "…") {
		t.Fatalf("emoji clip = %d bytes %d runes", len(got), utf8.RuneCountInString(got))
	}
	if len(got) < maxDigestOutputBytes-3 {
		t.Fatalf("emoji clip wasted too many bytes: %d", len(got))
	}
}
