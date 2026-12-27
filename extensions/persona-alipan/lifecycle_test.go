package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func initParams(dir, config string) *ext.Init {
	return &ext.Init{InitializeParams: wire.InitializeParams{
		Config:    []byte(config),
		Secrets:   map[string]string{},
		Extension: &wire.ExtensionInfo{DataDir: dir},
	}}
}

func TestInitConfigErrorClearsOldRuntime(t *testing.T) {
	dir := t.TempDir()
	a := newApp()
	if _, err := a.init(context.Background(), initParams(dir, `{}`), nil); err != nil {
		t.Fatal(err)
	}
	first := a.snapshot()
	if first.web == nil || first.open == nil || first.audit == nil || first.login == nil {
		t.Fatalf("successful init did not install collaborators: %+v", first)
	}
	gen1 := first.gen

	bad := initParams(dir, `{not-json`)
	if _, err := a.init(context.Background(), bad, nil); err == nil {
		t.Fatal("malformed config accepted")
	}
	after := a.snapshot()
	if after.web != nil || after.open != nil || after.audit != nil || after.login != nil ||
		after.openLogin != nil || after.dataDir != "" {
		t.Fatalf("config failure left old runtime reachable: %+v", after)
	}
	if after.gen <= gen1 {
		t.Fatalf("generation %d did not advance past %d", after.gen, gen1)
	}
	d := a.doctor(context.Background())
	if d["open_platform_configured"] != false {
		t.Fatalf("open platform still configured after failure: %v", d)
	}
}

type idleCountingTransport struct {
	base   http.RoundTripper
	closes atomic.Int32
}

func (t *idleCountingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.base.RoundTrip(req)
}

func (t *idleCountingTransport) CloseIdleConnections() {
	t.closes.Add(1)
	if c, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

func TestInitClosesOldIdleConnectionsOutsideLock(t *testing.T) {
	dir := t.TempDir()
	a := newApp()
	if _, err := a.init(context.Background(), initParams(dir, `{}`), nil); err != nil {
		t.Fatal(err)
	}
	rt := a.snapshot()
	transport := &idleCountingTransport{base: http.DefaultTransport}
	rt.web.http.Transport = transport
	rt.open.http.Transport = transport

	if _, err := a.init(context.Background(), initParams(dir, `{}`), nil); err != nil {
		t.Fatal(err)
	}
	if got := transport.closes.Load(); got < 1 {
		t.Fatalf("old client idle connections closed=%d want >=1", got)
	}
}

type fakeOfficialClient struct {
	status string
	tok    *officialToken
	err    error
	calls  atomic.Int32
}

func (f *fakeOfficialClient) Generate(context.Context) (*officialQR, error) {
	return &officialQR{T: "t", CK: "ck", CodeContent: "https://example.invalid/qr"}, nil
}

func (f *fakeOfficialClient) Query(context.Context, string, string) (string, *officialToken, error) {
	f.calls.Add(1)
	return f.status, f.tok, f.err
}

func TestStaleSessionGenerationDoesNotSaveToken(t *testing.T) {
	dir := t.TempDir()
	var epoch atomic.Uint64
	epoch.Store(1)
	tokenPath := filepath.Join(dir, "official-token.json")

	// Generation 1 session whose epoch was superseded before polling.
	stale := &officialLoginSession{
		client: &fakeOfficialClient{
			status: "CONFIRMED",
			tok:    &officialToken{AccessToken: "old-at", RefreshToken: "old-rt"},
		},
		dataDir:   dir,
		now:       time.Now,
		epoch:     &epoch,
		gen:       1,
		status:    loginWaiting,
		qr:        &officialQR{T: "t", CK: "ck"},
		tokenPath: tokenPath,
	}
	epoch.Store(2)
	out, err := stale.poll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if out["status"] != loginFailed {
		t.Fatalf("stale session status=%v want failed", out["status"])
	}
	if _, err := os.Stat(tokenPath); !os.IsNotExist(err) {
		t.Fatalf("stale generation wrote token file (err=%v)", err)
	}

	// A current-generation session still saves normally.
	epoch.Store(2)
	current := &officialLoginSession{
		client: &fakeOfficialClient{
			status: "CONFIRMED",
			tok:    &officialToken{AccessToken: "new-at", RefreshToken: "new-rt"},
		},
		dataDir:   dir,
		now:       time.Now,
		epoch:     &epoch,
		gen:       2,
		status:    loginWaiting,
		qr:        &officialQR{T: "t", CK: "ck"},
		tokenPath: tokenPath,
	}
	if _, err := current.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	rec, err := (&tokenStore{path: tokenPath}).loadWeb()
	if err != nil || rec.AccessToken != "new-at" {
		t.Fatalf("current generation token not saved: rec=%+v err=%v", rec, err)
	}
}

func TestRefreshPreservesCanceledChain(t *testing.T) {
	dir := t.TempDir()
	store := &tokenStore{path: filepath.Join(dir, "t.json")}
	old := &webTokenRecord{
		AccessToken: "at-old", RefreshToken: "rt-old",
		ExpireAt: time.Now().Add(-time.Hour),
	}
	if err := store.saveWeb(old); err != nil {
		t.Fatal(err)
	}
	c := newWebClient(store)
	c.refreshURL = "https://example.invalid/token/refresh"
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.refresh(ctx, old)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("refresh error=%v does not wrap context.Canceled", err)
	}
}

func TestInitStrictConfigAndHubClearedOnFailure(t *testing.T) {
	dir := t.TempDir()
	good := initParams(dir, `{"require_confirmation":true}`)
	hub := &ext.Hub{}

	badConfigs := map[string]string{
		"duplicate":       `{"require_confirmation":true,"require_confirmation":false}`,
		"folded spelling": `{"Require_Confirmation":true}`,
		"trailing token":  `{"require_confirmation":true} {}`,
		"invalid utf8":    "{\"require_confirmation\":true,\"x\":\"a\xff\"}",
		"oversized":       `{"future":"` + stringsRepeat("a", maxRPCParamsBytes+1) + `"}`,
	}
	for name, cfg := range badConfigs {
		a := newApp()
		if _, err := a.init(context.Background(), good, hub); err != nil {
			t.Fatalf("%s: setup init failed: %v", name, err)
		}
		bad := initParams(dir, cfg)
		if _, err := a.init(context.Background(), bad, hub); err == nil {
			t.Fatalf("%s: strict config accepted", name)
		}
		if a.hub != nil {
			t.Fatalf("%s: old hub survived config failure", name)
		}
		if a.snapshot().web != nil {
			t.Fatalf("%s: old client survived config failure", name)
		}
	}

	// Empty, null and additive configs are accepted with defaults.
	for _, cfg := range []string{"", "null", `{"future_host":"x"}`} {
		a := newApp()
		if _, err := a.init(context.Background(), initParams(dir, cfg), hub); err != nil {
			t.Fatalf("config %q rejected: %v", cfg, err)
		}
		if a.hub != hub {
			t.Fatalf("hub not installed for config %q", cfg)
		}
	}
}

func stringsRepeat(s string, n int) string {
	out := make([]byte, n)
	for i := range out {
		out[i] = s[0]
	}
	return string(out)
}
