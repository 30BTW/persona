package publicshare

import (
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/hub/artifacts/rules"
	"github.com/nwverse/persona/server/internal/shareproof"
)

// Ingress is one surface's anonymous admission state: concurrent request cap
// plus per-source and per-token token buckets. The public share surface and
// the public review surface each own an independent instance, as they did
// when the state lived in the hub root.
type Ingress struct {
	mu      sync.Mutex
	buckets map[string]ingressBucket
	active  int
}

type ingressBucket struct {
	credit       float64
	at, timeSeen time.Time
}

func (s *Ingress) enter(ip, token string, now time.Time) (func(), bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.buckets == nil {
		s.buckets = map[string]ingressBucket{}
	}
	for k, b := range s.buckets {
		if now.Sub(b.timeSeen) > 5*time.Minute {
			delete(s.buckets, k)
		}
	}
	if s.active >= 32 {
		return nil, false
	}
	consume := func(key string, rate, burst float64) bool {
		b, ok := s.buckets[key]
		if !ok {
			// A full table evicts its least recently seen bucket instead of
			// refusing everyone, so a flood of new sources cannot lock readers out.
			if len(s.buckets) >= 4096 {
				oldest, at := "", now
				for k, v := range s.buckets {
					if !v.timeSeen.After(at) {
						oldest, at = k, v.timeSeen
					}
				}
				delete(s.buckets, oldest)
			}
			b = ingressBucket{credit: burst, at: now}
		}
		b.credit = min(burst, b.credit+now.Sub(b.at).Seconds()*rate)
		b.at, b.timeSeen = now, now
		if b.credit < 1 {
			s.buckets[key] = b
			return false
		}
		b.credit--
		s.buckets[key] = b
		return true
	}
	if !consume("ip:"+ip, 1, 20) || (token != "" && !consume("token:"+token, 2, 30)) {
		return nil, false
	}
	s.active++
	return func() { s.mu.Lock(); s.active--; s.mu.Unlock() }, true
}

// sharingPeer verifies a signed shareproof ingress header. Only the configured
// ingress key and the proof's own source address are trusted; arbitrary
// forwarding headers never authenticate a peer.
func sharingPeer(cfg *ConfigView, r *http.Request, now time.Time) (string, bool) {
	if cfg != nil && cfg.HasSharing {
		if ip, ok := shareproof.Verify(shareproof.DecodeKey(cfg.SharingIngressKey), r, now); ok {
			return net.JoinHostPort(ip.String(), "0"), true
		}
	}
	return r.RemoteAddr, false
}

// admitPublicIngress is the single gateway ingress gate for public agent and
// conversation shares: it verifies any signed shareproof ingress header,
// normalizes the peer to its /64 source key, acknowledges verified ingress
// proofs, and enforces this surface's concurrency and token-bucket limits.
func admitPublicIngress(cfg *ConfigView, ingress *Ingress, w http.ResponseWriter, r *http.Request, tokenKey string, now time.Time) (sourceKey string, release func(), admitted bool) {
	peer, authenticated := sharingPeer(cfg, r, now)
	sourceKey = artifactrules.SourceKey(peer)
	if authenticated {
		w.Header().Set(shareproof.Acknowledgement, shareproof.Accepted)
	}
	release, admitted = ingress.enter(sourceKey, tokenKey, now)
	return sourceKey, release, admitted
}

// AdmitReviewIngress applies the same proof/source normalization and limits to
// the root's public review surface, which keeps its own Ingress instance.
func AdmitReviewIngress(cfg *ConfigView, ingress *Ingress, w http.ResponseWriter, r *http.Request, tokenKey string, now time.Time) (sourceKey string, release func(), admitted bool) {
	return admitPublicIngress(cfg, ingress, w, r, tokenKey, now)
}

func (h *Sharing) admitPublicIngress(w http.ResponseWriter, r *http.Request, tokenKey string, now time.Time) (func(), bool) {
	_, release, admitted := admitPublicIngress(h.host.Config(), &h.ingress, w, r, tokenKey, now)
	return release, admitted
}
