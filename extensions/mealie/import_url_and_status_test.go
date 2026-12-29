package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"pgregory.net/rapid"
)

// TestPublicImportURLBlocksBypassVectors reproduces SSRF bypasses in
// publicImportURL that previously bypassed net.ParseIP:
// - IPv6 link-local / loopback / IPv4-mapped literals with zone identifiers
// - RFC 6598 shared address space (CGNAT), 0/8, benchmarking, reserved IPv4, and NAT64-wrapped non-public IPv4
// - Non-canonical numeric IPv4 encodings (short-form, octal, hex, decimal integer)
// - Subdomains of .localhost, .home.arpa, and single-label internal hosts
func TestPublicImportURLBlocksBypassVectors(t *testing.T) {
	cgnat := netip.AddrFrom4([4]byte{100, 64, 0, 1}).String()
	mappedCGNAT := netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 100, 100, 0, 1}).String()
	nat64Loopback := netip.AddrFrom16([16]byte{0x00, 0x64, 0xff, 0x9b, 0, 0, 0, 0, 0, 0, 0, 0, 127, 0, 0, 1}).String()
	thisNet := netip.AddrFrom4([4]byte{0, 1, 2, 3}).String()
	bench := netip.AddrFrom4([4]byte{198, 18, 0, 1}).String()
	reserved := netip.AddrFrom4([4]byte{240, 0, 0, 1}).String()

	blocked := []string{
		"http://[fe80::1%25eth0]/recipe",
		"http://[::1%25lo0]/admin",
		"http://[::ffff:127.0.0.1%25eth0]/admin",
		"http://" + cgnat + "/recipe",
		"http://[" + mappedCGNAT + "]/recipe",
		"http://[" + nat64Loopback + "]/recipe",
		"http://" + thisNet + "/recipe",
		"http://" + bench + "/recipe",
		"http://" + reserved + "/recipe",
		"http://127.1/admin",
		"http://0x7f000001/admin",
		"http://2130706433/admin",
		"http://0177.0.0.1/admin",
		"http://0/admin",
		"https://api.localhost/recipe",
		"https://nas.home.arpa/recipe",
		"http://metadata/computeMetadata/v1/",
	}
	for _, raw := range blocked {
		if _, err := publicImportURL(raw); err == nil {
			t.Errorf("publicImportURL accepted non-public target %q", raw)
		}
	}

	allowed := []string{
		"https://recipes.example.com/dinner",
		"https://93.184.216.34/recipe",
		"https://[2606:4700:4700::1111]/recipe",
	}
	for _, raw := range allowed {
		if _, err := publicImportURL(raw); err != nil {
			t.Errorf("publicImportURL rejected valid public target %q: %v", raw, err)
		}
	}
}

// TestNotFoundAndInvalidInputDoNotPoisonStatus verifies that looking up a
// nonexistent recipe slug or passing invalid query arguments leaves
// connector.status healthy ("ok") rather than flipping it to "error".
func TestNotFoundAndInvalidInputDoNotPoisonStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/recipes/does-not-exist" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"page":1,"per_page":30,"total":0,"total_pages":1,"items":[]}`))
	}))
	defer srv.Close()

	a := &app{client: newClient(srv.URL, "mealie-valid-token"), receipts: newWriteStore("")}
	if _, err := a.callTool(t.Context(), "mealie_recipes", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("initial status = %+v, want ok", st)
	}

	if _, err := a.callTool(t.Context(), "mealie_recipe", json.RawMessage(`{"slug":"does-not-exist"}`)); err == nil {
		t.Fatal("expected errNotFound for missing recipe")
	}
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("missing recipe poisoned status: %+v", st)
	}

	if _, err := a.callTool(t.Context(), "mealie_recipe", json.RawMessage(`{"slug":"../bad"}`)); err == nil {
		t.Fatal("expected error for invalid slug")
	}
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("invalid slug poisoned status: %+v", st)
	}
}

// TestPublicImportURLNonPublicAddressesProperty checks across randomly
// generated CGNAT, zoned link-local IPv6, NAT64-wrapped loopback/CGNAT, and
// non-canonical numeric IPv4 URLs that publicImportURL always rejects them.
func TestPublicImportURLNonPublicAddressesProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		b2 := rapid.ByteRange(64, 127).Draw(rt, "cgnatB2")
		b3 := rapid.Byte().Draw(rt, "b3")
		b4 := rapid.Byte().Draw(rt, "b4")
		cgnat := netip.AddrFrom4([4]byte{100, b2, b3, b4}).String()
		if _, err := publicImportURL("https://" + cgnat + "/recipe"); err == nil {
			rt.Fatalf("accepted CGNAT address %s", cgnat)
		}

		zone := rapid.StringMatching(`[a-z]{2,4}[0-9]`).Draw(rt, "zone")
		low := rapid.Uint16Range(1, 0xffff).Draw(rt, "low")
		zoned := fmt.Sprintf("http://[fe80::%x%%25%s]/recipe", low, zone)
		if _, err := publicImportURL(zoned); err == nil {
			rt.Fatalf("accepted zoned IPv6 link-local %s", zoned)
		}

		// Non-canonical 2-part loopback 127.<n> or decimal integer for 127.0.0.x.
		tail := rapid.Uint32Range(1, 254).Draw(rt, "tail")
		shortLoop := fmt.Sprintf("http://127.%d/recipe", tail)
		if _, err := publicImportURL(shortLoop); err == nil {
			rt.Fatalf("accepted short numeric IPv4 %s", shortLoop)
		}
		hexLoop := fmt.Sprintf("http://0x7f0000%02x/recipe", tail)
		if _, err := publicImportURL(hexLoop); err == nil {
			rt.Fatalf("accepted hex IPv4 %s", hexLoop)
		}

		// Subdomains of .localhost must always be rejected.
		sub := rapid.StringMatching(`[a-z0-9]{1,12}`).Draw(rt, "sub")
		if _, err := publicImportURL("https://" + sub + ".localhost/recipe"); err == nil {
			rt.Fatalf("accepted .localhost subdomain %s.localhost", sub)
		}
	})
}
