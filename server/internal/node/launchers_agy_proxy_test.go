//go:build !node_shard || node_launcher

package node

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyProxyShellFunctionDiscoveryInBashAndZsh(t *testing.T) {
	bin := t.TempDir()
	writeScript(t, filepath.Join(bin, "agy"), "#!/bin/sh\nexit 0\n", 0o755)
	defs := `
export PATH="` + bin + `:$PATH"
agy() {
  HTTPS_PROXY=http://127.0.0.1:7890 HTTP_PROXY=http://127.0.0.1:7890 \
  ALL_PROXY=socks5://127.0.0.1:7890 NO_PROXY=localhost,127.0.0.1 \
  command agy "$@"
}
`
	for shell, run := range map[string]func(*testing.T, string, string) string{"bash": asBash, "zsh": asNode} {
		t.Run(shell, func(t *testing.T) {
			list, _, _, _, agyEnvs := mergeLaunchersWithAgyEnv(run(t, defs, launcherScript))
			rows := byName(list)
			l, ok := rows[agyAgent]
			if !ok {
				t.Fatalf("agy launcher missing from %+v", list)
			}
			if l.Source != "zshrc" || l.RuntimeFallback {
				t.Fatalf("agy launcher = %+v, want Source=zshrc RuntimeFallback=false", l)
			}
			env, ok := agyEnvs[agyAgent]
			if !ok {
				t.Fatalf("agy proxy env missing from agyEnvs=%+v", agyEnvs)
			}
			if env["HTTPS_PROXY"] != "http://127.0.0.1:7890" || env["ALL_PROXY"] != "socks5://127.0.0.1:7890" ||
				env["NO_PROXY"] != "localhost,127.0.0.1,::1" {
				t.Fatalf("agy proxy env = %+v", env)
			}
		})
	}
}

func TestBareAgyProxyFunctionRoutesAssistantToConnectedCompanion(t *testing.T) {
	proxyFunc := `agy () {
  HTTPS_PROXY=http://127.0.0.1:7890 HTTP_PROXY=http://127.0.0.1:7890 ALL_PROXY=socks5://127.0.0.1:7890 NO_PROXY=localhost,127.0.0.1 command agy "$@"
}`
	parts := []string{"", "", "", "", "", "", "", "/opt/agent/bin/agy", agyAgent, t.TempDir(), "", proxyFunc}
	ls, _, _, _, agyEnvs := mergeLaunchersWithAgyEnv(launcherBegin + strings.Join(parts, "\x1d") + launcherEnd)
	if _, ok := agyEnvs[agyAgent]; !ok {
		t.Fatalf("expected agy proxy env in agyEnvs=%+v", agyEnvs)
	}

	withShellLaunchers(t)
	launcherCache.Lock()
	launcherCache.list = ls
	launcherCache.agyEnvs = agyEnvs
	launcherCache.Unlock()

	n, hub := runtimeNode(t)
	assistantHub(hub)

	// Without a connected companion, bare agy stays terminal-only.
	if n.assistantRuntime(agyAgent) != nil {
		t.Fatal("bare agy proxy wrapper must not resolve an assistant runtime while companion is disconnected")
	}

	hello := assistantRuntimeHello()
	hello["runtime"], hello["agent"], hello["launcher"] = agyAgent, agyAgent, agyAgent
	hello["caps"].(map[string]any)["models"] = true
	hello["caps"].(map[string]any)["supervision_policy"] = true
	hello["launchers"] = []map[string]any{{
		"name":   agyAgent,
		"agent":  agyAgent,
		"model":  "agy-default-model",
		"models": []map[string]any{{"id": "agy-default-model"}},
	}}
	host := dialRuntime(t, n, hello)
	var modelsCalls []map[string]any
	host.answer = func(method string, raw json.RawMessage) (any, error) {
		switch method {
		case "launchers.models":
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			modelsCalls = append(modelsCalls, p)
			return map[string]any{"agent": agyAgent, "models": []map[string]any{{"id": "agy-proxy-model"}}}, nil
		case "session.start":
			return map[string]any{"session": map[string]any{"session_id": "agy-proxy-chat", "cwd": n.home, "status": "idle"}}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	}

	raw, err := nodeCall(t, n, "launchers.list", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var listed struct{ Launchers []proto.Launcher }
	if err := json.Unmarshal(raw, &listed); err != nil {
		t.Fatal(err)
	}
	got := byName(listed.Launchers)[agyAgent]
	if got.Source != "zshrc" || got.RuntimeFallback {
		t.Fatalf("agy = %+v, want Source=zshrc RuntimeFallback=false (terminal starts stay on shell function)", got)
	}
	if !got.Assistant || !got.SupervisionPolicy || !proto.LauncherSupervisionPolicy(got) {
		t.Fatalf("agy = %+v, want Assistant=true and SupervisionPolicy=true while capable companion is connected", got)
	}
	if got.BuiltinCompanion {
		t.Fatalf("agy = %+v, want BuiltinCompanion=false on shell wrapper", got)
	}
	if got.Model != "agy-default-model" {
		t.Fatalf("agy.Model = %q, want companion default model carried over", got.Model)
	}
	// Terminal Agent starts keep using the shell function; Assistant routes to the connected companion.
	if n.runtimeOf(agyAgent) != nil {
		t.Fatal("runtimeOf(agy) != nil; terminal starts must stay on the shell wrapper")
	}
	companion := n.assistantRuntime(agyAgent)
	if companion == nil {
		t.Fatal("assistantRuntime(agy) = nil, want connected agy companion")
	}
	ch, err := n.agyChannelForRuntime(t.Context(), companion, agyAgent)
	if err != nil || ch == nil || ch.ID != agyAgent || ch.AuthMode != "oauth" ||
		ch.Env["HTTPS_PROXY"] != "http://127.0.0.1:7890" || ch.Env["NO_PROXY"] != "localhost,127.0.0.1,::1" {
		t.Fatalf("agyChannelForRuntime(agy) = (%+v, %v)", ch, err)
	}

	// Assistant model discovery & send deliver the validated proxy channel spec to the companion.
	modelsRaw, err := nodeCall(t, n, "launchers.models", map[string]any{"name": agyAgent, "purpose": "assistant"})
	if err != nil || !strings.Contains(string(modelsRaw), `"id":"agy-proxy-model"`) {
		t.Fatalf("launchers.models(agy) = %s, %v", modelsRaw, err)
	}
	if len(modelsCalls) != 1 || modelsCalls[0]["launcher"] != agyAgent {
		t.Fatalf("companion launchers.models calls = %+v", modelsCalls)
	}
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{
		"launcher": agyAgent,
		"cwd":      filepath.Join(n.home, ".persona", "assistant"),
		"text":     "hello via proxy wrapper",
		"model":    "agy-proxy-model",
	}); err != nil {
		t.Fatal(err)
	}
	if len(host.got("session.start")) != 1 || len(host.got("session.send")) != 1 {
		t.Fatalf("expected runtime session.start + session.send, got start=%d send=%d", len(host.got("session.start")), len(host.got("session.send")))
	}
	var start map[string]any
	_ = json.Unmarshal(host.got("session.start")[0], &start)
	startCh, _ := start["channel"].(map[string]any)
	startEnv, _ := startCh["env"].(map[string]any)
	if start["assistant"] != true || startCh["id"] != agyAgent || startEnv["HTTPS_PROXY"] != "http://127.0.0.1:7890" {
		t.Fatalf("session.start params = %+v", start)
	}
}
