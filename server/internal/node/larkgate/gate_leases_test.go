package larkgate

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestGateProxyOpenSessionConcurrentAndMonotonic(t *testing.T) {
	p := new(Gates).Use()
	t.Cleanup(p.Close)

	if _, err := p.OpenSession("ex", "", false, false); err == nil {
		t.Fatal("openSession with empty session id must fail")
	}

	const workers = 16
	results := make([]string, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := range workers {
		go func(idx int) {
			defer wg.Done()
			base, err := p.OpenSession("ex", "sess-concurrent", false, false)
			if err != nil {
				t.Errorf("worker %d: %v", idx, err)
				return
			}
			results[idx] = base
		}(i)
	}
	wg.Wait()
	for i := 1; i < workers; i++ {
		if results[i] == "" || results[i] != results[0] {
			t.Fatalf("concurrent openSession returned distinct addresses: %q vs %q", results[0], results[i])
		}
	}

	// Space and remote flags must latch monotonically and never downgrade on subsequent calls.
	base, err := p.OpenSession("ex", "sess-concurrent", true, false)
	if err != nil || base != results[0] {
		t.Fatalf("latch space: base=%q err=%v", base, err)
	}
	base, err = p.OpenSession("ex", "sess-concurrent", false, true)
	if err != nil || base != results[0] {
		t.Fatalf("latch remote: base=%q err=%v", base, err)
	}
	base, err = p.OpenSession("ex", "sess-concurrent", false, false)
	if err != nil || base != results[0] {
		t.Fatalf("re-acquire: base=%q err=%v", base, err)
	}
	key := base[strings.LastIndex(base, "/")+1:]
	p.mu.Lock()
	gk := p.keys[key]
	keyCount, leaseCount := len(p.keys), len(p.sessionLeases)
	p.mu.Unlock()
	if !gk.space || !gk.remote || gk.session != "sess-concurrent" || gk.command != "ex" {
		t.Fatalf("latched gateKey = %+v, want space=true remote=true", gk)
	}
	if keyCount != 1 || leaseCount != 1 {
		t.Fatalf("expected 1 key and 1 lease, got keys=%d leases=%d", keyCount, leaseCount)
	}

	p.ReleaseSession("sess-concurrent")
	p.mu.Lock()
	keyCount, leaseCount = len(p.keys), len(p.sessionLeases)
	p.mu.Unlock()
	if keyCount != 0 || leaseCount != 0 {
		t.Fatalf("after releaseSession: keys=%d leases=%d, want 0/0", keyCount, leaseCount)
	}

	// Session-level space/remote latches carry forward to subsequent leases for the same session.
	p.MarkSpace("sess-concurrent")
	p.MarkRemote("sess-concurrent")
	reopened, err := p.OpenSession("ex2", "sess-concurrent", false, false)
	if err != nil {
		t.Fatalf("openSession after markSpace/markRemote: %v", err)
	}
	reopenedKey := reopened[strings.LastIndex(reopened, "/")+1:]
	p.mu.Lock()
	reopenedGK := p.keys[reopenedKey]
	p.mu.Unlock()
	if !reopenedGK.space || !reopenedGK.remote {
		t.Fatalf("reopened gateKey = %+v, want space=true remote=true inherited from session latches", reopenedGK)
	}
}

// Gate addresses survive with their keys; one already in use is never taken over, and release takes back only these.
func TestRunnerGateLeasesRestore(t *testing.T) {
	p := new(Gates).Use()
	t.Cleanup(p.Close)
	base, release, err := p.OpenIn("larkcmd", "conv", true, false)
	if err != nil {
		t.Fatal(err)
	}
	leases := p.LeasesOf("conv")
	if len(leases) != 1 || !strings.HasSuffix(base, "/"+leases[0].key) || leases[0].command != "larkcmd" || !leases[0].space {
		t.Fatalf("leases %+v", leases)
	}
	release()
	q := new(Gates).Use()
	t.Cleanup(q.Close)
	q.keys["taken"] = gateKey{command: "other", session: "x"}
	back, err := q.RestoreLeases("conv", append(leases, Lease{key: "taken", command: "larkcmd"}))
	if err != nil {
		t.Fatal(err)
	}
	if gk := q.keys[leases[0].key]; gk.command != "larkcmd" || gk.session != "conv" || !gk.space || !q.SpaceSession("conv") {
		t.Fatalf("restored %+v", gk)
	}
	if q.keys["taken"].session != "x" {
		t.Fatal("a key in use was taken over")
	}
	back()
	if _, ok := q.keys[leases[0].key]; ok || q.keys["taken"].session != "x" {
		t.Fatal("release")
	}
}

func TestRunnerGateLeasesRestoreRemoteLatch(t *testing.T) {
	p := new(Gates).Use()
	t.Cleanup(p.Close)
	base, release, err := p.OpenIn("larkcmd", "conv-remote", false, true)
	if err != nil {
		t.Fatal(err)
	}
	leases := p.LeasesOf("conv-remote")
	if len(leases) != 1 || !strings.HasSuffix(base, "/"+leases[0].key) || !leases[0].remote || leases[0].space {
		t.Fatalf("leases = %+v, want single remote=true space=false lease", leases)
	}
	release()

	q := new(Gates).Use()
	t.Cleanup(q.Close)
	back, err := q.RestoreLeases("conv-remote", leases)
	if err != nil {
		t.Fatal(err)
	}
	defer back()
	if gk := q.keys[leases[0].key]; !gk.remote || !q.RemoteSession("conv-remote") {
		t.Fatalf("restored remote lease = %+v, remoteSession = %v, want remote=true and remoteSession=true", gk, q.RemoteSession("conv-remote"))
	}
	// A later lease opened for the same conversation without explicit remote=true must inherit the restored latch.
	nextBase, err := q.OpenSession("othercmd", "conv-remote", false, false)
	if err != nil {
		t.Fatal(err)
	}
	nextKey := nextBase[strings.LastIndex(nextBase, "/")+1:]
	if gk := q.keys[nextKey]; !gk.remote {
		t.Fatalf("subsequent session lease = %+v, want inherited remote=true", gk)
	}
}

// The handover record holds an address as every node version wrote it.
func TestLeaseInTheHandoverRecord(t *testing.T) {
	const record = `[{"key":"k1","command":"ex","space":true},{"key":"k2","command":"ex","remote":true},{"key":"k3","command":"ol"}]`
	var leases []Lease
	if err := json.Unmarshal([]byte(record), &leases); err != nil {
		t.Fatal(err)
	}
	if want := []Lease{{"k1", "ex", true, false}, {"k2", "ex", false, true}, {"k3", "ol", false, false}}; !slices.Equal(leases, want) {
		t.Fatalf("read %+v", leases)
	}
	if out, err := json.Marshal(leases); err != nil || string(out) != record {
		t.Fatalf("written %s, %v", out, err)
	}
}
