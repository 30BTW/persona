//go:build !persona_without_engines_extra && !persona_core_only

package node

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/node/engineport"
	"github.com/nwverse/persona/server/internal/proto"
)

func init() { want = append(want, "engines-extra") }

func TestExtraEngineDrivers(t *testing.T) {
	drivers, on := engineport.Get(moduleswitch.Set{})
	if !on || drivers.Lookup(host.Herdr) != nil {
		t.Fatal("the extra drivers must be present and must not own core hosts")
	}
	for _, kind := range []string{host.Tern, host.Rex} {
		driver := drivers.Lookup(kind)
		if driver == nil {
			t.Fatalf("missing %s driver", kind)
		}
		opened := driver.Host(nil)
		_, launches := opened.(host.Launcher)
		_, watches := opened.(host.Watcher)
		if !launches || !watches || opened.Kind() != kind || opened == driver.Host(nil) {
			t.Errorf("%s: expected a fresh launcher and watcher, got %T", kind, opened)
		}
	}
}

func TestExtraEngineProbes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test CLIs use a POSIX shell")
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	drivers, _ := engineport.Get(moduleswitch.Set{})
	for _, test := range []struct {
		row    proto.Engine
		script string
	}{
		{proto.Engine{ID: "tern", Name: "Tern", Available: true, Version: "0.9.13"}, `case "$1" in
--version) echo 'tern 0.9.13' ;;
inspect) echo '{}' ;;
*) exit 1 ;;
esac`},
		{proto.Engine{ID: "rex", Name: "Rex", Available: true, Version: "0.1.0"}, `case "$*" in
version) echo 'rex 0.1.0' ;;
"--autostart=false api call server.status") echo '{}' ;;
*) exit 1 ;;
esac`},
	} {
		if err := os.WriteFile(filepath.Join(bin, test.row.ID), []byte("#!/bin/sh\n"+test.script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if got := drivers.Lookup(test.row.ID).Probe(t.Context()); got != test.row {
			t.Errorf("probe = %+v, want %+v", got, test.row)
		}
	}
}
