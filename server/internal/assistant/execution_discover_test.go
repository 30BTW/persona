//go:build !assistant_shard || assistant_task

package assistant

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/proto"
)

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
	aliases := models.WithChannelAliases(nil, []models.StoredChannel{before}, s.models().RuntimeCaps(t.Context()))
	if len(aliases) == 0 {
		t.Fatal("no aliases")
	}
	proc := aliases[0].ProcRevFor(aliases[0].KeySealed)
	if code, raw := launcherCall(t, mux, "POST", "/api/v1/execution/channels/gw/refresh-models", `{}`); code != 200 {
		t.Fatal(code, raw)
	}
	after := storedChannelNamed(t, s, "gw")
	aliases = models.WithChannelAliases(nil, []models.StoredChannel{after}, s.models().RuntimeCaps(t.Context()))
	if calls != 1 || after.ModelPolicy == nil || after.ModelPolicy.DiscoveredAt.IsZero() || after.Rev() == before.Rev() || aliases[0].ProcRevFor(aliases[0].KeySealed) != proc {
		t.Fatalf("refresh changed process or missed catalog: %+v", after)
	}
	// Reading declarations, validating and projecting never refetches discovery.
	_ = s.models().ExecDecl(t.Context())
	pick, err := s.models().ProjectPick(t.Context(), "", "", proto.ModelPick{Runtime: "codex", Channel: "gw", Model: "default"})
	if err != nil || pick.Model != "" {
		t.Fatalf("projectPick forwarded placeholder: %+v %v", pick, err)
	}
	if calls != 1 {
		t.Fatal("discovery on execution")
	}
	b, _ := json.Marshal(after.View(s.models().RuntimeCaps(t.Context())))
	if strings.Contains(string(b), fakeKey) || strings.Contains(string(b), "discovered_models") {
		t.Fatal("private state in view")
	}
}

func TestProjectSpecNormalizesDefaultPlaceholder(t *testing.T) {
	d := testDecl()
	ch := d.Channels["gw"]
	ch.Models = nil
	d.Channels["gw"] = ch
	for _, launcher := range []string{"", "gw-codex", "unreported-codex"} {
		spec := proto.ExecutionSpec{Model: "default"}
		if launcher == "" {
			spec.Runtime = "codex"
			spec.Channel = "gw"
		}
		p, err := d.ProjectSpec(launcher, spec, "")
		if err != nil || p.Spec.Model != "" {
			t.Fatalf("placeholder escaped projection: %+v %v", p, err)
		}
	}
	if v := d.Resolve(proto.ExecutionSpec{Runtime: "codex", Channel: "gw", Model: "default"}, ""); v.Blocked() || v.Spec.Model != "" {
		t.Fatalf("validation: %+v", v)
	}
	ch.Models = []proto.ChannelModel{{Canonical: "default"}}
	d.Channels["gw"] = ch
	if v := d.Judge(proto.ExecutionSpec{Runtime: "codex", Channel: "gw", Model: "default"}, ""); v.Spec.Model != "default" {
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
	if before.Rev() != after.Rev() || !before.ModelPolicy.DiscoveredAt.Equal(after.ModelPolicy.DiscoveredAt) {
		t.Fatal("failure changed saved channel")
	}
	status = 200
	revision := int64(-1)
	if err := s.models().RefreshChannelModels(t.Context(), "gw", &revision); err != models.ErrChannelRevision {
		t.Fatalf("stale refresh: %v", err)
	}
	if storedChannelNamed(t, s, "gw").Rev() != before.Rev() {
		t.Fatal("stale refresh wrote")
	}
	if code, raw := launcherCall(t, mux, "POST", "/api/v1/execution/channels/missing/refresh-models", `{}`); code != 404 {
		t.Fatal(code, raw)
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
	if err := s.models().RefreshChannelModels(t.Context(), "gw", nil); err != nil {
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
			if err := s.models().SaveChannel(t.Context(), cfg, nil); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				if trigger == "refresh" {
					done <- s.models().RefreshChannelModels(t.Context(), "gw", nil)
					return
				}
				discovering := cfg
				discovering.ModelPolicy = &proto.ModelPolicy{Mode: proto.ModelPolicyPassthrough, Discover: &proto.ModelDiscover{Path: "/v1/models", Refresh: "save"}}
				done <- s.models().SaveChannel(t.Context(), discovering, nil)
			}()
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("discovery did not start")
			}
			edited := cfg
			edited.DisplayName = "Manual edit"
			saved := make(chan error, 1)
			go func() { saved <- s.models().SaveChannel(t.Context(), edited, nil) }()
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
				if err != models.ErrChannelRevision {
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
	if err := s.models().SaveChannel(t.Context(), cfg, nil); err != nil {
		t.Fatal(err)
	}
	if !storedChannelNamed(t, s, "gw").ModelPolicy.DiscoveredAt.IsZero() {
		t.Fatal("client forged a discovery timestamp")
	}
	if err := s.models().RefreshChannelModels(t.Context(), "gw", nil); err != nil {
		t.Fatal(err)
	}
	discoveredAt := storedChannelNamed(t, s, "gw").ModelPolicy.DiscoveredAt
	if err := s.models().SaveChannel(t.Context(), cfg, nil); err != nil {
		t.Fatal(err)
	}
	if !storedChannelNamed(t, s, "gw").ModelPolicy.DiscoveredAt.Equal(discoveredAt) {
		t.Fatal("client overwrote the successful timestamp")
	}
	cfg.ModelPolicy = nil // an older client does not send the policy
	if err := s.models().SaveChannel(t.Context(), cfg, nil); err != nil {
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
	if err := s.models().SaveChannel(t.Context(), cfg, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.models().RefreshChannelModels(t.Context(), "gw", nil); err != nil {
		t.Fatal(err)
	}
	c := storedChannelNamed(t, s, "gw")
	if len(c.Models) != 1 || c.ModelPolicy.Mode != proto.ModelPolicyPassthrough {
		t.Fatalf("discovery changed channel policy: %+v", c)
	}
	if v := s.models().ExecDecl(t.Context()).Judge(proto.ExecutionSpec{Runtime: "codex", Channel: "gw", Model: "custom-unlisted"}, ""); v.Blocked() {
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
	pick, err := s.models().ProjectPick(t.Context(), "", "", proto.ModelPick{Launcher: proto.ExternalLauncherName("example", "old"), Runtime: "codex", Channel: "gw", Model: "default"})
	if err != nil || pick.Launcher != "gw-codex" || pick.Model != "" {
		t.Fatalf("legacy launcher overrode explicit dimensions: %+v %v", pick, err)
	}
	if _, err := s.AgentStartParams(t.Context(), AgentStartParams{Params: map[string]any{"runtime": "codex", "channel": "missing"}}); err == nil {
		t.Fatal("unknown channel silently fell back")
	}
}

func TestSavedDefaultPlaceholderDoesNotReachExecutionWire(t *testing.T) {
	s, mux := launcherTestService(t)
	if code, raw := launcherCall(t, mux, "PUT", "/api/v1/execution/channels/gw", testChannel); code != 200 {
		t.Fatal(code, raw)
	}
	params := map[string]any{"model": "default"}
	pick := s.models().WithExecTurn(t.Context(), params, models.ModelPick{Launcher: "gw-codex", Runtime: "codex", Channel: "gw", Model: "default"})
	if pick.Model != "" || params["model"] != nil {
		t.Fatalf("saved placeholder reached send: %+v %+v", pick, params)
	}
	params = map[string]any{"model": "default"}
	s.models().WithBindingTurn(t.Context(), params, "gw-codex", "default", "")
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
	if err := s.models().SaveChannel(t.Context(), implicit, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.models().RefreshChannelModels(t.Context(), "gw-implicit", nil); err != nil {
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
	if err := s.models().SaveChannel(t.Context(), legacySave, nil); err != nil {
		t.Fatal(err)
	}
	after := storedChannelNamed(t, s, "gw-implicit")
	if after.ModelPolicy == nil || after.ModelPolicy.Mode != proto.ModelPolicyPassthrough || !after.ModelPolicy.DiscoveredAt.Equal(before.ModelPolicy.DiscoveredAt) {
		t.Fatalf("legacy save flipped or cleared policy: %+v", after.ModelPolicy)
	}
	if v := s.models().ExecDecl(t.Context()).Judge(proto.ExecutionSpec{Runtime: "codex", Channel: "gw-implicit", Model: "custom-unlisted"}, ""); v.Blocked() {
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
	if err := s.models().SaveChannel(t.Context(), explicit, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.models().RefreshChannelModels(t.Context(), "gw-explicit", nil); err != nil {
		t.Fatal(err)
	}
	beforeExp := storedChannelNamed(t, s, "gw-explicit")
	legacyExp := explicit
	legacyExp.DisplayName = "Legacy Edit 2"
	legacyExp.Models = beforeExp.Models
	legacyExp.ModelPolicy = nil
	if err := s.models().SaveChannel(t.Context(), legacyExp, nil); err != nil {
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

// A start that names a runtime and channel keeps them as the conversation's pick, under a purpose too (#26324); one under
// a purpose that names none keeps nothing and runs what its purpose says; a guest conversation keeps nothing.
func TestStartOnKeepsANamedRouteUnlessGuest(t *testing.T) {
	cases := []struct {
		name, purpose, runtime, channel string
		guestTools                      []string
		wantPick                        bool
	}{
		{name: "main conversation writes pick", runtime: "claude", channel: proto.NativeChannel("claude"), wantPick: true},
		{name: "purpose conversation keeps the route it named", purpose: models.PurposeAgent, runtime: "claude", channel: proto.NativeChannel("claude"), wantPick: true},
		{name: "purpose conversation naming none keeps none", purpose: models.PurposeAgent},
		{name: "guest conversation skips pick", runtime: "claude", channel: proto.NativeChannel("claude"), guestTools: []string{"web_search"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, f := mainChatFixture(t)
			ctx := t.Context()
			f.devices = []Device{{ID: "server", Name: "Server", Online: true, Reachable: true, ClaudeVersion: "2.1.322"}}
			_ = s.models().ModelProviders(ctx)
			sess, err := s.startOn(ctx, "server", StartParams{
				Text:       "hello",
				Runtime:    tc.runtime,
				Channel:    tc.channel,
				Purpose:    tc.purpose,
				GuestTools: tc.guestTools,
			}, tc.purpose == "" && tc.guestTools == nil)
			got, ok, readErr := s.models().ReadModelPick(ctx, "server", sess.SessionID)
			if err != nil || readErr != nil {
				t.Fatalf("startOn: %v; readModelPick: %v", err, readErr)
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
