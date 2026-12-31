package publicshare

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hub/artifacts/rules"
	"github.com/nwverse/persona/server/internal/shareproof"
)

func ingressRequest(ip string, now time.Time, signed bool) *http.Request {
	r := httptest.NewRequest("GET", AgentSharePrefix+strings.Repeat("A", 64), nil)
	r.Host = "share.example.test:18081"
	r.RemoteAddr = "127.0.0.1:12345"
	if signed {
		r.Header.Set(shareproof.Header, shareproof.Sign(shareproof.DecodeKey(strings.Repeat("12", 32)), r, netip.MustParseAddr(ip), now))
	}
	return r
}

func TestShareIngressProofPreservesIndependentIPBudgets(t *testing.T) {
	now := time.Unix(2000000000, 0)
	cfg := &ConfigView{HasSharing: true, SharingIngressKey: strings.Repeat("12", 32)}
	for _, authenticated := range []bool{false, true} {
		limiter := &Ingress{}
		for n := range 20 {
			r := ingressRequest("192.0.2.1", now, authenticated)
			peer, ok := sharingPeer(cfg, r, now)
			if ok != authenticated {
				t.Fatal("unexpected proof status")
			}
			release, ok := limiter.enter(artifactrules.SourceKey(peer), "synthetic-first-"+strings.Repeat("x", n), now)
			if !ok {
				t.Fatal("fixture budget unexpectedly exhausted")
			}
			release()
		}
		r := ingressRequest("198.51.100.1", now, authenticated)
		peer, _ := sharingPeer(cfg, r, now)
		release, ok := limiter.enter(artifactrules.SourceKey(peer), "synthetic-second", now)
		if ok != authenticated {
			t.Error("independent signed reader budget was not preserved")
		}
		if ok {
			release()
		}
	}
}

func TestShareIngressProofIsNotGeneralForwardedAddressTrust(t *testing.T) {
	now := time.Unix(2000000000, 0)
	cfg := &ConfigView{HasSharing: true, SharingIngressKey: strings.Repeat("12", 32)}
	r := ingressRequest("192.0.2.1", now, false)
	r.Header.Set("X-Forwarded-For", "192.0.2.1")
	if peer, ok := sharingPeer(cfg, r, now); ok || peer != r.RemoteAddr {
		t.Error("forwarded header trusted")
	}
	r = ingressRequest("192.0.2.1", now, true)
	r.RemoteAddr = "198.51.100.2:12345"
	if peer, ok := sharingPeer(cfg, r, now); ok || peer != r.RemoteAddr {
		t.Error("external proof trusted")
	}
	r = ingressRequest("192.0.2.1", now, true)
	r.URL.Path = "/api/v1/admin/state"
	if _, ok := sharingPeer(cfg, r, now); ok {
		t.Error("proof granted general route trust")
	}
	for _, ip := range []string{"2001:db8::1", "2001:db8::2"} {
		r = ingressRequest(ip, now, true)
		peer, ok := sharingPeer(cfg, r, now)
		if !ok || artifactrules.SourceKey(peer) != "2001:db8::/64" {
			t.Error("IPv6 grouping changed")
		}
	}
}

func TestShareIngressBoundedAdmission(t *testing.T) {
	var s Ingress
	now := time.Now()
	for i := 0; i < 20; i++ {
		done, ok := s.enter("synthetic-source", "synthetic-hash", now)
		if !ok {
			t.Fatal("premature IP limit")
		}
		done()
	}
	if _, ok := s.enter("synthetic-source", "synthetic-hash", now); ok {
		t.Fatal("IP burst not enforced")
	}
	done, ok := s.enter("synthetic-source", "synthetic-hash", now.Add(time.Minute))
	if !ok {
		t.Fatal("rate did not replenish")
	}
	done()
}

func TestShareIngressCannotBeFloodedShut(t *testing.T) {
	var s Ingress
	now := time.Now()
	// Thousands of fresh sources fill the table; a new reader still gets in.
	for i := 0; i < 5000; i++ {
		if done, ok := s.enter(fmt.Sprintf("192.0.2.%d-%d", i%250, i), "", now); ok {
			done()
		}
	}
	if len(s.buckets) > 4096 {
		t.Fatalf("bucket table grew to %d", len(s.buckets))
	}
	done, ok := s.enter("198.51.100.7", "synthetic-hash", now)
	if !ok {
		t.Fatal("a full table refused an unrelated reader")
	}
	done()
	// Malformed capabilities never create token buckets.
	var fresh Ingress
	if done, ok := fresh.enter("198.51.100.8", "", now); ok {
		done()
	}
	for k := range fresh.buckets {
		if strings.HasPrefix(k, "token:") {
			t.Fatal("malformed request created a token bucket")
		}
	}
	if len(fresh.buckets) != 1 {
		t.Fatal("malformed request did not spend its source budget")
	}
}
