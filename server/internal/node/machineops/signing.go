package machineops

import (
	"context"
	"sync"

	"github.com/nwverse/persona/server/internal/nodesign"
	"github.com/nwverse/persona/server/internal/proto"
)

// SigningInfo caches the node's code-signing probe result once per connection. The probe
// itself runs the platform security/codesign tools; NewSigningInfo injects it for tests and
// Report defaults to nodesign.Probe.
type SigningInfo struct {
	once   sync.Once
	result *proto.NodeSigning
	probe  func(context.Context, string) *proto.NodeSigning
}

// NewSigningInfo builds the cache with an explicit platform probe.
func NewSigningInfo(probe func(context.Context, string) *proto.NodeSigning) SigningInfo {
	return SigningInfo{probe: probe}
}

// Report runs the probe once against executable. The probe call uses a detached context so a
// cancelled node.info request cannot cache a degraded result for the whole connection.
func (s *SigningInfo) Report(executable string) *proto.NodeSigning {
	s.once.Do(func() {
		probe := s.probe
		if probe == nil {
			probe = nodesign.Probe
		}
		s.result = probe(context.Background(), executable)
	})
	return s.result
}
