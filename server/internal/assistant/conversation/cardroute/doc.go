// Package cardroute owns where a pending card is on its way to the user: the conversations it goes through, nearest
// first, the rung it waits at, the timing that identifies one appearance, and the reminders, parking and delivery
// markers that move it.
//
// The route is state under the assistant fleet book's lock. This package declares no lock, store, network or card
// table: the root package takes fleet.mu, reads the external facts (a rung's busy/needs-you state, unreachable
// conversations), calls the named operations and performs the delivery side effects. Every field is unexported, so the
// root package and other subpackages can only change a route through these operations.
//
//persona:layer library
package cardroute
