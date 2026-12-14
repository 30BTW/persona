//go:build !persona_without_engines_extra && !persona_core_only

package node

import (
	"context"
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
	if !on {
		t.Fatal("missing extra drivers")
	}
	for _, kind := range proto.EngineHostIDs {
		driver := drivers.Lookup(kind)
		if kind != host.Tern && kind != host.Rex {
			if driver != nil {
				t.Errorf("extra driver registered for core engine %q", kind)
			}
			continue
		}
		if driver == nil || driver.Kind() != kind {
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

func TestExtraEngineProviderConflict(t *testing.T) {
	drivers, _ := engineport.Get(moduleswitch.Set{})
	defer func() {
		if got := recover(); got != "moduleswitch: port node/engineport provided twice" {
			t.Fatalf("second provider: %v", got)
		}
		current, on := engineport.Get(moduleswitch.Set{})
		if !on || current.Lookup(host.Rex) == nil || current.Lookup(host.Tern) == nil {
			t.Fatal("the rejected provider displaced a registered driver")
		}
	}()
	engineport.Provide("another", drivers.Lookup(host.Tern))
}

func TestExtraEngineProbeAndLaunch(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test CLIs use a POSIX shell")
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	drivers, _ := engineport.Get(moduleswitch.Set{})
	for _, test := range []struct {
		row         proto.Engine
		pane        string
		wantActions string
		script      string
	}{
		{proto.Engine{ID: "tern", Name: "Tern", Version: "0.9.13"}, "tern:9", "create\nrun\n", `case "$*" in
--version) echo 'tern 0.9.13' ;;
"inspect --window  --json") [ "$DOWN" = 1 ] && exit 1; echo '{}' ;;
"new --window  session app --cwd /work/app --json") echo create >> "$ACTIONS"; echo '{"session":7,"tab":8,"block":9}' ;;
"run --window  9 agent") echo run >> "$ACTIONS" ;;
*) echo unexpected >> "$ACTIONS"; exit 1 ;;
esac`},
		{proto.Engine{ID: "rex", Name: "Rex", Version: "0.1.0"}, "rex:block:new", "create\nsend\nenter\n", `case "$*" in
version) echo 'rex 0.1.0' ;;
"--autostart=false api call server.status") [ "$DOWN" = 1 ] && exit 1; echo '{}' ;;
"--autostart=false api call session.create -")
  echo create >> "$ACTIONS"
  echo '{"session_id":"session:new","initial_windows":[{"window_id":"window:new","block_ids":["block:new"]}]}' ;;
"--autostart=false send -s session:new -b block:new") read -r input; [ "$input" = agent ] && echo send >> "$ACTIONS" ;;
"--autostart=false send-key -s session:new -b block:new enter") echo enter >> "$ACTIONS" ;;
*) echo unexpected >> "$ACTIONS"; exit 1 ;;
esac`},
	} {
		if err := os.WriteFile(filepath.Join(bin, test.row.ID), []byte("#!/bin/sh\n"+test.script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		driver := drivers.Lookup(test.row.ID)
		actions := filepath.Join(bin, test.row.ID+".log")
		t.Setenv("ACTIONS", actions)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if got := driver.Probe(ctx); got != (proto.Engine{ID: test.row.ID, Name: test.row.Name}) {
			t.Errorf("canceled probe = %+v", got)
		}
		for _, down := range []string{"1", "0"} {
			t.Setenv("DOWN", down)
			want := test.row
			want.Available = down == "0"
			if got := driver.Probe(t.Context()); got != want {
				t.Errorf("probe = %+v, want %+v", got, want)
			}
		}
		launch := driver.Host(nil).(host.Launcher)
		created, err := launch.CreateSpace(t.Context(), "/work/app", "app")
		if err != nil || created.Pane.String() != test.pane {
			t.Fatalf("%s create: %+v, %v", test.row.ID, created, err)
		}
		if err := launch.Run(t.Context(), host.ParsePane(test.pane), "agent"); err != nil {
			t.Fatalf("%s run: %v", test.pane, err)
		}
		if got, err := os.ReadFile(actions); err != nil || string(got) != test.wantActions {
			t.Errorf("%s actions: %q, %v", test.row.ID, got, err)
		}
	}
}
