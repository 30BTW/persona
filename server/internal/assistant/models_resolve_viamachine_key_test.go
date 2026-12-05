package assistant

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// #23745: an API launcher routed through another machine must present that
// machine's own key override when building the request config, instead of
// opening the launcher's global key with an empty machine.
func TestAPIConfigRoutedViaMachineSelectsMachineKey(t *testing.T) {
	s, _, _ := modelService(t)
	ctx := context.Background()

	globalSealed := sealedKey(t, s, "global-account-key")
	m1Sealed := sealedKey(t, s, "machine-m1-key")
	m2Sealed := sealedKey(t, s, "machine-m2-key")

	putLaunchers(t, s, storedLauncher{
		KeySealed:  globalSealed,
		ViaMachine: "m2",
		ManagedLauncher: proto.ManagedLauncher{
			Name:    "gw",
			Kind:    "api",
			API:     "messages",
			BaseURL: "https://gw.example.com",
			Model:   "m",
		},
	})
	putMachineKeys(t, s,
		machineKey{Launcher: "gw", Machine: "m1", KeySealed: m1Sealed},
		machineKey{Launcher: "gw", Machine: "m2", KeySealed: m2Sealed},
	)

	cfg, err := s.apiConfig(ctx, ModelBinding{Provider: "launcher.gw"})
	if err != nil {
		t.Fatalf("apiConfig: %v", err)
	}
	if cfg.ViaMachine != "m2" {
		t.Fatalf("ViaMachine = %q, want m2", cfg.ViaMachine)
	}
	if cfg.APIKey != "machine-m2-key" {
		t.Fatalf("APIKey = %q, want the routed machine's m2 key; the launcher global key must not be used", cfg.APIKey)
	}
}

// Unrouted launchers keep the manager's own read path: the launcher global
// key opened with no machine, even when per-computer keys exist.
func TestAPIConfigUnroutedKeepsGlobalKey(t *testing.T) {
	s, _, _ := modelService(t)
	ctx := context.Background()

	globalSealed := sealedKey(t, s, "global-account-key")
	m2Sealed := sealedKey(t, s, "machine-m2-key")

	putLaunchers(t, s, storedLauncher{
		KeySealed: globalSealed,
		ManagedLauncher: proto.ManagedLauncher{
			Name:    "direct",
			Kind:    "api",
			API:     "messages",
			BaseURL: "https://direct.example.com",
			Model:   "m",
		},
	})
	putMachineKeys(t, s, machineKey{Launcher: "direct", Machine: "m2", KeySealed: m2Sealed})

	cfg, err := s.apiConfig(ctx, ModelBinding{Provider: "launcher.direct"})
	if err != nil {
		t.Fatalf("apiConfig: %v", err)
	}
	if cfg.APIKey != "global-account-key" {
		t.Fatalf("unrouted APIKey = %q, want the launcher global key", cfg.APIKey)
	}
}

// A routed machine without its own per-computer key falls back to the
// launcher global key, matching keySealedFor's precedence.
func TestAPIConfigRoutedMachineWithoutKeyFallsBackToGlobal(t *testing.T) {
	s, _, _ := modelService(t)
	ctx := context.Background()

	globalSealed := sealedKey(t, s, "global-account-key")
	m1Sealed := sealedKey(t, s, "machine-m1-key")

	putLaunchers(t, s, storedLauncher{
		KeySealed:  globalSealed,
		ViaMachine: "m9",
		ManagedLauncher: proto.ManagedLauncher{
			Name:    "gw",
			Kind:    "api",
			API:     "messages",
			BaseURL: "https://gw.example.com",
			Model:   "m",
		},
	})
	putMachineKeys(t, s, machineKey{Launcher: "gw", Machine: "m1", KeySealed: m1Sealed})

	cfg, err := s.apiConfig(ctx, ModelBinding{Provider: "launcher.gw"})
	if err != nil {
		t.Fatalf("apiConfig: %v", err)
	}
	if cfg.APIKey != "global-account-key" {
		t.Fatalf("APIKey = %q, want the global key fallback for machine m9 without a per-machine key", cfg.APIKey)
	}
}
