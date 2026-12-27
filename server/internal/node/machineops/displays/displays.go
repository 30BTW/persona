// Package displays reads a Mac's displays for the live screen (docs/extensions/computer-use.md "Displays"): macOS's
// Screen Sharing sends every display in one picture, laid out as System Settings › Displays arranges them, and the app
// crops it to one display with these frames.
//
//persona:layer library
package displays

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"os/exec"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// displaysScript prints AppKit's screens as JSON: macOS's display number, the frame in points, in AppKit's
// coordinates (origin at the bottom-left corner of the main display, y up), and the pixels per point (#9314). The
// first screen is the main one.
const displaysScript = `ObjC.import("AppKit");
JSON.stringify(ObjC.unwrap($.NSScreen.screens).map(s => ({id: ObjC.unwrap(s.deviceDescription.objectForKey("NSScreenNumber")), frame: s.frame, scale: s.backingScaleFactor})))`

// readDisplays asks AppKit for this Mac's displays (about 0.2 s). Nil off a Mac, without a window server session
// (logged out, a node started as a daemon) or when osascript fails: the app then offers no display choice.
var readDisplays = func(ctx context.Context) []proto.Display {
	if runtime.GOOS != "darwin" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/osascript", "-l", "JavaScript", "-e", displaysScript).Output()
	if err != nil {
		return nil
	}
	return parseDisplays(out)
}

// ScreenDisplays: the displays, read only while Screen Sharing answers (nothing shows them otherwise).
func ScreenDisplays(ctx context.Context, sharing bool) []proto.Display {
	if !sharing {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return readDisplays(ctx)
}

var utf8BOM = []byte{0xef, 0xbb, 0xbf}

func isFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

// parseDisplays turns displaysScript's output into frames in the global display space: origin at the main display's
// top-left corner, y down. AppKit's y is flipped about the main display's height.
func parseDisplays(out []byte) []proto.Display {
	var screens []struct {
		ID    int     `json:"id"`
		Scale float64 `json:"scale"`
		Frame struct {
			Origin struct {
				X float64 `json:"x"`
				Y float64 `json:"y"`
			} `json:"origin"`
			Size struct {
				Width  float64 `json:"width"`
				Height float64 `json:"height"`
			} `json:"size"`
		} `json:"frame"`
	}
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(out), utf8BOM))
	if json.Unmarshal(trimmed, &screens) != nil || len(screens) == 0 {
		return nil
	}
	var displays []proto.Display
	var mainHeight float64
	for _, s := range screens {
		f := s.Frame
		if !isFinite(f.Origin.X) || !isFinite(f.Origin.Y) || !isFinite(f.Size.Width) || !isFinite(f.Size.Height) {
			continue
		}
		w := int(math.Round(f.Size.Width))
		h := int(math.Round(f.Size.Height))
		if w <= 0 || h <= 0 {
			continue
		}
		isMain := len(displays) == 0
		if isMain {
			mainHeight = f.Size.Height
		}
		displays = append(displays, proto.Display{
			ID:     s.ID,
			X:      int(math.Round(f.Origin.X)),
			Y:      int(math.Round(mainHeight - f.Origin.Y - f.Size.Height)),
			Width:  w,
			Height: h,
			Main:   isMain,
			Scale:  displayScale(s.Scale),
		})
	}
	return displays
}

// displayScale is a display's pixels per point as the phone gets it: 0 (left out) when AppKit gave none, else rounded to
// a quarter (1, 2, or a scaled mode's fraction).
func displayScale(v float64) float64 {
	if v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*4) / 4
}
