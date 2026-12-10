//go:build !assistant_shard || assistant_launcher

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func launcherListCalls(f *fakeHub) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.launcherListParams...)
}

func TestTaskBaselineUsesOnlyConfiguredRemoteFallback(t *testing.T) {
	fastLauncherBudget(t)
	f := newFakeHub().withMachine()
	f.sessions["remote"] = nil
	f.zshrc = map[string][]proto.Launcher{
		"server": {{Name: "main", Source: "zshrc"}},
		"remote": {{Name: "remote", Source: "zshrc"}},
	}
	s := newTestService(t, f)
	setModel(t, s, "assistant", ModelBinding{Provider: "launcher.main", Model: "selected-model"})
	f.hello.Models.LauncherRecovery = map[string]LauncherRecovery{
		"remote": {WaitSeconds: 1},
	}
	if got, err := s.schedule().TaskModelBaseline(context.Background(), "remote"); err != nil || got.Provider != "launcher.main" {
		t.Fatalf("unconfigured remote fallback: %+v, err %v", got, err)
	}
	f.hello.Models.LauncherRecovery = map[string]LauncherRecovery{
		"remote": {WaitSeconds: 1, Fallbacks: map[string][]string{"main": {"remote"}}},
	}
	if got, err := s.schedule().TaskModelBaseline(context.Background(), "remote"); err != nil || got.Provider != "launcher.remote" {
		t.Fatalf("configured remote fallback: %+v, err %v", got, err)
	}
	refreshes := 0
	for _, call := range launcherListCalls(f) {
		if call["refresh"] == true {
			refreshes++
		}
	}
	if refreshes == 0 {
		t.Fatal("a remote fallback was selected without fresh discovery")
	}
}

func TestTaskBaselineWaitsForRemoteLauncherRecovery(t *testing.T) {
	fastLauncherRecovery(t)
	productionWait(t, launcherRecoverySecond)
	f := newFakeHub().withMachine()
	f.sessions["remote"] = nil
	f.zshrc = map[string][]proto.Launcher{
		"server": {{Name: "main", Source: "zshrc"}},
		"remote": {{Name: "remote", Source: "zshrc"}},
	}
	s := newTestService(t, f)
	setModel(t, s, "assistant", ModelBinding{Provider: "launcher.main", Model: "selected-model"})
	f.hello.Models.LauncherRecovery = map[string]LauncherRecovery{
		"remote": {WaitSeconds: 1, Fallbacks: map[string][]string{"main": {"remote"}}},
	}
	type result struct {
		binding ModelBinding
		err     error
	}
	done := make(chan result, 1)
	go func() {
		binding, err := s.schedule().TaskModelBaseline(context.Background(), "remote")
		done <- result{binding: binding, err: err}
	}()
	waitFor(t, "a fresh remote launcher read", func() bool {
		for _, call := range launcherListCalls(f) {
			if call["refresh"] == true {
				return true
			}
		}
		return false
	})
	f.mu.Lock()
	f.zshrc["remote"] = []proto.Launcher{{Name: "main", Source: "zshrc"}, {Name: "remote", Source: "zshrc"}}
	f.mu.Unlock()
	select {
	case got := <-done:
		if got.err != nil || got.binding.Provider != "launcher.main" {
			t.Fatalf("remote recovery was replaced by its configured fallback: %+v, err %v", got.binding, got.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("remote launcher recovery did not finish")
	}
}

func TestStartOnMissingLauncherUsesRecoveryInsteadOfDefault(t *testing.T) {
	fastLauncherRecovery(t)
	s, f := kindFixture(t)
	setModel(t, s, "assistant", ModelBinding{Provider: "launcher.claude", Model: "claude-opus-5-5"})
	setLauncherRecovery(f, 1, map[string][]string{"wrap": {"custom-b"}})
	f.launcherList = []proto.Launcher{{Name: "cx", Agent: "codex"}, {Name: "custom-b"}}
	f.agentModels["custom-b"] = []proto.AgentModel{{ID: "claude-opus-5-5"}}
	_, err := s.startOn(context.Background(), "server", StartParams{Text: "hi", Launcher: "wrap", Model: "claude-opus-5-5"}, false)
	if err != nil {
		t.Fatalf("start with configured recovery: %v", err)
	}
	if f.sent() != 1 || f.sends[0]["launcher"] != "custom-b" || f.sends[0]["model"] != "claude-opus-5-5" {
		t.Fatalf("start bypassed the original launcher's recovery: %v", f.sends)
	}
}

func TestSideConversationMissingLauncherUsesRecoveryInsteadOfDefault(t *testing.T) {
	fastLauncherRecovery(t)
	s, f := kindFixture(t)
	setModel(t, s, "assistant", ModelBinding{Provider: "launcher.claude", Model: "claude-opus-5-5"})
	setLauncherRecovery(f, 1, map[string][]string{"wrap": {"custom-b"}})
	f.launcherList = []proto.Launcher{{Name: "cx", Agent: "codex"}, {Name: "custom-b"}}
	f.agentModels["custom-b"] = []proto.AgentModel{{ID: "claude-opus-5-5"}}
	f.setSessions("server", proto.Session{SessionID: "side", Launcher: "wrap", Model: "claude-opus-5-5", Assistant: true})
	p, err := s.SendParams(context.Background(), SendParams{MachineID: "server", SessionID: "side", Params: map[string]any{"text": "hi"}})
	if err != nil || p["launcher"] != "custom-b" || p["model"] != "claude-opus-5-5" {
		t.Fatalf("side conversation bypassed recovery: %v, %v", p, err)
	}
}

func TestSideConversationMissingLauncherWithoutFallbackDoesNotSend(t *testing.T) {
	fastLauncherRecovery(t)
	s, f := kindFixture(t)
	setModel(t, s, "assistant", ModelBinding{Provider: "launcher.claude", Model: "claude-opus-5-5"})
	setLauncherRecovery(f, 1, nil)
	f.launcherList = []proto.Launcher{{Name: "cx", Agent: "codex"}, {Name: "custom-b"}}
	f.setSessions("server", proto.Session{SessionID: "side", Launcher: "wrap", Model: "claude-opus-5-5", Assistant: true})
	_, err := s.SendParams(context.Background(), SendParams{MachineID: "server", SessionID: "side", Params: map[string]any{"text": "hi"}})
	if err == nil || !strings.Contains(err.Error(), "wrap") || f.sent() != 0 {
		t.Fatalf("unapproved default was used: err %v, sends %v", err, f.sends)
	}
}
