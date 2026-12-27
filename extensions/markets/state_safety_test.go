package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit"
)

func noopLog(string, ...any) {}

// A state path that is a symbolic link must not be read through to an outside
// file: readState treats it as unreadable and moves the link itself aside.
func TestReadStateRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.json")
	const body = `["BTC-USDT","ETH-USDT"]`
	if err := os.WriteFile(outside, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "watchlist.json")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}

	got, ok := readState[[]string](link, noopLog)
	if ok {
		t.Fatalf("symlink state was followed and accepted: %v", got)
	}
	if len(got) != 0 {
		t.Fatalf("symlink state decoded to %v", got)
	}
	moved := link + ".corrupt"
	target, err := os.Readlink(moved)
	if err != nil {
		t.Fatalf("symlink was not moved aside: %v", err)
	}
	if target != outside {
		t.Fatalf("moved entry points to %q, want %q", target, outside)
	}
	if b, err := os.ReadFile(outside); err != nil || string(b) != body {
		t.Fatalf("the link target was modified: %q %v", b, err)
	}
}

// A regular state file is read and decoded, and a missing one is the zero value.
func TestReadStateRegularAndMissing(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.json")
	if v, ok := readState[[]string](missing, noopLog); ok || len(v) != 0 {
		t.Fatalf("missing file: ok=%v v=%v", ok, v)
	}

	path := filepath.Join(dir, "alerts.json")
	want := []Alert{{ID: "a1", Ref: "okx:BTC-USDT", Kind: "above", Value: 100,
		Created: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}}
	raw, _ := json.Marshal(want)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	got, ok := readState[[]Alert](path, noopLog)
	if !ok || len(got) != 1 || got[0].ID != "a1" || !got[0].Created.Equal(want[0].Created) {
		t.Fatalf("regular state round trip failed: ok=%v %+v", ok, got)
	}
}

// Files over the byte cap are rejected before being read fully and moved aside.
// The payload is valid JSON, so an implementation without the size cap decodes it.
func TestReadStateRejectsOversize(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "watchlist.json")
	big := `["` + strings.Repeat("A", stateMaxBytes) + `"]`
	if err := os.WriteFile(path, []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := readState[[]string](path, noopLog); ok {
		t.Fatal("oversize state accepted")
	}
	if _, err := os.Stat(path + ".corrupt"); err != nil {
		t.Fatalf("oversize file not moved aside: %v", err)
	}
}

// Strict decoding rejects invalid UTF-8, trailing tokens, duplicate keys (exact
// and Unicode-folded) and unknown fields, while null/empty stay valid.
func TestReadStateStrictJSON(t *testing.T) {
	cases := map[string]string{
		"invalid utf8":     "[{\"id\":\"a\xff\"}]",
		"trailing token":   `[{"id":"a"}] {}`,
		"duplicate key":    `[{"id":"a","id":"b"}]`,
		"folded duplicate": `[{"id":"a","ID":"b"}]`,
		"unknown field":    `[{"id":"a","bogus":1}]`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "alerts.json")
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, ok := readState[[]Alert](path, noopLog); ok {
				t.Fatalf("%s accepted invalid state", name)
			}
			if _, err := os.Stat(path + ".corrupt"); err != nil {
				t.Fatalf("%s: not moved aside: %v", name, err)
			}
		})
	}

	for _, body := range []string{`null`, `[]`, `[{"id":"a"}]`} {
		dir := t.TempDir()
		path := filepath.Join(dir, "alerts.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, ok := readState[[]Alert](path, noopLog); !ok {
			t.Fatalf("valid state rejected: %s", body)
		}
	}
}

// The strict helper itself bounds nesting even for an otherwise valid value.
func TestStrictJSONRejectsDeepNesting(t *testing.T) {
	raw := []byte(strings.Repeat("[", stateMaxDepth+2) + strings.Repeat("]", stateMaxDepth+2))
	var v any
	if err := decodeStateJSON(raw, &v); err == nil {
		t.Fatal("deeply nested JSON accepted")
	}
}

// writeAtomic must not create state inside a data directory that is a symlink,
// and must refuse an oversized payload without leaving a file behind.
func TestWriteAtomicGuardsDirectoryAndSize(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(filepath.Join(link, "watchlist.json"), []byte("[]")); err == nil {
		t.Fatal("write accepted a symlinked data directory")
	}
	if _, err := os.Stat(filepath.Join(real, "watchlist.json")); !os.IsNotExist(err) {
		t.Fatalf("file was written through the symlink: %v", err)
	}

	dir := t.TempDir()
	if err := writeAtomic(filepath.Join(dir, "watchlist.json"), bytes.Repeat([]byte("a"), stateMaxBytes+1)); err == nil {
		t.Fatal("oversize write accepted")
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		t.Fatalf("unexpected file left after rejected write: %s", e.Name())
	}

	if err := writeAtomic(filepath.Join(dir, "watchlist.json"), []byte("[]")); err != nil {
		t.Fatalf("normal write failed: %v", err)
	}
}

// A hand-edited or older watchlist with more than watchMost refs is capped on
// load so the page stays inside the wire item limit; bare symbols still resolve
// to the default source (upgrade compatibility).
func TestWatchlistLoadCapAndLegacyBareSymbol(t *testing.T) {
	fx := newFakeOKX(t)
	dir := t.TempDir()
	var refs []string
	for i := 0; i < 350; i++ {
		refs = append(refs, fmt.Sprintf("C%d-USDT", i))
	}
	raw, _ := json.Marshal(refs)
	if err := os.WriteFile(filepath.Join(dir, "watchlist.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	p := newPlugin(t.Logf)
	p.srcs = sources{newOKX(fx.srv.URL)}
	ip := pluginkit.InitParams{}
	ip.Plugin.DataDir = dir
	if err := p.configure(ip); err != nil {
		t.Fatal(err)
	}
	if got := len(p.watchlist()); got != watchMost {
		t.Fatalf("loaded %d refs, want cap %d", got, watchMost)
	}

	// The rendered page must be acceptable to the hub wire validator.
	v := p.listPage(context.Background(), nil, draw{loc: time.UTC, v3: true}, pageState{}, false)
	checkView(t, v)

	// A legacy bare symbol in a persisted watchlist still means the default source.
	legacy := t.TempDir()
	if err := os.WriteFile(filepath.Join(legacy, "watchlist.json"), []byte(`["BTC"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	q := newPlugin(t.Logf)
	q.srcs = sources{newOKX(fx.srv.URL)}
	ip2 := pluginkit.InitParams{}
	ip2.Plugin.DataDir = legacy
	if err := q.configure(ip2); err != nil {
		t.Fatal(err)
	}
	want := Ref{Source: "okx", Symbol: "BTC-USDT"}
	if got := q.watchlist(); len(got) != 1 || got[0] != want {
		t.Fatalf("legacy bare symbol resolved to %v, want %v", got, want)
	}
}

// Control and bidirectional formatting marks never reach the search view.
func TestSearchStripsControlAndBiDi(t *testing.T) {
	p, _ := newTestPlugin(t, newFakeOKX(t), `{"tz":"UTC"}`)
	q := "bad" + "\u202e" + "\u061c" + "\x00name"
	res := act(t, p, "", "search", map[string]string{"q": q})
	raw, _ := json.Marshal(res.View)
	for _, mark := range []string{"\u202e", "\u061c"} {
		if bytes.Contains(raw, []byte(mark)) {
			t.Fatalf("BiDi mark %q survived in view: %s", mark, raw)
		}
	}
	if bytes.Contains(raw, []byte(`\u0000`)) {
		t.Fatalf("control byte survived in view: %s", raw)
	}
	if !bytes.Contains(raw, []byte("badname")) {
		t.Fatalf("normal text was damaged: %s", raw)
	}

	// A normal CJK query is preserved.
	res2 := act(t, p, "", "search", map[string]string{"q": "茅台"})
	if raw2, _ := json.Marshal(res2.View); !bytes.Contains(raw2, []byte("茅台")) {
		t.Fatalf("CJK query lost: %s", raw2)
	}
}

// Upstream instrument names are sanitized at the parse boundary too.
func TestTencentNameStripsBiDi(t *testing.T) {
	m := &txMarket{t: newTencent(tencentBase), m: mCN}
	f := make([]string, 85)
	f[1] = "evil" + "\u202e" + "name"
	f[3] = "100.5"
	f[4] = "99.0"
	q, ok := m.parseQuote("600519.SH", f)
	if !ok {
		t.Fatal("quote rejected")
	}
	if strings.ContainsAny(q.Name, "\u202e") {
		t.Fatalf("upstream name kept BiDi: %q", q.Name)
	}
	if q.Name != "evilname" {
		t.Fatalf("name = %q, want evilname", q.Name)
	}
}
