package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestRedactURLUserinfoKeepsOriginalByteOffsets(t *testing.T) {
	// A multibyte prefix must not shift offsets computed on a lowercased copy.
	in := "代理 error: Get \"https://alice:supersecret@proxy.example:8080/reader/api/0/x\": dial failed"
	got := redactURLUserinfo(in)
	if strings.Contains(got, "supersecret") || strings.Contains(got, "alice:") {
		t.Fatalf("userinfo leaked: %q", got)
	}
	if !strings.Contains(got, "[redacted]@proxy.example:8080") {
		t.Fatalf("host/authority not preserved: %q", got)
	}
	if redactURLUserinfo("https://host.example/path") != "https://host.example/path" {
		t.Fatal("URL without userinfo was altered")
	}
}

func TestClientRedactMasksPassword(t *testing.T) {
	c := newClient("https://fresh.example/api", "reader", "synthetic-secret-password")
	got := c.redact("connection failed for synthetic-secret-password")
	if strings.Contains(got, "synthetic-secret-password") {
		t.Fatalf("password leaked: %q", got)
	}
}

type trackingTransport struct {
	closed atomic.Bool
}

func (tt *trackingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("unused")
}

func (tt *trackingTransport) CloseIdleConnections() { tt.closed.Store(true) }

func TestInitClosesOldClientIdleConnections(t *testing.T) {
	f := newFakeFreshRSS(t)
	a := newApp()
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:    json.RawMessage(`{"instance_url":"` + f.srv.URL + `"}`),
		Secrets:   map[string]string{"api_username": testUsername, "api_password": testPassword},
		Extension: &wire.ExtensionInfo{DataDir: t.TempDir()},
	}}
	if _, err := a.init(context.Background(), in, nil); err != nil {
		t.Fatal(err)
	}
	tt := &trackingTransport{}
	a.mu.Lock()
	a.client.http.Transport = tt
	a.mu.Unlock()

	// Removing credentials re-initializes to the empty client and must release
	// the previous client's idle connection pool.
	if _, err := a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{
		Extension: &wire.ExtensionInfo{DataDir: t.TempDir()},
	}}, nil); err != nil {
		t.Fatal(err)
	}
	if !tt.closed.Load() {
		t.Fatal("old client idle connections were not closed")
	}
}

// TestSnapshotReadsRaceWithReplacement runs under -race: request handlers read
// dependencies through snapshots while init-style replacement swaps them.
func TestSnapshotReadsRaceWithReplacement(t *testing.T) {
	f := newFakeFreshRSS(t)
	a := newApp()
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:    json.RawMessage(`{"instance_url":"` + f.srv.URL + `"}`),
		Secrets:   map[string]string{"api_username": testUsername, "api_password": testPassword},
		Extension: &wire.ExtensionInfo{DataDir: t.TempDir()},
	}}
	if _, err := a.init(context.Background(), in, nil); err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_, _, store := a.snapshot()
					if store == nil {
						t.Error("nil store snapshot")
						return
					}
					_ = a.api()
					_ = a.status()
					_, _ = a.callTool(context.Background(), "freshrss_subscriptions", nil)
				}
			}
		}()
	}

	for range 200 {
		next := newClient(f.srv.URL, testUsername, testPassword)
		old := a.api()
		a.mu.Lock()
		a.client = next
		a.receipts = newWriteStore("")
		a.mu.Unlock()
		closeIdleConnections(old)
	}
	close(stop)
	wg.Wait()
}
