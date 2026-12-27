package main

import (
	"context"
	"math/rand"
	"net/url"
	"strings"
	"testing"
)

// TestSignedErrorDoesNotLeakSignature makes a failing signed call whose error
// body echoes the signature and asserts the credential is scrubbed.
func TestSignedErrorDoesNotLeakSignature(t *testing.T) {
	f := newFakeBinance(t)
	a := testApp(t, f, tradeCfg, t.TempDir())
	f.on("POST api.binance.com /api/v3/order", func(q url.Values) (int, any) {
		return 500, map[string]any{"code": -1, "msg": "echo signature=" + q.Get("signature")}
	})
	var st orderStatus
	err := a.client().signed(context.Background(), hostSpot, "POST", orderPath(marketSpot),
		url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"0.1"}, "price": {"96"}}, &st)
	if err == nil {
		t.Fatal("expected an error")
	}
	var sig string
	f.mu.Lock()
	if n := len(f.requests); n > 0 {
		if u, perr := url.ParseQuery(strings.SplitN(f.requests[n-1], "?", 2)[1]); perr == nil {
			sig = u.Get("signature")
		}
	}
	f.mu.Unlock()
	if sig == "" {
		t.Fatal("test did not capture a signature")
	}
	if strings.Contains(err.Error(), sig) {
		t.Fatalf("signature leaked into error: %v", err)
	}
}

func TestRedactionSeeded(t *testing.T) {
	var cleaned int
	for seed := 0; seed < propertySeeds; seed++ {
		rng := rand.New(rand.NewSource(int64(seed + 200)))
		key := "key-" + strings.Repeat("k", 16+rng.Intn(32))
		pw := "p@ss" + strings.Repeat("w", 8+rng.Intn(16))
		sig := strings.Repeat("S", 64+rng.Intn(24))
		messages := []string{
			`Post "https://user:` + pw + `@api.binance.com/x?signature=` + sig + `": boom`,
			"X-MBX-APIKEY: " + key + " denied",
			"Authorization: Bearer " + key + " rejected",
			"Proxy-Authorization: Basic " + pw + " failed",
			"query signature=" + sig + "&symbol=BTCUSDT",
		}
		for _, msg := range messages {
			out := redactSecrets(msg, key, "")
			if strings.Contains(out, key) || strings.Contains(out, pw) || strings.Contains(out, sig) {
				t.Fatalf("seed %d: secret survived redaction:\n%s", seed, out)
			}
			if strings.Contains(out, "://user:") || strings.Contains(out, "user@") {
				t.Fatalf("seed %d: userinfo survived: %s", seed, out)
			}
			cleaned++
		}
	}
	if cleaned == 0 {
		t.Fatal("anti-vacuity: no redaction cases ran")
	}
}
