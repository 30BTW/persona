package devicecontrol

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/nwverse/persona/server/internal/proto"
)

// BrowserDesktopAwayError explains why a macOS ego lite browser call is refused when nobody is logged in to the Mac's
// graphical desktop (login window), and gives the safe recovery steps without recommending automatic login.
func BrowserDesktopAwayError(machine string) string {
	return fmt.Sprintf(
		"cannot run the browser on %s: no one is logged in to this Mac's desktop (login window), so ego lite cannot start. Log in to the desktop at the Mac or through Screen Sharing, then try again.",
		machine,
	)
}

// RefuseAwayBrowser returns a refusal message when a macOS ego browser's desktop is known to be "away" (login window or
// another user on console). Before refusing from cached status, it re-probes via refreshBrowser (and refreshComputer
// when only Computer.Desktop reported "away") so a user who just signed in is not stuck behind a stale snapshot.
// Active, locked, unreported (older node), non-macOS, and Linux CDP browsers return "".
func RefuseAwayBrowser(
	ctx context.Context,
	goos, machine string,
	b *proto.Browser,
	c *proto.Computer,
	refreshBrowser func(context.Context) *proto.Browser,
	refreshComputer func(context.Context) *proto.Computer,
) string {
	if proto.MacBrowserDesktop(goos, b, c) != "away" {
		return ""
	}
	if b != nil && b.Desktop == "away" && refreshBrowser != nil {
		b = refreshBrowser(ctx)
	}
	if (b == nil || b.Desktop == "") && c != nil && c.Desktop == "away" && refreshComputer != nil {
		c = refreshComputer(ctx)
	}
	if proto.MacBrowserDesktop(goos, b, c) != "away" {
		return ""
	}
	return BrowserDesktopAwayError(machine)
}

// EnrichLinuxTakeover appends the hub VNC screen takeover path and hint when a Linux CDP browser result reports
// needs_login and desktop VNC is available.
func EnrichLinuxTakeover(machineID, machineName string, res *proto.ComputerResult) {
	if res == nil || len(res.Output) == 0 {
		return
	}
	var obj map[string]any
	dec := json.NewDecoder(bytes.NewReader(res.Output))
	dec.UseNumber()
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return
	}
	needsLogin, _ := obj["needs_login"].(bool)
	if !needsLogin {
		return
	}
	screenPath := "/screen/" + url.PathEscape(machineID)
	obj["takeover_screen"] = screenPath
	obj["takeover_hint"] = fmt.Sprintf(
		"Manual sign-in, 2FA, or CAPTCHA completion is required. Ask the user to open %s (Web) or the Desktop VNC screen for %s in the Persona app to complete login, then continue.",
		screenPath, machineName,
	)
	if raw, err := json.Marshal(obj); err == nil {
		res.Output = json.RawMessage(raw)
	}
}
