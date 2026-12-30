package linkbrowser

import (
	"context"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/machineops/displays"
	"github.com/nwverse/persona/server/internal/proto"
)

// EnrichBrowserStatus adds macOS peripheral fields and stamps Checked when browser status is active. The screen
// helpers live in the node root package, so they are injected to keep this leaf free of a root import cycle.
func EnrichBrowserStatus(
	ctx context.Context,
	b proto.Browser,
	screenVideo func(context.Context) *proto.ScreenVideo,
	screenInput func(context.Context) *proto.ScreenInput,
	phoneScreen func(context.Context) *proto.PhoneScreen,
) proto.Browser {
	if runtime.GOOS == "darwin" {
		b.ScreenSharing = termhost.ScreenSharing(ctx)
		b.Displays = displays.ScreenDisplays(ctx, b.ScreenSharing)
		b.ScreenVideo = screenVideo(ctx)
		b.ScreenInput = screenInput(ctx)
		b.PhoneScreen = phoneScreen(ctx)
	}
	if runtime.GOOS == "darwin" || b.Backend != "" || b.Installed || b.SetUp || b.Ready || b.Enabled || b.Note != "" || b.Job != nil {
		b.Checked = time.Now().UTC()
	}
	return b
}
