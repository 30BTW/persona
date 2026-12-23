package manager

import (
	"context"
	"log"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/extension/hostpressure"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/update"
)

// runAssistantSampled is runAssistant with this process's host pressure sampler (docs/extensions/extensions.md, "Host
// pressure: host.pressure"), which runs only while the built-in manager itself does. It has stopped by the time a
// superseded or refused one stands by (awaitSupersededStandby, awaitRestartWithLang) or starts again, so only the
// connected process replaces the snapshot file in home. A development supervisor, which only starts and watches its
// worker, and a start that is not admitted or bound never sample.
func runAssistantSampled(ctx context.Context, build update.Build, home string, hooks assistant.MainHooks) error {
	pressure := hostpressure.Start(ctx, home, identity.Getenv(hostpressure.EnvSnapshot), log.Printf)
	defer pressure.Stop()
	return runAssistant(ctx, build, nil, hooks)
}
