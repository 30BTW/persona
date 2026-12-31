package nodecua

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/machineops/displays"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// lcuBin is the installed `lcu` command (tests set it). The resident node's PATH is short, so the installer's
// own location is checked before PATH.
var lcuBin = findLCU

// chatgptApp reports the official ChatGPT desktop app, which supplies LCU's runtime. Persona never installs it.
var chatgptApp = findChatGPT

func findLCU() string {
	if installOS != "darwin" && installOS != "linux" {
		return ""
	}
	var places []string
	if home, err := os.UserHomeDir(); err == nil {
		places = append(places, filepath.Join(home, ".local", "share", "lcu", "current", "bin", "lcu"))
	}
	places = append(places, "/opt/lcu/current/bin/lcu")
	for _, p := range places {
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p
		}
	}
	if p, err := exec.LookPath("lcu"); err == nil {
		return p
	}
	return ""
}

func findChatGPT() bool {
	path := "/usr/lib/chatgpt"
	if installOS == "darwin" {
		path = "/Applications/ChatGPT.app"
	}
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

// lcuUsable: auto mode prefers LCU when the command is installed and its runtime (the ChatGPT app, or the Node the
// installer recorded) is there.
func lcuUsable() bool {
	bin := lcuBin()
	return bin != "" && (chatgptApp() || lcuNodeOK(bin))
}

func lcuNodeOK(bin string) bool {
	root := filepath.Dir(filepath.Dir(bin))
	b, err := os.ReadFile(filepath.Join(root, "node-path"))
	if err != nil {
		return false
	}
	p := strings.TrimSpace(string(b))
	st, err := os.Stat(p)
	return p != "" && err == nil && !st.IsDir()
}

// lcuVersion reads the release directory's name (lcu-0.13.5-darwin-arm64). It does not run the command: that needs
// the ChatGPT app's Node, which may be missing when the page only wants to say what is installed.
func lcuVersion(bin string) string {
	root := filepath.Dir(filepath.Dir(bin))
	if dest, err := filepath.EvalSymlinks(root); err == nil {
		root = dest
	}
	base := filepath.Base(root)
	rest, ok := strings.CutPrefix(base, "lcu-")
	if !ok {
		return ""
	}
	for _, plat := range []string{"-darwin", "-linux", "-windows"} {
		if i := strings.Index(rest, plat); i > 0 {
			return rest[:i]
		}
	}
	return ""
}

func computerBackend(params json.RawMessage) string {
	var p struct {
		Backend string `json:"backend"`
	}
	_ = json.Unmarshal(params, &p)
	return p.Backend
}

func useLCU(backend string) bool {
	switch backend {
	case "lcu":
		return true
	case "auto":
		return lcuUsable()
	default:
		return false
	}
}

// computerStatusFor is computer.status. backend is the plugin's choice: cua, lcu, auto, or persona_native.
// persona_native (explicit or auto's deterministic first preference when available) reports the first-party kernel
// status; auto falls back gracefully to lcu/cua when the helper is unavailable, and cua/lcu stay unchanged.
func computerStatusFor(ctx context.Context, backend string) proto.Computer {
	if backend == personaNativeBackend {
		return personaNativeStatus(ctx)
	}
	if backend == "auto" && personaNativeAvailable(ctx) {
		return personaNativeStatus(ctx)
	}
	if useLCU(backend) {
		c := lcuStatus(ctx)
		c.PersonaControl = personaControlStatus(ctx)
		return c
	}
	c := computerStatus(ctx)
	if c.Backend == "" {
		c.Backend = "cua"
	}
	c.PersonaControl = personaControlStatus(ctx)
	return c
}

// personaNativeAvailable reports whether the node has a usable Persona Input control helper.
func personaNativeAvailable(ctx context.Context) bool {
	return controlSvc.ControlStatus(ctx).Available
}

// personaNativeStatus is the explicit persona_native status. When the helper is available it reports the native
// backend itself as installed and ready, independent of whether Cua Driver is installed. When the helper is unavailable
// it fails closed: Ready is false and Note names the actionable fix, so the hub does not pretend the backend can operate
// this Mac.
func personaNativeStatus(ctx context.Context) proto.Computer {
	c := computerStatus(ctx)
	c.Backend = personaNativeBackend
	c.PersonaControl = personaControlStatus(ctx)
	if c.PersonaControl.Available {
		c.Installed = true
		c.Ready = true
		c.Note = "persona_native 后端可用：Persona Input 辅助程序已就绪，由第一方原生控制内核执行"
		return c
	}
	c.Ready = false
	c.Note = "persona_native 后端不可用：需要在这台 Mac 上安装并授权 Persona Input 辅助程序，或把操控后端切回 Cua Driver/自动"
	return c
}

// personaControlStatus reports the first-party kernel status; the native backend is opt-in and reports unavailable
// when no control dialer is wired (e.g. a build without the Persona Input helper).
func personaControlStatus(ctx context.Context) *proto.PersonaControlStatus {
	st := controlSvc.ControlStatus(ctx)
	if st.Available {
		return &st
	}
	// Still report the arbiter shape (idle) so the hub can show the backend as present but not ready.
	st.Available = false
	return &st
}

func lcuStatus(ctx context.Context) proto.Computer {
	c := proto.Computer{Backend: "lcu"}
	if bin := lcuBin(); bin != "" {
		c.Installed = true
		c.Version = lcuVersion(bin)
		c.ChatGPT = chatgptApp() || lcuNodeOK(bin)
		c.Daemon = true
	}
	if installOS == "darwin" {
		c.Desktop = osproc.ConsoleDesktop(ctx)
		c.ScreenSharing = host.ScreenSharing(ctx)
		c.Displays = displays.ScreenDisplays(ctx, c.ScreenSharing)
		c.ScreenVideo = host.ScreenVideo(ctx) // #3954: nil until advertiseScreenVideo
		c.ScreenInput = host.ScreenInput(ctx) // #7775: nil without Persona Input
		c.PhoneScreen = host.PhoneScreen(ctx) // #9314: nil without a Persona Input that has it
	}
	c.Ready, c.Note = lcuReady(c)
	c.Job = currentJob()
	c.Checked = time.Now().UTC()
	return c
}

func lcuReady(c proto.Computer) (bool, string) {
	switch {
	case installOS == "darwin" && installArch != "arm64":
		return false, "LCU 只支持 Apple 芯片的 Mac"
	case !c.Installed:
		return false, "这台 Mac 上没有装 LCU"
	case !c.ChatGPT:
		return false, "LCU 需要官方 ChatGPT 桌面版提供运行时：先安装它（Persona 不会下载或登录），再点安装 LCU"
	case c.Desktop == "locked":
		return false, "这台 Mac 锁屏了：解锁后才能操控。屏幕共享开着时，可以在它的画面上输登录密码解锁"
	case c.Desktop == "away":
		return false, "这台 Mac 现在没有你登录的桌面（退出登录或切到了别的用户），操控不了"
	}
	return true, ""
}
