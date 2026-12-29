package modelswitch

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// GatewayModelArgsFor rewrites --model tier aliases for a managed provider
// behind a gateway (#10365). The launch's last guard does the same to what
// reaches `personad launch`.
func TestGatewayModelArgsFor(t *testing.T) {
	const gw = "https://gw.example.com"
	withTiers := proto.ManagedLauncher{Name: "gw", BaseURL: gw, Model: "route/claude-opus-5-5", HaikuModel: "small", OpusModel: "opus"}
	none := proto.ManagedLauncher{Name: "none", BaseURL: gw, Model: "opus"}
	anthropic := proto.ManagedLauncher{Name: "a", Kind: "api", APIKey: "sk-test-k"}
	env := envList(providerEnv(withTiers, "", "", false))
	warned := []string{}
	warn := func(m string) { warned = append(warned, m) }
	if got := GatewayModelArgsFor([]string{"-p", "--model", "haiku", "--model=opus", "--", "--model", "opus"}, env, false, warn); !slices.Equal(got,
		[]string{"-p", "--model", "small", "--model=route/claude-opus-5-5", "--", "--model", "opus"}) || len(warned) != 0 {
		t.Errorf("mapped: %q, warned %q", got, warned)
	}
	if got := GatewayModelArgsFor([]string{"--model", "opus[1m]", "--model=opusplan[1m]"}, env, false, warn); !slices.Equal(got,
		[]string{"--model", "route/claude-opus-5-5[1m]", "--model=route/claude-opus-5-5[1m]"}) || len(warned) != 0 {
		t.Errorf("[1m] mapped: %q, warned %q", got, warned)
	}
	if got := GatewayModelArgsFor([]string{"--resume", "x", "--model", "opus", "-p"}, envList(providerEnv(none, "", "", false)), false, warn); !slices.Equal(got,
		[]string{"--resume", "x", "-p"}) || len(warned) != 1 || !strings.Contains(warned[0], "opus") {
		t.Errorf("dropped: %q, warned %q", got, warned)
	}
	if args := []string{"--model", "opus"}; !slices.Equal(GatewayModelArgsFor(args, envList(providerEnv(anthropic, "", "", false)), false, warn), args) ||
		!slices.Equal(GatewayModelArgsFor(args, nil, false, warn), args) {
		t.Error("Anthropic's own API, or an older node's answer without a Base URL, keeps the alias")
	}
}
