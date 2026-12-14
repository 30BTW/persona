// Package engineport connects optional terminal host drivers to the node through its module switch.
//
//persona:layer library
package engineport

import (
	"context"
	"fmt"
	"slices"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// Driver supplies a fresh terminal host and reports availability without starting
// a session. Host.Kind and Probe.ID must match Kind even when the engine is down.
type Driver interface {
	Kind() string
	Host(logf func(string, ...any)) host.Host
	Probe(context.Context) proto.Engine
}

type Drivers struct{ byKind map[string]Driver }

// NewDrivers runs at assembly time. A kind must be selectable by engine.use and
// recognizable in saved pane IDs. The node resolves its built-ins first.
func NewDrivers(drivers ...Driver) Drivers {
	byKind := make(map[string]Driver, len(drivers))
	for _, driver := range drivers {
		kind := driver.Kind()
		if !proto.IsEngineHost(kind) || !slices.Contains(host.Kinds, kind) {
			panic(fmt.Sprintf("engineport: invalid driver kind %q", kind))
		}
		if _, exists := byKind[kind]; exists {
			panic(fmt.Sprintf("engineport: duplicate driver kind %q", kind))
		}
		byKind[kind] = driver
	}
	return Drivers{byKind: byKind}
}

func (drivers Drivers) Lookup(kind string) Driver { return drivers.byKind[kind] }

var port = moduleswitch.NewPort[Drivers]("node/engineport")

func Provide(module string, drivers ...Driver) { port.Provide(module, NewDrivers(drivers...)) }

func Get(set moduleswitch.Set) (Drivers, bool) { return port.Get(set) }
