package extmgr

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension/egress"
	"github.com/nwverse/persona/server/internal/extwire"
	"pgregory.net/rapid"
)

func TestHubURLRetriesAfterTransientPreStartError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	h := &Manager{}
	h.opts.ManagerID = assistantwire.AssistantID
	h.opts.HubRemote = true
	h.opts.HubURL = "http://hub.example:18660"
	h.opts.HubProofKey = extwire.ProofKey(separatedTestBusToken)
	h.opts.Connected = func() bool { return true }
	ps := &extensions{h: h, logf: func(string, ...any) {}}

	// Before the manager sets ctx, hubURL fails transiently.
	if u, err := ps.hubURL(); err == nil {
		t.Fatalf("expected pre-start hubURL error, got %q", u)
	}

	// Once started, hubURL must recover instead of permanently caching the first failure.
	ps.ctx = ctx
	const workers = 8
	urls := make([]string, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			urls[idx], errs[idx] = ps.hubURL()
		}(i)
	}
	wg.Wait()

	for i := range workers {
		if errs[i] != nil {
			t.Fatalf("worker %d: hubURL failed after start: %v", i, errs[i])
		}
		if !strings.HasPrefix(urls[i], "http://127.0.0.1:") {
			t.Fatalf("worker %d: unexpected relay url %q", i, urls[i])
		}
		if urls[i] != urls[0] {
			t.Fatalf("worker %d got %q, want shared %q", i, urls[i], urls[0])
		}
	}
}

func TestEgressRetriesAfterTransientHubURLFailure(t *testing.T) {
	t.Run("relayed_pre_start_then_ready", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		h := &Manager{}
		h.opts.ManagerID = assistantwire.AssistantID
		h.opts.HubRemote = true
		h.opts.HubURL = "http://hub.example:18660"
		h.opts.HubProofKey = extwire.ProofKey(separatedTestBusToken)
		h.opts.Connected = func() bool { return true }
		ps := &extensions{h: h, logf: func(string, ...any) {}}

		if px, err := ps.egress(); err == nil || px != nil {
			if px != nil {
				px.Close()
			}
			t.Fatalf("expected pre-start egress error, got px=%v err=%v", px, err)
		}
		if ps.sandboxes.proxyIfStarted() != nil {
			t.Fatal("proxyIfStarted non-nil after failed egress init")
		}

		ps.ctx = ctx
		const workers = 6
		proxies := make([]*egress.Proxy, workers)
		errs := make([]error, workers)
		var wg sync.WaitGroup
		for i := range workers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				proxies[idx], errs[idx] = ps.egress()
			}(i)
		}
		wg.Wait()
		if proxies[0] != nil {
			defer proxies[0].Close()
		}
		for i := range workers {
			if errs[i] != nil || proxies[i] == nil {
				t.Fatalf("worker %d: egress failed after ready: px=%v err=%v", i, proxies[i], errs[i])
			}
			if proxies[i] != proxies[0] {
				t.Fatalf("worker %d got distinct proxy instance", i)
			}
		}
	})

	t.Run("direct_missing_cfg_then_ready", func(t *testing.T) {
		h := &Manager{}
		h.opts.ManagerID = assistantwire.AssistantID
		ps := &extensions{h: h, logf: func(string, ...any) {}}

		if px, err := ps.egress(); err == nil || px != nil {
			if px != nil {
				px.Close()
			}
			t.Fatalf("expected missing-cfg egress error, got px=%v err=%v", px, err)
		}

		h.cfg = &Config{Listen: ":18660"}
		px, err := ps.egress()
		if err != nil || px == nil {
			t.Fatalf("egress failed after cfg became available: px=%v err=%v", px, err)
		}
		defer px.Close()
		if px.HubAddr != "127.0.0.1:18660" {
			t.Fatalf("HubAddr = %q, want 127.0.0.1:18660", px.HubAddr)
		}
	})
}

func TestRapidHubURLAndEgressRetryableInit(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		relayed := rapid.Bool().Draw(rt, "relayed")
		preFailures := rapid.IntRange(0, 4).Draw(rt, "preFailures")
		postCalls := rapid.IntRange(1, 5).Draw(rt, "postCalls")

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		h := &Manager{}
		h.opts.ManagerID = assistantwire.AssistantID
		if relayed {
			h.opts.HubRemote = true
			h.opts.HubURL = "http://hub.example:18660"
			h.opts.HubProofKey = extwire.ProofKey(separatedTestBusToken)
			h.opts.Connected = func() bool { return true }
		}
		ps := &extensions{h: h, logf: func(string, ...any) {}}

		for i := range preFailures {
			if rapid.Bool().Draw(rt, "callEgress") {
				if px, err := ps.egress(); err == nil || px != nil {
					if px != nil {
						px.Close()
					}
					rt.Fatalf("pre-ready step %d: egress succeeded unexpectedly", i)
				}
			} else {
				if u, err := ps.hubURL(); err == nil || u != "" {
					rt.Fatalf("pre-ready step %d: hubURL succeeded unexpectedly (%q)", i, u)
				}
			}
			if ps.sandboxes.proxyIfStarted() != nil {
				rt.Fatalf("pre-ready step %d: proxy leaked", i)
			}
		}

		if relayed {
			ps.ctx = ctx
		} else {
			h.cfg = &Config{Listen: ":18660"}
		}

		var firstURL string
		var firstProxy *egress.Proxy
		defer func() {
			if firstProxy != nil {
				firstProxy.Close()
			}
		}()
		for i := range postCalls {
			u, err := ps.hubURL()
			if err != nil || u == "" {
				rt.Fatalf("post-ready step %d: hubURL failed: %q, %v", i, u, err)
			}
			if firstURL == "" {
				firstURL = u
			} else if u != firstURL {
				rt.Fatalf("post-ready step %d: hubURL changed %q -> %q", i, firstURL, u)
			}

			px, err := ps.egress()
			if err != nil || px == nil {
				rt.Fatalf("post-ready step %d: egress failed: %v, %v", i, px, err)
			}
			if firstProxy == nil {
				firstProxy = px
			} else if px != firstProxy {
				px.Close()
				rt.Fatalf("post-ready step %d: egress created duplicate proxy", i)
			}
		}
	})
}
