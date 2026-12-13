// Package engineport connects optional terminal host drivers to the node through its module switch.
//
//persona:layer library
package engineport

import (
	"context"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

type Driver interface {
	Kind() string
	Host(logf func(string, ...any)) host.Host
	Probe(context.Context) proto.Engine
}

type Drivers struct{ byKind map[string]Driver }

func NewDrivers(drivers ...Driver) Drivers {
	byKind := make(map[string]Driver, len(drivers))
	for _, driver := range drivers {
		kind := driver.Kind()
		if kind == "" || byKind[kind] != nil {
			panic("engineport: empty or duplicate driver kind: " + kind)
		}
		byKind[kind] = driver
	}
	return Drivers{byKind: byKind}
}

func (drivers Drivers) Lookup(kind string) Driver { return drivers.byKind[kind] }

var port = moduleswitch.NewPort[Drivers]("node/engineport")

func Provide(module string, drivers ...Driver) { port.Provide(module, NewDrivers(drivers...)) }

func Get(set moduleswitch.Set) (Drivers, bool) { return port.Get(set) }
