package extwire

import (
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
)

// UIPlatform maps a UI context value or a client platform/version token to the
// manifest vocabulary. Apple watch and vision clients use the iOS renderer.
// Missing and unrecognized hints leave platform negotiation inactive.
func UIPlatform(value string) string {
	platform, _, _ := strings.Cut(value, "/")
	platform, _, _ = strings.Cut(platform, "-") // diagnostic headers can name the app, widget or intent
	switch platform {
	case wire.PlatformWeb, "desktop":
		return wire.PlatformWeb // the desktop shell runs the Web client
	case wire.PlatformIos, "watchos", "visionos":
		return wire.PlatformIos
	case wire.PlatformMac, "macos":
		return wire.PlatformMac
	case wire.PlatformAndroid:
		return wire.PlatformAndroid
	default:
		return ""
	}
}
