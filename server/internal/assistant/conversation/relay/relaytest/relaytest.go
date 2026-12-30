// Package relaytest sets up and reads the queues of a relay in a test, which no operation does.
//
//persona:layer testkit
package relaytest

import (
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay/internal/door"
)

// Lines are queues with what waits in each.
func Lines[M any](queues map[string][]M) relay.Lines[M] {
	var out relay.Lines[M]
	for to, queue := range queues {
		Set(&out, to, queue)
	}
	return out
}

// Queue is to's queue itself: what a test writes to its messages is there.
func Queue[M any](lines relay.Lines[M], to string) []M { return lines.Open(door.Key{}, to) }

// Set has queue wait for to. An empty one stays as such.
func Set[M any](lines *relay.Lines[M], to string, queue []M) { lines.Put(door.Key{}, to, queue) }
