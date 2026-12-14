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
		opened := drivers.Open(kind, nil)
		if kind != host.Tern && kind != host.Rex {
			if drivers.Has(kind) || opened != nil {
				t.Errorf("extra driver registered for core engine %q", kind)
			}
			continue
		}
		if !drivers.Has(kind) || opened == nil || opened.Kind() != kind || opened == drivers.Open(kind, nil) {
			t.Fatalf("%s: expected a fresh host, got %T", kind, opened)
		}
		_, launches := opened.(host.Launcher)
		_, watches := opened.(host.Watcher)
		_, organizes := opened.(host.Organizer)
		_, foreground := opened.(host.ForegroundNamer)
		if !launches || !watches || !organizes || !foreground {
			t.Errorf("%s lost a shared terminal capability", kind)
		}
		_, splits := opened.(host.Splitter)
		_, closesSlot := opened.(host.SlotCloser)
		if want := kind == host.Rex; splits != want || closesSlot != want {
			t.Errorf("%s: split=%t close slot=%t, want both %t", kind, splits, closesSlot, want)
		}
	}
}

func TestExtraEngineProviderConflict(t *testing.T) {
	defer func() {
		if got := recover(); got != "moduleswitch: port node/engineport provided twice" {
			t.Fatalf("second provider: %v", got)
		}
		current, on := engineport.Get(moduleswitch.Set{})
		if !on || !current.Has(host.Rex) || !current.Has(host.Tern) {
			t.Fatal("the rejected provider displaced a registered driver")
		}
	}()
	engineport.Provide("another")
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
		actions := filepath.Join(bin, test.row.ID+".log")
		t.Setenv("ACTIONS", actions)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if got := drivers.Probe(ctx, test.row.ID); got != (proto.Engine{ID: test.row.ID, Name: test.row.Name}) {
			t.Errorf("canceled probe = %+v", got)
		}
		for _, down := range []string{"1", "0"} {
			t.Setenv("DOWN", down)
			want := test.row
			want.Available = down == "0"
			if got := drivers.Probe(t.Context(), test.row.ID); got != want {
				t.Errorf("probe = %+v, want %+v", got, want)
			}
		}
		launch := drivers.Open(test.row.ID, nil).(host.Launcher)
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
