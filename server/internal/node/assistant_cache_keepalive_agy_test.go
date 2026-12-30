//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyCacheWarmRuntimeEnvironmentAndOptIn(t *testing.T) {
	withShellLaunchers(t)
	n, hub := runtimeNode(t)
	assistantHub(hub)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["agent"], hello["launcher"] = "agy", "agy", "agy"
	hello["caps"].(map[string]any)["assistant_environment"] = true
	host := dialRuntime(t, n, hello)
	host.answer = func(string, json.RawMessage) (any, error) { return map[string]any{"ok": true}, nil }
	h := n.assistantRuntime("agy")
	if h == nil {
		t.Fatal("missing agy runtime")
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1internal:loadCodeAssist" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	defer upstream.Close()
	t.Setenv("CLOUD_CODE_URL", upstream.URL)
	t.Setenv("NO_PROXY", "example.com")
	t.Setenv("no_proxy", "example.org")
	policy := &assistantwire.CacheKeepalive{Enabled: true, IntervalMinutes: 55, MaxRequests: 24}
	e := modelExecution{CacheKeepalive: policy, IsMain: true}
	base := map[string]string{"EXAMPLE": "kept"}
	actual, release, bind, restart := n.agyCacheWarmEnvironment(h, "", "agy", nil, base, false, e)
	release()
	bind("")
	if actual["CLOUD_CODE_URL"] != "" || restart {
		t.Fatal("legacy Claude policy enabled agy")
	}
	policy.CloudCode.Enabled = true
	actual, release, bind, restart = n.agyCacheWarmEnvironment(h, "", "agy", nil, base, false, e)
	defer release()
	url := actual["CLOUD_CODE_URL"]
	if !strings.HasPrefix(url, "http://127.0.0.1:") || len(strings.Split(url, "/")[3]) != 48 {
		t.Fatal("missing protected loopback endpoint")
	}
	if actual["EXAMPLE"] != "kept" || base["CLOUD_CODE_URL"] != "" || restart {
		t.Fatal("environment mutated or new session restarted")
	}
	for _, key := range []string{"NO_PROXY", "no_proxy"} {
		for _, host := range []string{"127.0.0.1", "localhost"} {
			if !strings.Contains(actual[key], host) {
				t.Fatal("missing loopback exemption")
			}
		}
	}
	if !strings.Contains(actual["NO_PROXY"], "example.com") || !strings.Contains(actual["no_proxy"], "example.org") {
		t.Fatal("existing exemptions lost")
	}
	resp, err := http.Post(url+"/v1internal:loadCodeAssist", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	bind("agy-example")
	b := n.cacheWarmPool()
	defer b.Close()
	entry := b.Proxy("agy-example")
	if entry == nil {
		t.Fatal("new runtime id was not bound")
	}
	again, release2, _, restart := n.agyCacheWarmEnvironment(h, "agy-example", "agy", nil, base, false, e)
	release2()
	if again["CLOUD_CODE_URL"] != url || restart {
		t.Fatal("existing session did not reuse its proxy")
	}
	upstream.Close()
	for i := 0; i < 2; i++ {
		resp, err := http.Post(url+"/v1internal:streamGenerateContent", "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if entry.Tripped() != (i == 1) {
			t.Fatal("transport breaker count changed")
		}
	}
	direct, _, retire, restart := n.agyCacheWarmEnvironment(h, "agy-example", "agy", nil, base, false, e)
	if !restart || direct["CLOUD_CODE_URL"] != "" {
		t.Fatal("tripped proxy did not bypass on next send")
	}
	retire("agy-example")
	_, _, _, restart = n.agyCacheWarmEnvironment(h, "agy-example", "agy", nil, base, false, e)
	if restart {
		t.Fatal("restarted direct worker twice")
	}
	for _, excluded := range []bool{true, false} {
		if !excluded {
			policy.CloudCode.Enabled = false
		}
		got, release3, _, _ := n.agyCacheWarmEnvironment(h, "agy-example", "agy", nil, base, excluded, e)
		release3()
		if got["CLOUD_CODE_URL"] != "" {
			t.Fatal("disabled/excluded runtime received proxy")
		}
	}
}

func TestAgyCacheWarmDoesNotTargetRemoteOrAPIKeyRuntime(t *testing.T) {
	withShellLaunchers(t)
	n, _ := runtimeNode(t)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["agent"], hello["launcher"] = "agy", "agy", "agy"
	hello["caps"].(map[string]any)["assistant_environment"] = true
	dialRuntime(t, n, hello)
	h := n.assistantRuntime("agy")
	policy := &assistantwire.CacheKeepalive{Enabled: true, IntervalMinutes: 55, MaxRequests: 24, CloudCode: assistantwire.CloudCodeKeepalive{Enabled: true}}
	e := modelExecution{CacheKeepalive: policy}
	h.mu.Lock()
	h.hello.Caps.RemoteAgent = true
	h.mu.Unlock()
	if _, _, _, ok := n.agyCacheWarmResources(h, "agy", assistantCompaction{endpointKnown: true}, e, false); ok {
		t.Fatal("remote runtime can reach local proxy")
	}
	h.mu.Lock()
	h.hello.Caps.RemoteAgent = false
	h.hello.Caps.AssistantEnvironment = false
	h.mu.Unlock()
	if _, _, _, ok := n.agyCacheWarmResources(h, "agy", assistantCompaction{endpointKnown: true}, e, false); ok {
		t.Fatal("a runtime that takes no environment received a proxy")
	}
	h.mu.Lock()
	h.hello.Caps.AssistantEnvironment = true
	h.mu.Unlock()
	t.Setenv("CLOUD_CODE_URL", "https://custom.cloudcode.example")
	got, route, stamp, ok := n.agyCacheWarmResources(h, "agy", assistantCompaction{endpointKnown: true}, e, false)
	if !ok || got.CacheUpstream != "https://custom.cloudcode.example" || route.Upstream() != got.CacheUpstream {
		t.Fatalf("an OAuth runtime: %v %+v %+v", ok, got, route)
	}
	n.cacheWarmPool().Breaker().Trip(route, stamp)
	if _, _, _, ok := n.agyCacheWarmResources(h, "agy", assistantCompaction{endpointKnown: true}, e, false); ok {
		t.Fatal("a bypassed gateway received a proxy")
	}
	n.cacheWarmPool().Breaker().Clear()
	t.Setenv("GEMINI_API_KEY", "example-key")
	if _, _, _, ok := n.agyCacheWarmResources(h, "agy", assistantCompaction{endpointKnown: true}, e, false); ok {
		t.Fatal("API-key runtime received OAuth proxy")
	}
}

func TestAgyCacheWarmAssistantSendInjectsWorkerEnvironment(t *testing.T) {
	withShellLaunchers(t)
	n, hub := runtimeNode(t)
	assistantHub(hub)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["agent"], hello["launcher"] = "agy", "agy", "agy"
	hello["caps"].(map[string]any)["assistant_environment"] = true
	host := dialRuntime(t, n, hello)
	cwd := filepath.Join(n.home, ".persona", "assistant")
	host.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": proto.Session{SessionID: "agy-cache-test", Cwd: cwd, Status: proto.StatusIdle}}, nil
		}
		return map[string]bool{"ok": true}, nil
	}
	policy := map[string]any{"enabled": true, "interval_minutes": 55, "max_requests": 24, "cloud_code": map[string]any{"enabled": true}}
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{"launcher": "agy", "cwd": cwd, "text": "example request", "cache_keepalive": policy}); err != nil {
		t.Fatal(err)
	}
	defer n.cacheWarmPool().Close()
	for _, method := range []string{"session.start", "session.send"} {
		calls := host.got(method)
		if len(calls) != 1 {
			t.Fatalf("%s calls=%d", method, len(calls))
		}
		var params struct{ Env map[string]string }
		if err := json.Unmarshal(calls[0], &params); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(params.Env["CLOUD_CODE_URL"], "http://127.0.0.1:") || !strings.Contains(params.Env["NO_PROXY"], "localhost") {
			t.Fatalf("%s missing worker proxy", method)
		}
	}
	if n.cacheWarmPool().Proxy("agy-cache-test") == nil {
		t.Fatal("runtime session was not registered for idle ticks")
	}
}

// warmFake is a proxy that serves nothing, in the state a test names.
type warmFake struct {
	nodeassistant.WarmProxy
	tripped bool
	forgets atomic.Int32
}

func (p *warmFake) BaseURL() string { return "http://127.0.0.1:1/cache" }
func (p *warmFake) Tripped() bool   { return p.tripped }
func (p *warmFake) Discarded() bool { return false }
func (p *warmFake) Forget()         { p.forgets.Add(1) }
func (p *warmFake) Close()          {}
func (p *warmFake) Tick(context.Context, time.Time, *assistantwire.CacheKeepalive, bool) {
	panic("a conversation that must not be kept warm was")
}

// A worker keeps its proxy while its conversation runs on what the proxy was started for; anything else gets a new one,
// and the worker a restart. One that gets none any more is told to forget, and a tripped one is taken out as well.
func TestAgyCacheWarmProxyFollowsItsConversation(t *testing.T) {
	withShellLaunchers(t)
	n, hub := runtimeNode(t)
	assistantHub(hub)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["agent"], hello["launcher"] = "agy", "agy", "agy"
	hello["caps"].(map[string]any)["assistant_environment"] = true
	host := dialRuntime(t, n, hello)
	host.answer = func(string, json.RawMessage) (any, error) { return map[string]any{"ok": true}, nil }
	h := n.assistantRuntime("agy")
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("PERSONA_AGY_MODEL_PROVIDER", "")
	t.Setenv("CLOUD_CODE_URL", "https://cloudcode.example")
	bound := modelExecution{Execution: modelswitch.Execution{IsMain: true, SupervisionInstructions: "policy", Fingerprint: "fp-1", Origin: "user",
		CacheKeepalive: &assistantwire.CacheKeepalive{Enabled: true, IntervalMinutes: 55, MaxRequests: 24, CloudCode: assistantwire.CloudCodeKeepalive{Enabled: true}}}}
	revised, claudeOnly := bound, bound
	revised.SupervisionInstructions = "policy revised"
	claudeOnly.CacheKeepalive = &assistantwire.CacheKeepalive{Enabled: true, IntervalMinutes: 55, MaxRequests: 24}
	stamp := n.executionFingerprint("agy", modelExecution{})
	b := n.cacheWarmPool()
	defer b.Close()
	const id = "agy-example"
	for _, tc := range []struct {
		name                               string
		stamp                              string
		tripped, excluded                  bool
		now                                modelExecution
		kept, replaced, restart, forgotten bool
	}{
		{name: "the same execution", stamp: stamp, now: bound, kept: true},
		{name: "another policy", stamp: stamp, now: revised, replaced: true, restart: true},
		{name: "another launcher revision", stamp: "older", now: bound, replaced: true, restart: true},
		{name: "a tripped proxy", stamp: stamp, tripped: true, now: bound, replaced: true, restart: true},
		{name: "excluded", stamp: stamp, now: bound, excluded: true, forgotten: true},
		{name: "a tripped proxy and warming off", stamp: stamp, tripped: true, now: claudeOnly, restart: true, forgotten: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := &warmFake{tripped: tc.tripped}
			b.Put(id, old, "agy", bound.Execution, tc.stamp)
			env, release, bind, restart := n.agyCacheWarmEnvironment(h, id, "agy", nil, map[string]string{}, tc.excluded, tc.now)
			defer release()
			url, now := env["CLOUD_CODE_URL"], b.Proxy(id)
			if restart != tc.restart || (url == old.BaseURL()) != tc.kept || (url != "" && url != old.BaseURL()) != tc.replaced {
				t.Fatalf("restart %v, address %q", restart, url)
			}
			if (now != nodeassistant.WarmProxy(old)) != tc.replaced || tc.replaced && now.BaseURL() != url {
				t.Fatal("the pool holds another proxy than the worker uses")
			}
			if (old.forgets.Load() > 0) != tc.forgotten {
				t.Fatalf("forgotten %d times", old.forgets.Load())
			}
			if bind(id); (b.Proxy(id) == nil) != (tc.tripped && tc.forgotten) {
				t.Fatal("only a tripped proxy that is not replaced is taken out")
			}
		})
	}
}
