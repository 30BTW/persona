package probe_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/proto"
)

type raceProber struct {
	path    string
	entered chan struct{}
	release chan struct{}
	body    string
}

func (p *raceProber) ScriptFile(string) string { return p.path }

func (p *raceProber) Fingerprint(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}

func (p *raceProber) Probe(ctx context.Context, _ string) (proto.LauncherDetail, string, string, error) {
	fp := p.Fingerprint(p.path)
	if p.entered != nil {
		select {
		case p.entered <- struct{}{}:
		default:
		}
	}
	if p.release != nil {
		<-p.release
	}
	return proto.LauncherDetail{Agent: p.body}, p.path, fp, nil
}

func TestLookupConcurrentEditAndGenerationRace(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "codex-race")
	v1 := "#!/bin/sh\nexec codex -m model-v1 \"$@\"\n"
	v2 := "#!/bin/sh\nexec codex -m model-v2 \"$@\"\n"
	if err := os.WriteFile(script, []byte(v1), 0o755); err != nil {
		t.Fatal(err)
	}

	// Scenario 1: the file changes in place after the probe read v1 and before its write-back. The
	// stale v1 result must be discarded rather than committed under v2's fingerprint.
	cache := mprobe.NewLauncherCache()
	probeReadDone := make(chan struct{})
	releaseProbe := make(chan struct{})
	prober := &raceProber{
		path:    script,
		entered: probeReadDone,
		release: releaseProbe,
		body:    v1,
	}
	firstDone := make(chan string, 1)
	go func() {
		got, err := cache.Lookup(context.Background(), "codex", prober)
		if err != nil {
			t.Errorf("first probe err: %v", err)
		}
		firstDone <- got.Agent
	}()

	<-probeReadDone
	if err := os.WriteFile(script, []byte(v2), 0o755); err != nil {
		t.Fatal(err)
	}
	close(releaseProbe)
	if got := <-firstDone; !strings.Contains(got, "model-v1") {
		t.Fatalf("first probe result = %q, want v1", got)
	}
	if _, committed := cache.FreshDetail("codex", time.Minute); committed {
		t.Fatal("stale v1 result was committed after the in-place file edit")
	}

	// The stale result must not be served: the next lookup fingerprints v2 and probes again.
	second, err := cache.Lookup(context.Background(), "codex", &raceProber{path: script, body: v2})
	if err != nil || !strings.Contains(second.Agent, "model-v2") {
		t.Fatalf("second probe = %q err=%v, want v2", second.Agent, err)
	}

	// Scenario 2: generation advances concurrently while an older probe is in flight; stale
	// write-back must be discarded.
	cache = mprobe.NewLauncherCache()
	entered2 := make(chan struct{})
	release2 := make(chan struct{})
	stale := &raceProber{entered: entered2, release: release2, body: "stale-fn-v1"}
	staleDone := make(chan struct{})
	go func() {
		defer close(staleDone)
		_, _ = cache.Lookup(context.Background(), "x", stale)
	}()
	<-entered2
	fresh, err := cache.Lookup(context.Background(), "x", &raceProber{body: "fresh-fn-v2"})
	if err != nil || !strings.Contains(fresh.Agent, "fresh-fn-v2") {
		t.Fatalf("fresh probe = %q err=%v", fresh.Agent, err)
	}
	close(release2)
	<-staleDone

	got, err := cache.Lookup(context.Background(), "x", &raceProber{body: "fresh-fn-v2"})
	if err != nil || !strings.Contains(got.Agent, "fresh-fn-v2") {
		t.Fatalf("stale write overwrote newer generation: got %q err=%v", got.Agent, err)
	}
}

func TestEvictManyClearsBothEntries(t *testing.T) {
	cache := mprobe.NewLauncherCache()
	restoreA := cache.ForTestSet("a", time.Now(), &proto.LauncherDetail{Agent: "a"})
	defer restoreA()
	restoreB := cache.ForTestSet("b", time.Now(), &proto.LauncherDetail{Agent: "b"})
	defer restoreB()
	cache.EvictMany([]string{"a", "b"})
	for _, name := range []string{"a", "b"} {
		got, err := cache.Lookup(context.Background(), name, &raceProber{body: "fresh-" + name})
		if err != nil || !strings.Contains(got.Agent, "fresh-"+name) {
			t.Fatalf("%s after evict: %+v err=%v", name, got, err)
		}
	}
}
