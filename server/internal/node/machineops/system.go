package machineops

import (
	"context"
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sysmon"
)

// SystemInfo caches the machine system report read once per node connection, matching
// node.info and metrics cadence.
type SystemInfo struct {
	once sync.Once
	info proto.System
}

// Read returns the system report, reading it once. The context of the first call is used
// for the probe; later calls return the cached value.
func (s *SystemInfo) Read(ctx context.Context) *proto.System {
	s.once.Do(func() { s.info = sysmon.ReadSystem(ctx) })
	info := s.info
	return &info
}
