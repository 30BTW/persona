package agy

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/sessionhost"
)

func TestAgyCompanionStateRoundTripsAndRefusesOthers(t *testing.T) {
	blob, err := CompanionState{Instance: "agy-node-1", Socket: "/run/runtime.sock", AgyBin: "/opt/agy", PackageHash: "abc", PipeDiscovery: true}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeCompanionState(blob)
	if err != nil {
		t.Fatal(err)
	}
	if got.Schema != companionSchema || got.Instance != "agy-node-1" || got.Socket != "/run/runtime.sock" ||
		got.AgyBin != "/opt/agy" || got.PackageHash != "abc" || !got.PipeDiscovery {
		t.Fatalf("decoded %+v", got)
	}
	// Legacy v1 state without pipe_discovery decodes with PipeDiscovery == false.
	legacy, err := DecodeCompanionState([]byte(`{"schema":"` + companionSchema + `","instance":"agy-legacy","socket":"\\\\.\\pipe\\persona-runtime-0123456789abcdef"}`))
	if err != nil {
		t.Fatalf("legacy decode: %v", err)
	}
	if legacy.PipeDiscovery || legacy.Socket != `\\.\pipe\persona-runtime-0123456789abcdef` {
		t.Fatalf("legacy decoded %+v", legacy)
	}
	for name, blob := range map[string]string{
		"not json":       "{",
		"another schema": `{"schema":"persona.agy-companion/v0","instance":"agy-node-1"}`,
		"no instance":    `{"schema":"` + companionSchema + `"}`,
	} {
		if _, err := DecodeCompanionState([]byte(blob)); err == nil {
			t.Errorf("%s: decoded", name)
		}
	}
}

func TestValidRuntimePipeNameAndHandoverPipeName(t *testing.T) {
	pipe := RuntimePipePrefix + "0123456789abcdef"
	if !ValidRuntimePipeName(pipe) || !ValidRuntimePipeName(RuntimePipePrefix+strings.Repeat("f", 64)) {
		t.Fatal("valid pipe names rejected")
	}
	for _, bad := range []string{
		"",
		RuntimePipePrefix + "0123456789abcde",
		RuntimePipePrefix + strings.Repeat("a", 65),
		RuntimePipePrefix + "0123456789ABCDEF",
		RuntimePipePrefix + "0123456789abcdef\n",
		RuntimePipePrefix + "0123456789abcdef\\..\\x",
		`\\server\pipe\persona-runtime-0123456789abcdef`,
		`\\.\pipe\other-0123456789abcdef`,
	} {
		if ValidRuntimePipeName(bad) {
			t.Errorf("ValidRuntimePipeName(%q) = true, want false", bad)
		}
	}

	validBlob, err := CompanionState{Instance: "builtin-agy-1", Socket: pipe}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	unixBlob, err := CompanionState{Instance: "builtin-agy-2", Socket: "/tmp/runtime.sock"}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	got := HandoverPipeName([]sessionhost.Hosted{
		{Conv: "other", Runtime: "other-companion", AdapterBlob: validBlob},
		{Conv: "agyc-1", Runtime: CompanionRuntime, AdapterBlob: unixBlob},
		{Conv: "agyc-2", Runtime: CompanionRuntime, AdapterBlob: validBlob},
	})
	if got != pipe {
		t.Fatalf("HandoverPipeName = %q, want %q", got, pipe)
	}
	if empty := HandoverPipeName([]sessionhost.Hosted{{Conv: "agyc-1", Runtime: CompanionRuntime, AdapterBlob: unixBlob}}); empty != "" {
		t.Fatalf("HandoverPipeName on non-pipe = %q, want empty", empty)
	}
}

func TestBridgeArgsAndRuntimeEndpointEnv(t *testing.T) {
	pinned := BridgeArgs("/pkg", "/data", `\\.\pipe\persona-runtime-0123456789abcdef`, "/bin/agy", "inst-1", "/bin/personad")
	if !slices.Contains(pinned, "--socket") || !slices.Contains(pinned, `\\.\pipe\persona-runtime-0123456789abcdef`) {
		t.Fatalf("pinned args missing --socket: %v", pinned)
	}
	discovered := BridgeArgs("/pkg", "/data", "", "/bin/agy", "inst-1", "/bin/personad")
	if slices.Contains(discovered, "--socket") {
		t.Fatalf("discovery args must omit --socket: %v", discovered)
	}
	for _, want := range []string{filepath.Join("/pkg", "antigravity", "companion.mjs"), "--agy-bin", "/bin/agy", "--instance", "inst-1", "--personad-bin", "/bin/personad"} {
		if !slices.Contains(discovered, want) {
			t.Fatalf("discovery args %v missing %q", discovered, want)
		}
	}

	base := []string{"PATH=/usr/bin", "persona_runtime_socket=stale-lower", "PERSONA_RUNTIME_SOCKET=stale-upper", "Persona_Home=/old"}
	pinnedEnv := ApplyRuntimeEndpointEnv(base, "/tmp/runtime.sock", "/data", false)
	if !slices.Contains(pinnedEnv, "PERSONA_RUNTIME_SOCKET=/tmp/runtime.sock") {
		t.Fatalf("pinned env = %v", pinnedEnv)
	}
	if slices.Contains(pinnedEnv, "persona_runtime_socket=stale-lower") {
		t.Fatalf("pinned env did not deduplicate case-insensitively: %v", pinnedEnv)
	}

	discEnv := ApplyRuntimeEndpointEnv(base, `\\.\pipe\persona-runtime-0123456789abcdef`, "/data", true)
	if !slices.Contains(discEnv, "PERSONA_RUNTIME_SOCKET=") {
		t.Fatalf("discovery env must clear PERSONA_RUNTIME_SOCKET to empty: %v", discEnv)
	}
	if !slices.Contains(discEnv, "PERSONA_HOME=/data") {
		t.Fatalf("discovery env must pin PERSONA_HOME to dataDir: %v", discEnv)
	}
	for _, kv := range discEnv {
		if strings.Contains(kv, "stale-") || strings.Contains(kv, "/old") {
			t.Fatalf("discovery env retained stale override %q in %v", kv, discEnv)
		}
	}
}

func TestCompanionSocketCompatibleAndSocketWatch(t *testing.T) {
	p1 := RuntimePipePrefix + "0123456789abcdef"
	p2 := RuntimePipePrefix + "fedcba9876543210"
	if !CompanionSocketCompatible(CompanionState{Socket: p1}, p1, false) {
		t.Fatal("same socket must be compatible")
	}
	if CompanionSocketCompatible(CompanionState{Socket: p1, PipeDiscovery: false}, p2, true) {
		t.Fatal("pinned companion on mismatched pipe must not be compatible")
	}
	if CompanionSocketCompatible(CompanionState{Socket: p1, PipeDiscovery: true}, p2, false) {
		t.Fatal("discovery companion without host pipe publication must not be compatible")
	}
	if !CompanionSocketCompatible(CompanionState{Socket: p1, PipeDiscovery: true}, p2, true) {
		t.Fatal("discovery companion with host pipe publication must be compatible")
	}

	// Same socket or empty recorded socket arms no timer.
	for _, tc := range [][2]string{{p1, p1}, {"", p1}, {p1, ""}} {
		w := NewSocketWatch(tc[0], tc[1], false, false)
		defer w.Stop()
		if w.Timer() != nil || w.Connected() {
			t.Fatalf("watch(%q, %q) armed unexpectedly", tc[0], tc[1])
		}
	}

	oldStale, oldDisc := StaleSocketGrace, DiscoverySocketGrace
	StaleSocketGrace, DiscoverySocketGrace = 25*time.Millisecond, 150*time.Millisecond
	t.Cleanup(func() { StaleSocketGrace, DiscoverySocketGrace = oldStale, oldDisc })

	// Pinned mismatch fires after StaleSocketGrace.
	pinned := NewSocketWatch(p1, p2, false, true)
	defer pinned.Stop()
	if pinned.Grace() != StaleSocketGrace || pinned.Recorded() != p1 {
		t.Fatalf("pinned watch grace=%s recorded=%q", pinned.Grace(), pinned.Recorded())
	}
	select {
	case <-pinned.Timer():
	case <-time.After(time.Second):
		t.Fatal("pinned stale socket watch did not fire")
	}

	// Discovery mismatch uses DiscoverySocketGrace and cancels cleanly on Connected().
	disc := NewSocketWatch(p1, p2, true, true)
	defer disc.Stop()
	if disc.Grace() != DiscoverySocketGrace {
		t.Fatalf("discovery watch grace=%s, want %s", disc.Grace(), DiscoverySocketGrace)
	}
	if !disc.Connected() {
		t.Fatal("first Connected() on mismatched watch must return true")
	}
	if disc.Connected() || disc.Timer() != nil {
		t.Fatal("settled watch must return false on repeat Connected() and nil Timer()")
	}
}

func TestRuntimePipeHandoverFileLifecycle(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "handover")
	pipe := RuntimePipePrefix + "0123456789abcdef"
	if err := SaveRuntimePipeHandover(dir, `\\.\pipe\evil`, nil); err == nil {
		t.Fatal("accepted invalid pipe name")
	}
	if err := SaveRuntimePipeHandover(dir, pipe, func(d string) error { return os.MkdirAll(d, 0o700) }); err != nil {
		t.Fatalf("SaveRuntimePipeHandover: %v", err)
	}
	got, err := TakeRuntimePipeHandover(dir)
	if err != nil || got != pipe {
		t.Fatalf("TakeRuntimePipeHandover = (%q, %v), want (%q, nil)", got, err, pipe)
	}
	if again, err := TakeRuntimePipeHandover(dir); err != nil || again != "" {
		t.Fatalf("second TakeRuntimePipeHandover = (%q, %v), want empty", again, err)
	}
	if err := SaveRuntimePipeHandover(dir, pipe, nil); err != nil {
		t.Fatal(err)
	}
	ClearRuntimePipeHandover(dir)
	if afterClear, err := TakeRuntimePipeHandover(dir); err != nil || afterClear != "" {
		t.Fatalf("after clear = (%q, %v), want empty", afterClear, err)
	}
}
