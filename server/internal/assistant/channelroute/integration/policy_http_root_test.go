//go:build !assistant_shard || assistant_channels_ext

package integration

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/channel"
)

func policyChannelService(t *testing.T) (*assistant.Service, *platformtest.MemStore) {
	t.Helper()
	store := &platformtest.MemStore{}
	hub := &channelHub{}
	hub.channelViews(
		channel.View{
			ID: "examplechat", Name: "Example Chat", Kind: channel.KindIM, Source: channel.SourcePlugin,
			Installed: true, Enabled: true, State: channel.StateConnected,
			Capabilities: channel.Capabilities{Threads: true, Asks: channel.AsksText},
		},
		channel.View{
			ID: channel.Feishu, Name: "Lark bot", Kind: channel.KindIM, Source: channel.SourceBuiltin,
			Installed: true, Enabled: true, State: channel.StateConnected,
			Capabilities: channel.Capabilities{Threads: true},
		},
	)
	return newChannelServiceWithStore(t, hub, store), store
}

func getPolicyDetail(t *testing.T, s *assistant.Service, id string) channel.Detail {
	t.Helper()
	rec := channelRequest(t, s, http.MethodGet, "/api/v1/channels/"+id, "full", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", id, rec.Code, rec.Body.String())
	}
	var d channel.Detail
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return d
}

func putPolicy(t *testing.T, s *assistant.Service, id, body string) (int, channel.Detail) {
	t.Helper()
	rec := channelRequest(t, s, http.MethodPut, "/api/v1/channels/"+id, "full", body)
	var d channel.Detail
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
			t.Fatalf("decode PUT body: %v", err)
		}
	}
	return rec.Code, d
}

func TestPolicyFieldsProjectFromLegacyModeWithoutChangingRevision(t *testing.T) {
	s, _ := policyChannelService(t)

	// Default suggestion is per_topic for thread-capable plugins; the view projects topic/target.
	d := getPolicyDetail(t, s, "examplechat")
	if d.PrivatePolicy != channel.PrivatePolicyTarget() || d.GroupPolicy != channel.GroupPolicyTopic() {
		t.Fatalf("default projection = %q/%q, want target/topic", d.PrivatePolicy, d.GroupPolicy)
	}
	revision := d.Revision

	// An explicit legacy mode projects the matching orthogonal pair and keeps the revision stable on GET.
	status, d := putPolicy(t, s, "examplechat", `{"thread_mode":"per_chat_and_topic"}`)
	if status != http.StatusOK {
		t.Fatalf("legacy PUT: %d", status)
	}
	if d.PrivatePolicy != channel.PrivatePolicyPerChat() || d.GroupPolicy != channel.GroupPolicyHybrid() {
		t.Fatalf("legacy PUT projection = %q/%q", d.PrivatePolicy, d.GroupPolicy)
	}
	if d.Revision == "" || d.Revision == revision {
		t.Fatalf("revision should advance on write: before=%q after=%q", revision, d.Revision)
	}
	if again := getPolicyDetail(t, s, "examplechat"); again.Revision != d.Revision {
		t.Fatalf("GET revision changed without a write: %q vs %q", again.Revision, d.Revision)
	}
}

func TestPolicyDetailCompletesSavedPartialSettings(t *testing.T) {
	s, store := policyChannelService(t)
	const saved = `{"examplechat":{"thread_mode":"per_group_and_topic","group_policy":"message"}}`
	if err := store.PutSetting(t.Context(), "channels", json.RawMessage(saved)); err != nil {
		t.Fatal(err)
	}
	d := getPolicyDetail(t, s, "examplechat")
	if d.PrivatePolicy != channel.PrivatePolicyTarget() || d.GroupPolicy != channel.GroupPolicyMessage() {
		t.Fatalf("partial settings projected to %q/%q, want target/message", d.PrivatePolicy, d.GroupPolicy)
	}
	if again := getPolicyDetail(t, s, "examplechat"); again.Revision != d.Revision {
		t.Fatalf("reading projected settings changed the revision: %q to %q", d.Revision, again.Revision)
	}
	var raw json.RawMessage
	if _, err := store.Setting(t.Context(), "channels", &raw); err != nil || string(raw) != saved {
		t.Fatalf("reading projected settings changed storage: %s (%v)", raw, err)
	}
}

func TestPolicyPartialPutKeepsOtherPolicyVisible(t *testing.T) {
	s, _ := policyChannelService(t)

	for _, step := range []struct {
		body    string
		private channel.PrivatePolicy
		group   channel.GroupPolicy
		mode    channel.ThreadMode
	}{
		{`{"thread_mode":"per_chat_and_topic"}`, channel.PrivatePolicyPerChat(), channel.GroupPolicyHybrid(), channel.ThreadModePerChatAndTopic},
		{`{"group_policy":"topic"}`, channel.PrivatePolicyPerChat(), channel.GroupPolicyTopic(), channel.ThreadModePerChatAndTopic},
		{`{"private_policy":"target"}`, channel.PrivatePolicyTarget(), channel.GroupPolicyTopic(), channel.ThreadModePerTopic},
	} {
		status, updated := putPolicy(t, s, "examplechat", step.body)
		if status != http.StatusOK {
			t.Fatalf("PUT %s: %d", step.body, status)
		}
		current := getPolicyDetail(t, s, "examplechat")
		for _, d := range []channel.Detail{updated, current} {
			if d.PrivatePolicy != step.private || d.GroupPolicy != step.group || d.ThreadMode != step.mode {
				t.Fatalf("after PUT %s: routing = %q/%q (%q), want %q/%q (%q)",
					step.body, d.PrivatePolicy, d.GroupPolicy, d.ThreadMode, step.private, step.group, step.mode)
			}
		}
		if current.Revision != updated.Revision {
			t.Fatalf("GET revision = %q, want PUT revision %q", current.Revision, updated.Revision)
		}
	}
}

func TestPolicyWriteAndLegacyWriteAreMutuallyExclusive(t *testing.T) {
	s, _ := policyChannelService(t)

	status, d := putPolicy(t, s, "examplechat",
		`{"private_policy":"per_chat","group_policy":"message","group_overrides":[{"chat_id":"oc_a","group_policy":"shared"},{"chat_id":"oc_b","group_policy":"topic"}]}`)
	if status != http.StatusOK {
		t.Fatalf("policy PUT: %d", status)
	}
	if d.ThreadMode != channel.ThreadModePerChatAndTopic {
		t.Fatalf("projected thread_mode = %q, want per_chat_and_topic", d.ThreadMode)
	}
	if d.PrivatePolicy != channel.PrivatePolicyPerChat() || d.GroupPolicy != channel.GroupPolicyMessage() {
		t.Fatalf("policy fields = %q/%q", d.PrivatePolicy, d.GroupPolicy)
	}
	if got := d.GroupOverrides; len(got) != 2 || got[0].ChatID() != "oc_a" || got[1].ChatID() != "oc_b" {
		t.Fatalf("overrides = %+v, want sorted oc_a, oc_b", got)
	}
	if d.TargetOverride == nil || d.TargetOverride.Mode != channel.TargetOverrideGroupsAndTopics {
		t.Fatalf("target_override = %+v, want groups_and_topics", d.TargetOverride)
	}

	// A legacy enum write clears the additive policy; the view still projects it for display.
	status, d = putPolicy(t, s, "examplechat", `{"thread_mode":"channel_default"}`)
	if status != http.StatusOK {
		t.Fatalf("legacy clear PUT: %d", status)
	}
	if d.ThreadMode != channel.ThreadModeChannelDefault {
		t.Fatalf("thread_mode = %q", d.ThreadMode)
	}
	// The stored additive fields are gone, so GET projection comes from the legacy default.
	if got := getPolicyDetail(t, s, "examplechat"); got.GroupPolicy != channel.GroupPolicyDefault() ||
		len(got.GroupOverrides) != 0 {
		t.Fatalf("after legacy clear: policy=%q overrides=%+v", got.GroupPolicy, got.GroupOverrides)
	}
}

func TestPolicyOverridesValidationAndCanonicalization(t *testing.T) {
	s, _ := policyChannelService(t)

	for _, body := range []string{
		`{"group_overrides":[{"chat_id":"  ","group_policy":"hybrid"}]}`,
		`{"group_overrides":[{"chat_id":"oc_x","group_policy":"nope"}]}`,
		`{"private_policy":"nope"}`,
		`{"group_policy":"nope"}`,
		`{"group_overrides":[{"chat_id":"` + strings.Repeat("x", 257) + `","group_policy":"hybrid"}]}`,
	} {
		if status, _ := putPolicy(t, s, "examplechat", body); status != http.StatusBadRequest {
			t.Errorf("body %s: status=%d, want 400", body, status)
		}
	}

	// Duplicate chat collapses to the last entry; whitespace trimmed; order canonicalized on read.
	status, d := putPolicy(t, s, "examplechat",
		`{"group_policy":"shared","group_overrides":[
			{"chat_id":"oc_b","group_policy":"topic"},
			{"chat_id":" oc_a ","group_policy":"default"},
			{"chat_id":"oc_b","group_policy":"hybrid"}]}`)
	if status != http.StatusOK {
		t.Fatalf("canonical PUT: %d", status)
	}
	want := []struct {
		chat   string
		policy channel.GroupPolicy
	}{
		{"oc_a", channel.GroupPolicyDefault()},
		{"oc_b", channel.GroupPolicyHybrid()},
	}
	if len(d.GroupOverrides) != 2 {
		t.Fatalf("overrides len = %d, want 2: %+v", len(d.GroupOverrides), d.GroupOverrides)
	}
	for i, w := range want {
		if d.GroupOverrides[i].ChatID() != w.chat || d.GroupOverrides[i].GroupPolicy() != w.policy {
			t.Fatalf("override %d = %+v, want %+v", i, d.GroupOverrides[i], w)
		}
	}
}

func TestPolicyFieldsRejectedOnBuiltinFeishu(t *testing.T) {
	s, _ := policyChannelService(t)
	for _, body := range []string{
		`{"private_policy":"target"}`,
		`{"group_policy":"shared"}`,
		`{"group_overrides":[]}`,
	} {
		if status, _ := putPolicy(t, s, channel.Feishu, body); status != http.StatusBadRequest {
			t.Errorf("feishu %s: status=%d, want 400", body, status)
		}
	}
}

func TestPolicyTargetOverridePrecedenceOverTransportHint(t *testing.T) {
	hub := &channelHub{}
	hub.setChannels(map[string]any{
		"channels": []channel.View{{
			ID: "examplechat", Name: "Example Chat", Kind: channel.KindIM, Source: channel.SourcePlugin,
			Installed: true, Enabled: true, State: channel.StateConnected,
			Capabilities: channel.Capabilities{Threads: true},
		}},
		"target_overrides": map[string]*channel.TargetOverride{
			"examplechat": {Mode: channel.TargetOverrideThreads},
		},
	})
	s := newChannelService(t, hub)

	if status, _ := putPolicy(t, s, "examplechat", `{"group_policy":"default","private_policy":"target"}`); status != http.StatusOK {
		t.Fatalf("default policy PUT failed: %d", status)
	}
	d := getPolicyDetail(t, s, "examplechat")
	// Explicit default policy clears the transport hint (legacy channel_default semantics).
	if d.TargetOverride != nil {
		t.Fatalf("target_override = %+v, want nil", d.TargetOverride)
	}
}
