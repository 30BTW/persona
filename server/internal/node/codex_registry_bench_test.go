//go:build !node_shard || node_codex

package node

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/codexapptest"
)

func BenchmarkCodexRegistration(b *testing.B) {
	codexapptest.MeasureRegistration(b, registrationFixture)
}
