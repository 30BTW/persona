package engineport

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

type stubDriver string

func (kind stubDriver) Kind() string { return string(kind) }

func (kind stubDriver) Host(logf func(string, ...any)) host.Host {
	if logf != nil {
		logf(string(kind))
	}
	return &stubHost{kind: string(kind)}
}

func (kind stubDriver) Probe(ctx context.Context) proto.Engine {
	return proto.Engine{ID: string(kind), Available: ctx.Err() == nil, Version: "1.2.3"}
}

type stubHost struct {
	host.Host
	kind string
}

func (stub *stubHost) Kind() string { return stub.kind }

func TestDriverLookup(t *testing.T) {
	registry := moduleswitch.NewPort[Drivers]("node/engineport/test")
	if empty, ok := registry.Get(moduleswitch.Set{}); ok || empty.Lookup(host.Tern) != nil {
		t.Fatal("a build without drivers returned a host capability")
	}
	registry.Provide("example", NewDrivers(stubDriver(host.Tern), stubDriver(host.Rex)))
	for _, test := range []struct {
		features []string
		enabled  bool
	}{
		{nil, true},
		{[]string{"legacy"}, true},
		{[]string{moduleswitch.Marker}, false},
		{[]string{moduleswitch.Marker, "module.example"}, true},
	} {
		drivers, on := registry.Get(moduleswitch.FromFeatures(test.features, []string{"example"}))
		if on != test.enabled || drivers.Lookup("unknown") != nil {
			t.Fatalf("features %v: enabled=%t, unknown=%v", test.features, on, drivers.Lookup("unknown"))
		}
		for _, kind := range []string{host.Tern, host.Rex} {
			driver := drivers.Lookup(kind)
			if (driver != nil) != test.enabled {
				t.Fatalf("features %v: lookup %s = %v", test.features, kind, driver)
			}
			if driver == nil {
				continue
			}
			var logged string
			opened := driver.Host(func(format string, args ...any) { logged = format })
			if opened.Kind() != kind || logged != kind || opened == driver.Host(nil) {
				t.Errorf("factory for %s: host=%v log=%q", kind, opened, logged)
			}
			if got := driver.Probe(t.Context()); got != (proto.Engine{ID: kind, Available: true, Version: "1.2.3"}) {
				t.Errorf("probe for %s: %+v", kind, got)
			}
		}
	}
}

func TestDriverKindConflicts(t *testing.T) {
	for _, test := range []struct {
		kind   string
		reason string
	}{
		{"", "invalid"},
		{" tern", "invalid"},
		{"unknown", "invalid"},
		{proto.EngineHerdrBoth, "invalid"}, // a set, not a host
		{proto.EnginePaseo, "invalid"},     // no terminal panes
		{host.Tmux, "invalid"},             // panes, but not selectable
		{host.Tern, "duplicate"},
		{host.Rex, "duplicate"},
	} {
		t.Run(test.reason+"_"+test.kind, func(t *testing.T) {
			defer func() {
				want := fmt.Sprintf("engineport: %s driver kind %q", test.reason, test.kind)
				if got := recover(); got != want {
					t.Fatalf("registration panic = %v, want %s", got, want)
				}
			}()
			NewDrivers(stubDriver(host.Tern), stubDriver(host.Rex), stubDriver(test.kind))
		})
	}
}

func TestConcurrentDriverLookup(t *testing.T) {
	registry := moduleswitch.NewPort[Drivers]("node/engineport/concurrent")
	registry.Provide("example", NewDrivers(stubDriver(host.Rex)))
	var group sync.WaitGroup
	for _, disabled := range []string{"example", "another"} {
		group.Go(func() {
			for range 100 {
				drivers, on := registry.Get(moduleswitch.Off(disabled))
				driver := drivers.Lookup(host.Rex)
				if on != (disabled != "example") || (driver != nil) != on {
					t.Errorf("disabled %s: on=%t driver=%v", disabled, on, driver)
					return
				}
				if on && driver.Probe(t.Context()).ID != driver.Host(nil).Kind() {
					t.Error("probe and host disagree")
				}
			}
		})
	}
	group.Wait()
}
