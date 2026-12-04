//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestDiscoveryPagesAndContract(t *testing.T) {
	calls := 0
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/v1/models" || r.URL.Query().Get("limit") != "100" || r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("unexpected request")
		}
		if calls == 1 {
			fmt.Fprint(w, `{"data":[{"id":"gemini-test","display_name":"Recommended","family":"gemini","protocols":[{"protocol":"anthropic_messages","tier":"bridged"}],"max_input_tokens":128000,"max_tokens":8192,"capabilities":{"tools":true,"thinking":true,"images":true},"effort":{"levels":["high","xhigh"],"default":"high","via":"model_suffix","suffix_format":"{id}-{level}"}}],"has_more":true,"last_id":"gemini-test"}`)
		} else {
			if r.URL.Query().Get("after_id") != "gemini-test" {
				t.Error("missing cursor")
			}
			fmt.Fprint(w, `{"data":[{"id":"plain"}],"has_more":false}`)
		}
	}))
	defer gateway.Close()
	models, err := fetchDiscoveredModels(t.Context(), gateway.Client(), gateway.URL+"/v1/models", "test-key", "bearer", "")
	if err != nil || calls != 2 || len(models) != 2 {
		t.Fatalf("calls=%d models=%+v err=%v", calls, models, err)
	}
	m := models[0]
	if m.Name != "Recommended" || m.ContextWindow != 128000 || m.MaxOutputTokens != 8192 || m.Caps == nil || !m.Caps.Tools || m.Edges[0].Tier != proto.EdgeBridgedExperimental || m.EffortWire.WireModel(m.Canonical, "xhigh") != "gemini-test-xhigh" {
		t.Fatalf("contract: %+v", m)
	}
	if models[1].Canonical != "plain" || models[1].Caps != nil || len(models[1].Edges) != 0 {
		t.Fatalf("standard gateway: %+v", models[1])
	}
}

func TestDiscoveryBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"status", `private upstream detail`, 503},
		{"json", `{`, 200},
		{"missing_data", `{}`, 200},
		{"no_cursor", `{"data":[{"id":"m"}],"has_more":true}`, 200},
		{"cycle", `{"data":[{"id":"m"}],"has_more":true,"last_id":"same"}`, 200},
		{"size", `{"data":[],"padding":"` + strings.Repeat("x", discoveryMaxBytes) + `"}`, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.status); fmt.Fprint(w, tc.body) }))
			defer gateway.Close()
			if _, err := fetchDiscoveredModels(t.Context(), gateway.Client(), gateway.URL, "secret", "", ""); err != errModelDiscovery {
				t.Fatalf("got %v", err)
			}
		})
	}
	t.Run("total_size", func(t *testing.T) {
		calls := 0
		gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			fmt.Fprintf(w, `{"data":[{"id":"m%d"}],"has_more":%t,"last_id":"m%d","padding":"%s"}`, calls, calls == 1, calls, strings.Repeat("x", discoveryMaxBytes/2))
		}))
		defer gateway.Close()
		if _, err := fetchDiscoveredModels(t.Context(), gateway.Client(), gateway.URL, "", "", ""); err != errModelDiscovery || calls != 2 {
			t.Fatalf("cumulative response budget: calls=%d err=%v", calls, err)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
		defer gateway.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		defer cancel()
		if _, err := fetchDiscoveredModels(ctx, gateway.Client(), gateway.URL, "secret", "", ""); err != errModelDiscovery {
			t.Fatal(err)
		}
	})
	t.Run("redirect", func(t *testing.T) {
		reached := false
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true }))
		defer target.Close()
		gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, 302) }))
		defer gateway.Close()
		_, err := fetchDiscoveredModels(t.Context(), gateway.Client(), gateway.URL, "secret", "", "")
		if err == nil || reached {
			t.Fatal("followed redirect")
		}
	})
	t.Run("pages", func(t *testing.T) {
		calls := 0
		gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			fmt.Fprintf(w, `{"data":[{"id":"m%d"}],"has_more":true,"last_id":"m%d"}`, calls, calls)
		}))
		defer gateway.Close()
		_, err := fetchDiscoveredModels(t.Context(), gateway.Client(), gateway.URL, "", "", "")
		if err == nil || calls != discoveryMaxPages {
			t.Fatalf("calls=%d err=%v", calls, err)
		}
	})
}

func TestDiscoveryManualFieldsWin(t *testing.T) {
	current := []proto.ChannelModel{{Canonical: "m", Name: "My name", Caps: &proto.ModelCaps{Tools: true}}}
	upstream := []proto.ChannelModel{{Canonical: "m", Name: "Gateway", ContextWindow: 100, Caps: &proto.ModelCaps{Tools: false, Images: true}}, {Canonical: "new"}}
	got, owned := mergeOwnedDiscovery(current, nil, upstream, nil)
	if len(got) != 2 || got[0].Name != "My name" || got[0].ContextWindow != 100 || !got[0].Caps.Tools || got[0].Caps.Images {
		t.Fatalf("first merge %+v", got)
	}
	got[0].ContextWindow = 200 // owner overrides discovered field
	got[0].Caps.Images = false // owner removes discovered field
	next := []proto.ChannelModel{{Canonical: "m", Name: "Renamed", ContextWindow: 300, MaxOutputTokens: 50, Caps: &proto.ModelCaps{Tools: false, Images: true}}}
	got, _ = mergeOwnedDiscovery(got, upstream, next, owned)
	if got[0].Name != "My name" || got[0].ContextWindow != 200 || got[0].MaxOutputTokens != 50 || got[0].Caps.Images {
		t.Fatalf("refresh overwrote owner: %+v %+v", got[0], got[0].Caps)
	}
}

func TestChannelDiscoveryUsesStoredKeyAndKeepsProcRev(t *testing.T) {
	s, mux := launcherTestService(t)
	calls := 0
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != "Bearer "+fakeKey {
			t.Error("not the stored key")
		}
		fmt.Fprint(w, `{"data":[{"id":"new-model"}]}`)
	}))
	defer gateway.Close()
	body := strings.Replace(testChannel, "https://gw.example.com", gateway.URL, 1)
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/channels/gw", body); code != 200 {
		t.Fatal(code, raw)
	}
	before := storedChannelNamed(t, s, "gw")
	aliases := withChannelAliases(nil, []storedChannel{before}, s.runtimeCaps(t.Context()))
	if len(aliases) == 0 {
		t.Fatal("no aliases")
	}
	proc := aliases[0].procRev(aliases[0].KeySealed)
	if code, raw := launcherCall(t, mux, "POST", "/api/v1/execution/channels/gw/refresh-models", `{}`); code != 200 {
		t.Fatal(code, raw)
	}
	after := storedChannelNamed(t, s, "gw")
	aliases = withChannelAliases(nil, []storedChannel{after}, s.runtimeCaps(t.Context()))
	if calls != 1 || after.ModelPolicy == nil || after.ModelPolicy.DiscoveredAt.IsZero() || after.rev() == before.rev() || aliases[0].procRev(aliases[0].KeySealed) != proc {
		t.Fatalf("refresh changed process or missed catalog: %+v", after)
	}
	// Reading declarations, validating and projecting never refetches discovery.
	_ = s.execDecl(t.Context())
	pick, err := s.projectPick(t.Context(), "", "", proto.ModelPick{Runtime: "codex", Channel: "gw", Model: "default"})
	if err != nil || pick.Model != "" {
		t.Fatalf("projectPick forwarded placeholder: %+v %v", pick, err)
	}
	if calls != 1 {
		t.Fatal("discovery on execution")
	}
	b, _ := json.Marshal(after.view(s.runtimeCaps(t.Context())))
	if strings.Contains(string(b), fakeKey) || strings.Contains(string(b), "discovered_models") {
		t.Fatal("private state in view")
	}
}

func TestProjectSpecNormalizesDefaultPlaceholder(t *testing.T) {
	d := testDecl()
	ch := d.channels["gw"]
	ch.Models = nil
	d.channels["gw"] = ch
	for _, launcher := range []string{"", "gw-codex", "unreported-codex"} {
		spec := proto.ExecutionSpec{Model: "default"}
		if launcher == "" {
			spec.Runtime = "codex"
			spec.Channel = "gw"
		}
		p, err := d.projectSpec(launcher, spec, "")
		if err != nil || p.spec.Model != "" {
			t.Fatalf("placeholder escaped projection: %+v %v", p, err)
		}
	}
	if v := d.resolve(proto.ExecutionSpec{Runtime: "codex", Channel: "gw", Model: "default"}, ""); v.blocked() || v.spec.Model != "" {
		t.Fatalf("validation: %+v", v)
	}
	ch.Models = []proto.ChannelModel{{Canonical: "default"}}
	d.channels["gw"] = ch
	if v := d.judge(proto.ExecutionSpec{Runtime: "codex", Channel: "gw", Model: "default"}, ""); v.spec.Model != "default" {
		t.Fatal("explicit listed ID was lost")
	}

}

func TestDiscoverySaveFailureAndRevisionConflict(t *testing.T) {
	s, mux := launcherTestService(t)
	status := 200
	calls := 0
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(status)
		fmt.Fprint(w, `{"data":[{"id":"discovered"}]}`)
	}))
	defer gateway.Close()
	body := strings.Replace(testChannel, "https://gw.example.com", gateway.URL, 1)
	body = strings.Replace(body, `"models":`, `"model_policy":{"mode":"passthrough","discover":{"path":"/v1/models","refresh":"save"}},"models":`, 1)
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/channels/gw", body); code != 200 {
		t.Fatal(code, raw)
	}
	before := storedChannelNamed(t, s, "gw")
	if calls != 1 || before.ModelPolicy.DiscoveredAt.IsZero() {
		t.Fatal("save did not discover once")
	}
	status = 503
	if code, raw := launcherCall(t, mux, "POST", "/api/v1/execution/channels/gw/refresh-models", `{}`); code != 400 {
		t.Fatal(code, raw)
	}
	after := storedChannelNamed(t, s, "gw")
	if before.rev() != after.rev() || !before.ModelPolicy.DiscoveredAt.Equal(after.ModelPolicy.DiscoveredAt) {
		t.Fatal("failure changed saved channel")
	}
	status = 200
	revision := int64(-1)
	if err := s.refreshChannelModels(t.Context(), "gw", &revision); err != errChannelRevision {
		t.Fatalf("stale refresh: %v", err)
	}
	if storedChannelNamed(t, s, "gw").rev() != before.rev() {
		t.Fatal("stale refresh wrote")
	}
	if code, raw := launcherCall(t, mux, "POST", "/api/v1/execution/channels/missing/refresh-models", `{}`); code != 404 {
		t.Fatal(code, raw)
	}
}

func TestDiscoveryPreservesMatchingManualValue(t *testing.T) {
	first := []proto.ChannelModel{{Canonical: "m", Name: "Same"}}
	got, owned := mergeOwnedDiscovery(first, nil, first, nil)
	got, _ = mergeOwnedDiscovery(got, first, []proto.ChannelModel{{Canonical: "m", Name: "Changed"}}, owned)
	if got[0].Name != "Same" {
		t.Fatal("matching manual field lost ownership")
	}
}

func TestDiscoveryConfigurationValidation(t *testing.T) {
	endpoints := []proto.ChannelEndpoint{{Protocol: proto.ProtocolOpenAIResponses}}
	for _, d := range []*proto.ModelDiscover{
		{Path: "//other.example.com/v1/models"}, {Path: "https://other.example.com/v1/models"},
		{Path: "/v1/models", Refresh: "1h"}, {Path: "/v1/models", Protocol: proto.ProtocolAnthropicMessages},
	} {
		if validModelDiscover(d, endpoints) {
			t.Fatalf("accepted unsafe discovery: %+v", d)
		}
	}
	if !validModelDiscover(&proto.ModelDiscover{Refresh: "manual"}, endpoints) {
		t.Fatal("default path rejected")
	}
}

func TestDiscoverySelectedEndpointAndNoProviderCall(t *testing.T) {
	s, mux := launcherTestService(t)
	vault := &fakeLauncherSecrets{keeps: true, values: map[string]string{vaultChannelRef: vaultChannelValue}}
	s.refs = vault
	calls := 0
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/gateway/v1/models" || r.Header.Get("x-api-key") != vaultChannelValue || r.Header.Get("X-Extra") != "configured" {
			t.Error("discovery missed endpoint credentials or headers")
		}
		fmt.Fprint(w, `{"data":[{"id":"plain"}]}`)
	}))
	defer gateway.Close()
	body := fmt.Sprintf(`{"base_url":"https://unused.example.com","auth":"api_key","api_key_reference":%q,"headers":"X-Extra: configured","endpoints":[{"protocol":"openai_responses","base_url":%q}],"model_policy":{"mode":"passthrough","discover":{"path":"/v1/models","protocol":"openai_responses","refresh":"manual"}}}`, vaultChannelRef, gateway.URL+"/gateway/v1")
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/channels/gw", body); code != 200 {
		t.Fatal(code, raw)
	}
	if vault.channelAsks != 1 || calls != 0 {
		t.Fatal("manual discovery ran on save")
	}
	s.refs = nil
	if err := s.refreshChannelModels(t.Context(), "gw", nil); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || vault.channelAsks != 1 {
		t.Fatal("discovery resolved the secret provider")
	}
}

func TestDiscoveryDoesNotHoldMutationLockAndRejectsConcurrentSave(t *testing.T) {
	for _, trigger := range []string{"refresh", "save"} {
		t.Run(trigger, func(t *testing.T) {
			s, _ := launcherTestService(t)
			started, release := make(chan struct{}), make(chan struct{})
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(started)
				<-release
				fmt.Fprint(w, `{"data":[{"id":"discovered"}]}`)
			}))
			defer gateway.Close()
			releaseOnce := sync.OnceFunc(func() { close(release) })
			defer releaseOnce()
			cfg := proto.ChannelConfig{Name: "gw", BaseURL: gateway.URL, APIKey: fakeKey, Endpoints: []proto.ChannelEndpoint{{Protocol: proto.ProtocolOpenAIResponses}}}
			if err := s.saveChannel(t.Context(), cfg, nil); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				if trigger == "refresh" {
					done <- s.refreshChannelModels(t.Context(), "gw", nil)
					return
				}
				discovering := cfg
				discovering.ModelPolicy = &proto.ModelPolicy{Mode: proto.ModelPolicyPassthrough, Discover: &proto.ModelDiscover{Path: "/v1/models", Refresh: "save"}}
				done <- s.saveChannel(t.Context(), discovering, nil)
			}()
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("discovery did not start")
			}
			edited := cfg
			edited.DisplayName = "Manual edit"
			saved := make(chan error, 1)
			go func() { saved <- s.saveChannel(t.Context(), edited, nil) }()
			select {
			case err := <-saved:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("upstream held the mutation lock")
			}
			releaseOnce()
			select {
			case err := <-done:
				if err != errChannelRevision {
					t.Fatalf("stale discovery: %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("discovery did not finish")
			}
			c := storedChannelNamed(t, s, "gw")
			if c.DisplayName != "Manual edit" || len(c.Models) != 0 {
				t.Fatalf("stale discovery overwrote concurrent save: %+v", c)
			}
		})
	}
}

func TestDiscoveryTimestampIsReadOnly(t *testing.T) {
	s, _ := launcherTestService(t)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"data":[]}`) }))
	defer gateway.Close()
	cfg := proto.ChannelConfig{Name: "gw", BaseURL: gateway.URL, Endpoints: []proto.ChannelEndpoint{{Protocol: proto.ProtocolOpenAIResponses}}, ModelPolicy: &proto.ModelPolicy{Mode: proto.ModelPolicyPassthrough, DiscoveredAt: time.Unix(1, 0)}}
	if err := s.saveChannel(t.Context(), cfg, nil); err != nil {
		t.Fatal(err)
	}
	if !storedChannelNamed(t, s, "gw").ModelPolicy.DiscoveredAt.IsZero() {
		t.Fatal("client forged a discovery timestamp")
	}
	if err := s.refreshChannelModels(t.Context(), "gw", nil); err != nil {
		t.Fatal(err)
	}
	discoveredAt := storedChannelNamed(t, s, "gw").ModelPolicy.DiscoveredAt
	if err := s.saveChannel(t.Context(), cfg, nil); err != nil {
		t.Fatal(err)
	}
	if !storedChannelNamed(t, s, "gw").ModelPolicy.DiscoveredAt.Equal(discoveredAt) {
		t.Fatal("client overwrote the successful timestamp")
	}
	cfg.ModelPolicy = nil // an older client does not send the policy
	if err := s.saveChannel(t.Context(), cfg, nil); err != nil {
		t.Fatal(err)
	}
	if got := storedChannelNamed(t, s, "gw").ModelPolicy; got == nil || !got.DiscoveredAt.Equal(discoveredAt) {
		t.Fatal("an omitted policy cleared the successful timestamp")
	}

}

func TestDiscoveryKeepsImplicitPassthrough(t *testing.T) {
	s, _ := launcherTestService(t)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"data":[{"id":"recommended"}]}`) }))
	defer gateway.Close()
	cfg := proto.ChannelConfig{Name: "gw", BaseURL: gateway.URL, Endpoints: []proto.ChannelEndpoint{{Protocol: proto.ProtocolOpenAIResponses}}}
	if err := s.saveChannel(t.Context(), cfg, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.refreshChannelModels(t.Context(), "gw", nil); err != nil {
		t.Fatal(err)
	}
	c := storedChannelNamed(t, s, "gw")
	if len(c.Models) != 1 || c.ModelPolicy.Mode != proto.ModelPolicyPassthrough {
		t.Fatalf("discovery changed channel policy: %+v", c)
	}
	if v := s.execDecl(t.Context()).judge(proto.ExecutionSpec{Runtime: "codex", Channel: "gw", Model: "custom-unlisted"}, ""); v.blocked() {
		t.Fatal("discovery blocked custom models")
	}
}

func TestAgentStartCarriesSpecWithoutClientAliases(t *testing.T) {
	s, mux := launcherTestService(t)
	body := strings.Replace(testChannel, `"models":`, `"model_policy":{"mode":"passthrough"},"models":`, 1)
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/channels/gw", body); code != 200 {
		t.Fatal(code, raw)
	}
	for _, model := range []string{"default", "custom-model"} {
		params, err := s.AgentStartParams(t.Context(), AgentStartParams{Params: map[string]any{"runtime": "codex", "channel": "gw", "model": model, "agent_type": "claude", "launcher": proto.ExternalLauncherName("example", "old")}})
		if err != nil {
			t.Fatal(err)
		}
		turn, ok := params["exec"].(proto.ExecTurn)
		expected := model
		if model == "default" {
			expected = ""
		}
		if !ok || turn.Spec.Runtime != "codex" || turn.Spec.Channel != "gw" || turn.Spec.Model != expected || params["launcher"] != "gw-codex" || params["agent_type"] != "codex" {
			t.Fatalf("spec lost before start: %+v", params)
		}
		if params["runtime"] != nil {
			t.Fatal("new execution runtime leaked into the legacy SDK runtime hint")
		}
	}
	pick, err := s.projectPick(t.Context(), "", "", proto.ModelPick{Launcher: proto.ExternalLauncherName("example", "old"), Runtime: "codex", Channel: "gw", Model: "default"})
	if err != nil || pick.Launcher != "gw-codex" || pick.Model != "" {
		t.Fatalf("legacy launcher overrode explicit dimensions: %+v %v", pick, err)
	}
	if _, err := s.AgentStartParams(t.Context(), AgentStartParams{Params: map[string]any{"runtime": "codex", "channel": "missing"}}); err == nil {
		t.Fatal("unknown channel silently fell back")
	}
}

func TestDiscoveryBoundsExpandedEffortMetadata(t *testing.T) {
	var raw discoveredModel
	body := fmt.Sprintf(`{"id":"model","effort":{"levels":["high","xhigh"],"via":"model_suffix","suffix_format":%q}}`, strings.Repeat("{id}", proto.MaxModelIDLen))
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		t.Fatal(err)
	}
	m := raw.model()
	if m.EffortWire == nil || len(m.EffortWire.Map) != 0 {
		t.Fatal("expanded an oversized suffix template")
	}
	raw.Effort.Suffix = "{id}-{level}"
	raw.Effort.Levels = nil
	for i := 0; i < 100; i++ {
		raw.Effort.Levels = append(raw.Effort.Levels, fmt.Sprintf("level%d", i))
	}
	if got := raw.model(); len(got.Efforts) != discoveryMaxEfforts || len(got.EffortWire.Map) != discoveryMaxEfforts {
		t.Fatal("effort metadata was not bounded")
	}
}

func TestSavedDefaultPlaceholderDoesNotReachExecutionWire(t *testing.T) {
	s, mux := launcherTestService(t)
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/channels/gw", testChannel); code != 200 {
		t.Fatal(code, raw)
	}
	params := map[string]any{"model": "default"}
	pick := s.withExecTurn(t.Context(), params, modelPick{Launcher: "gw-codex", Runtime: "codex", Channel: "gw", Model: "default"})
	if pick.Model != "" || params["model"] != nil {
		t.Fatalf("saved placeholder reached send: %+v %+v", pick, params)
	}
	params = map[string]any{"model": "default"}
	s.withBindingTurn(t.Context(), params, "gw-codex", "default", "")
	if params["model"] != nil {
		t.Fatal("legacy binding forwarded a placeholder")
	}
}

func TestLegacyClientSavePreservesPassthroughAndDiscoverWithDiscoveredModels(t *testing.T) {
	s, _ := launcherTestService(t)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[{"id":"recommended-a"},{"id":"recommended-b"}]}`)
	}))
	defer gateway.Close()

	// 1. Implicit passthrough channel gains discovered models, then an older client (ModelPolicy == nil)
	// saves it back carrying the discovered models list. It must stay passthrough, not flip to fixed.
	implicit := proto.ChannelConfig{
		Name:      "gw-implicit",
		BaseURL:   gateway.URL,
		Endpoints: []proto.ChannelEndpoint{{Protocol: proto.ProtocolOpenAIResponses}},
	}
	if err := s.saveChannel(t.Context(), implicit, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.refreshChannelModels(t.Context(), "gw-implicit", nil); err != nil {
		t.Fatal(err)
	}
	before := storedChannelNamed(t, s, "gw-implicit")
	if before.ModelPolicy == nil || before.ModelPolicy.Mode != proto.ModelPolicyPassthrough || len(before.Models) != 2 {
		t.Fatalf("after discovery = %+v", before)
	}
	legacySave := implicit
	legacySave.DisplayName = "Legacy Edit"
	legacySave.Models = before.Models
	legacySave.ModelPolicy = nil
	if err := s.saveChannel(t.Context(), legacySave, nil); err != nil {
		t.Fatal(err)
	}
	after := storedChannelNamed(t, s, "gw-implicit")
	if after.ModelPolicy == nil || after.ModelPolicy.Mode != proto.ModelPolicyPassthrough || !after.ModelPolicy.DiscoveredAt.Equal(before.ModelPolicy.DiscoveredAt) {
		t.Fatalf("legacy save flipped or cleared policy: %+v", after.ModelPolicy)
	}
	if v := s.execDecl(t.Context()).judge(proto.ExecutionSpec{Runtime: "codex", Channel: "gw-implicit", Model: "custom-unlisted"}, ""); v.blocked() {
		t.Fatalf("legacy save blocked custom passthrough model: %+v", v)
	}

	// 2. Explicit passthrough channel with custom Discover config keeps both Mode and Discover across a legacy save.
	explicit := proto.ChannelConfig{
		Name:      "gw-explicit",
		BaseURL:   gateway.URL,
		Endpoints: []proto.ChannelEndpoint{{Protocol: proto.ProtocolOpenAIResponses}},
		ModelPolicy: &proto.ModelPolicy{
			Mode:     proto.ModelPolicyPassthrough,
			Discover: &proto.ModelDiscover{Path: "/custom/models", Protocol: proto.ProtocolOpenAIResponses, Refresh: "manual"},
		},
	}
	if err := s.saveChannel(t.Context(), explicit, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.refreshChannelModels(t.Context(), "gw-explicit", nil); err != nil {
		t.Fatal(err)
	}
	beforeExp := storedChannelNamed(t, s, "gw-explicit")
	legacyExp := explicit
	legacyExp.DisplayName = "Legacy Edit 2"
	legacyExp.Models = beforeExp.Models
	legacyExp.ModelPolicy = nil
	if err := s.saveChannel(t.Context(), legacyExp, nil); err != nil {
		t.Fatal(err)
	}
	afterExp := storedChannelNamed(t, s, "gw-explicit")
	if afterExp.ModelPolicy == nil || afterExp.ModelPolicy.Mode != proto.ModelPolicyPassthrough ||
		afterExp.ModelPolicy.Discover == nil || afterExp.ModelPolicy.Discover.Path != "/custom/models" ||
		afterExp.ModelPolicy.Discover.Protocol != proto.ProtocolOpenAIResponses ||
		afterExp.ModelPolicy.Discover.Refresh != "manual" ||
		!afterExp.ModelPolicy.DiscoveredAt.Equal(beforeExp.ModelPolicy.DiscoveredAt) {
		t.Fatalf("legacy save lost explicit policy/discover: %+v", afterExp.ModelPolicy)
	}
}

func TestDiscoveryEndpointDeepSeekOfficialMessagesBase(t *testing.T) {
	cases := []struct {
		name     string
		channel  storedChannel
		expected string
	}{
		{
			name: "deepseek anthropic default path",
			channel: storedChannel{
				BaseURL:   "https://api.deepseek.com/anthropic",
				Endpoints: []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages}},
			},
			expected: "https://api.deepseek.com/models",
		},
		{
			name: "deepseek anthropic v1 default path",
			channel: storedChannel{
				BaseURL:   "https://api.deepseek.com/anthropic/v1",
				Endpoints: []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages}},
			},
			expected: "https://api.deepseek.com/models",
		},
		{
			name: "deepseek anthropic trailing slash with query",
			channel: storedChannel{
				BaseURL:     "https://api.deepseek.com/anthropic/",
				Endpoints:   []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages}},
				ModelPolicy: &proto.ModelPolicy{Mode: proto.ModelPolicyPassthrough, Discover: &proto.ModelDiscover{Path: "/v1/models?limit=50"}},
			},
			expected: "https://api.deepseek.com/models?limit=50",
		},
		{
			name: "deepseek explicit custom path stays origin-relative",
			channel: storedChannel{
				BaseURL:     "https://api.deepseek.com/anthropic",
				Endpoints:   []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages}},
				ModelPolicy: &proto.ModelPolicy{Mode: proto.ModelPolicyPassthrough, Discover: &proto.ModelDiscover{Path: "/custom/models"}},
			},
			expected: "https://api.deepseek.com/custom/models",
		},
		{
			name: "other gateway anthropic prefix stays untouched",
			channel: storedChannel{
				BaseURL:   "https://gateway.example.com/anthropic",
				Endpoints: []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages}},
			},
			expected: "https://gateway.example.com/anthropic/v1/models",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := discoveryEndpoint(tc.channel)
			if err != nil {
				t.Fatalf("discoveryEndpoint(%s): %v", tc.name, err)
			}
			if got != tc.expected {
				t.Fatalf("discoveryEndpoint(%s) = %q, want %q", tc.name, got, tc.expected)
			}
		})
	}
}

func TestStartOnWritesModelPickOnlyWithoutPurposeOrGuestTools(t *testing.T) {
	cases := []struct {
		name       string
		purpose    string
		guestTools []string
		wantPick   bool
	}{
		{name: "main conversation writes pick", wantPick: true},
		{name: "purpose conversation skips pick", purpose: purposeAgent, wantPick: false},
		{name: "guest conversation skips pick", guestTools: []string{"web_search"}, wantPick: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, f := mainChatFixture(t)
			ctx := t.Context()
			f.devices = []Device{{ID: "server", Name: "Server", Online: true, Reachable: true, ClaudeVersion: "2.1.322"}}
			_ = s.modelProviders(ctx)
			sess, err := s.startOn(ctx, "server", StartParams{
				Text:       "hello",
				Runtime:    "claude",
				Channel:    proto.NativeChannel("claude"),
				Purpose:    tc.purpose,
				GuestTools: tc.guestTools,
			}, tc.purpose == "" && tc.guestTools == nil)
			if err != nil {
				t.Fatalf("startOn: %v", err)
			}
			got, ok, err := s.readModelPick(ctx, "server", sess.SessionID)
			if err != nil {
				t.Fatalf("readModelPick: %v", err)
			}
			if tc.wantPick && (sess.ModelPick == nil || !ok || got.Runtime != "claude" || got.Channel != proto.NativeChannel("claude")) {
				t.Fatalf("expected persisted model_pick, got sess=%+v ok=%v stored=%+v", sess.ModelPick, ok, got)
			}
			if !tc.wantPick && (sess.ModelPick != nil || ok) {
				t.Fatalf("unexpected model_pick for %s: sess=%+v ok=%v stored=%+v", tc.name, sess.ModelPick, ok, got)
			}
		})
	}
}
