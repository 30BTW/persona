package httpauth_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

type restartMachine struct {
	ID   string
	Name string
	Kind string
}

func TestPendingRestartDiffsDiskAndRunningFacts(t *testing.T) {
	machine := func(id, kind string) httpauth.RestartMachine[restartMachine] {
		return httpauth.RestartMachine[restartMachine]{ID: id, Config: restartMachine{ID: id, Kind: kind}}
	}
	public := func(machines ...httpauth.RestartMachine[restartMachine]) httpauth.RestartConfig[restartMachine] {
		return httpauth.RestartConfig[restartMachine]{Machines: machines, AdvertiseIPv6: boolPtr(true), AdvertiseLAN: boolPtr(true)}
	}
	presence := func(id string) httpauth.MachinePresence {
		return httpauth.MachinePresence{Known: func() bool { return true }}
	}

	t.Run("same configuration needs no restart", func(t *testing.T) {
		running := public(machine("a", "ssh"))
		got := httpauth.PendingRestart("en", running, running, presence)
		if got.Required || len(got.Reasons) != 0 {
			t.Fatalf("same: %+v", got)
		}
	})

	t.Run("added changed and removed computers each say why", func(t *testing.T) {
		disk := public(machine("added", "link"), machine("changed", "ssh"), machine("kept", "link"))
		running := public(machine("changed", "link"), machine("gone", "ssh"), machine("kept", "link"))
		got := httpauth.PendingRestart("en", disk, running, presence)
		if !got.Required || len(got.Reasons) != 3 {
			t.Fatalf("got %+v, want add/change/remove", got)
		}
	})

	t.Run("a manager-kept or already-forgotten removal is not pending", func(t *testing.T) {
		disk := public()
		running := public(machine("kept", "ssh"), machine("forgotten", "ssh"))
		presence = func(id string) httpauth.MachinePresence {
			return httpauth.MachinePresence{
				KeptByManager: id == "kept",
				Known:         func() bool { return id == "kept" },
			}
		}
		got := httpauth.PendingRestart("en", disk, running, presence)
		if got.Required {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("listener public url tls and advertise changes are separate reasons", func(t *testing.T) {
		base := public()
		for _, change := range []func(*httpauth.RestartConfig[restartMachine]){
			func(c *httpauth.RestartConfig[restartMachine]) { c.Listen = ":1" },
			func(c *httpauth.RestartConfig[restartMachine]) { c.PublicURL = "https://hub.example.com" },
			func(c *httpauth.RestartConfig[restartMachine]) { c.CertFile = "new.pem" },
			func(c *httpauth.RestartConfig[restartMachine]) { c.Advertise = []string{"https://hub.example.com"} },
			func(c *httpauth.RestartConfig[restartMachine]) { c.AdvertiseIPv6 = boolPtr(false) },
			func(c *httpauth.RestartConfig[restartMachine]) { c.AdvertiseLAN = boolPtr(false) },
		} {
			disk := base
			change(&disk)
			got := httpauth.PendingRestart("en", disk, base, presence)
			if !got.Required || len(got.Reasons) != 1 {
				t.Fatalf("change %+v: %+v", disk, got)
			}
		}
	})
}

func boolPtr(v bool) *bool { return &v }
