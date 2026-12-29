package extmgr

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	pserve "github.com/nwverse/persona/server/internal/extension/serve"
	"github.com/nwverse/persona/server/internal/i18n"
)

const testAuthExpiry = "2030-01-02T03:04:05Z"

func assertAuth(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

// serveAuthExtensionForTest signs in with a device code and reports hello-tool output on its PATH.
func serveAuthExtensionForTest() {
	data := cmp.Or(os.Getenv("PERSONA_EXTENSION_DATA"), os.Getenv("PERSONA_PLUGIN_DATA"))
	has := func(name string) bool { _, err := os.Stat(filepath.Join(data, name)); return err == nil }
	var hub *pserve.Hub
	status := func() map[string]any {
		out, err := exec.Command("hello-tool").Output()
		msg := strings.TrimSpace(string(out))
		if err != nil {
			msg = "no tool: " + err.Error()
		}
		if has("session") {
			return map[string]any{"state": "signed_in", "account": "me@example.com", "message": msg, "expires_at": testAuthExpiry}
		}
		if has("pending") {
			return map[string]any{"state": "pending", "message": msg}
		}
		return map[string]any{"state": "signed_out", "message": msg}
	}
	deviceStep := map[string]any{"step": "wait", "kind": "device_code", "url": "https://login.example.com/device", "user_code": "ABCD-1234", "interval": 2}
	_ = pserve.Serve(context.Background(), os.Stdin, os.Stdout, pserve.Program{ID: "example-auth", Version: "1.0.0",
		Init: func(_ context.Context, _ extension.InitializeParams, h *pserve.Hub) (map[string]any, error) {
			hub = h
			return nil, nil
		},
		Namespaces: map[string]pserve.Handler{
			"auth": func(_ context.Context, method string, params json.RawMessage) (any, error) {
				var p struct{ Step string }
				_ = json.Unmarshal(params, &p)
				switch method {
				case "status":
					return status(), nil
				case "step":
					if p.Step == "" {
						_ = os.WriteFile(filepath.Join(data, "pending"), nil, 0o600)
					} else if has("approved") {
						_ = os.Remove(filepath.Join(data, "pending"))
						_ = os.WriteFile(filepath.Join(data, "session"), []byte("secret-session"), 0o600)
						return map[string]any{"done": true, "account": "me@example.com"}, nil
					}
					return deviceStep, nil
				case "logout":
					_, _ = os.Remove(filepath.Join(data, "session")), os.Remove(filepath.Join(data, "approved"))
					st := status()
					st["expires_at"] = nil
					return st, nil
				}
				return nil, pserve.UnknownMethod("auth." + method)
			},
			"ui": func(_ context.Context, method string, _ json.RawMessage) (any, error) {
				if method == "changed" { // the page's button: tell the hub the status changed
					return nil, hub.Notify("auth.changed", map[string]any{})
				}
				return map[string]any{"title": "登录", "sections": []any{map[string]any{"items": []any{map[string]any{"type": "text", "text": "x"}}}}}, nil
			},
		}})
}

func authToolArchive(t *testing.T) []byte {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	body := "#!/bin/sh\necho hello-tool 3.1.0\n"
	_ = tw.WriteHeader(&tar.Header{Name: "hello/bin/hello-tool", Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg})
	_, _ = tw.Write([]byte(body))
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func authPackage(t *testing.T, archive []byte) string {
	dir := t.TempDir()
	self, _ := os.Executable()
	_ = os.MkdirAll(filepath.Join(dir, "bin"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "bin", "auth"), []byte("#!/bin/sh\nPERSONA_TEST_PLUGIN=auth exec "+self+" \"$@\"\n"), 0o755)
	sum, platform := sha256.Sum256(archive), runtime.GOOS+"-"+runtime.GOARCH
	_ = os.WriteFile(filepath.Join(dir, extension.ManifestFile), []byte(fmt.Sprintf(`{"manifest_version": 1, "id": "example-auth", "name": "Example Auth", "version": "1.0.0", "engines": {"plugin_protocol": 1}, "runtime": {"command": {%q: "bin/auth"}}, "activation_events": ["on_startup"], "contributes": {"ui": [{"id": "login", "title": "登录", "placement": "plugin_page"}]}, "tools": [{"name": "hello-tool", "title": "Hello", "version": "3.1.0", "check": {"min_version": "3.0.0"}, "archive": {%q: {"url": "https://dl.example.com/hello-3.1.0.tar.gz", "sha256": %q, "path": "hello/bin/hello-tool"}}}], "auth": {"title": "示例登录", "description": "用示例账号登录", "page": "login"}}`, platform, platform, hex.EncodeToString(sum[:]))), 0o644)
	return dir
}

// TestExtensionToolsAndAuth covers tool installation on PATH, device-code sign-in, extension_auth broadcasts, logout and uninstall.
func TestExtensionToolsAndAuth(t *testing.T) {
	archive := authToolArchive(t)
	oldFetch, oldLook := extension.Fetch, extension.LookTool
	t.Cleanup(func() { extension.Fetch, extension.LookTool = oldFetch, oldLook })
	extension.LookTool = func(string, string) string { return "" }
	extension.Fetch = func(_ context.Context, u string, w io.Writer) error {
		if u != "https://dl.example.com/hello-3.1.0.tar.gz" {
			return errors.New("HTTP 404")
		}
		_, err := w.Write(archive)
		return err
	}
	h, _ := extensionTestHub(t)
	mux, master := h.routes(), h.cfg.Token
	hasKey := func(m map[string]any, k string) bool { _, ok := m[k]; return ok }
	_, pv := call(t, mux, "POST", "/api/v1/extensions/-/preview", master, `{"source": "dir:`+authPackage(t, archive)+`"}`)
	assertAuth(t, strings.Contains(fmt.Sprint(pv["permissions"]), "安装命令行程序") && strings.Contains(fmt.Sprint(pv["permissions"]), "Hello（hello-tool） 3.1.0（dl.example.com）"), "the tools are agreed to: %v", pv["permissions"])
	code, out := call(t, mux, "POST", "/api/v1/extensions/-/install", master, fmt.Sprintf(`{"preview_id": %q, "permissions_digest": %q, "async": true}`, pv["preview_id"], pv["permissions_digest"]))
	assertAuth(t, code == 202, "%d %v", code, out)
	var op, tools, auth map[string]any
	waitLong(t, "the install to end", func() bool {
		_, op = call(t, mux, "GET", "/api/v1/extensions/-/operations/"+out["operation"].(map[string]any)["id"].(string), master, "")
		return op["state"] == "succeeded" || op["state"] == "failed"
	})
	assertAuth(t, op["state"] == "succeeded" && op["next"] == "auth", "installed, signing in next: %v", op)
	for _, s := range op["steps"].([]any) {
		if st := s.(map[string]any); st["id"] == "tools" {
			tools = st
		}
	}
	assertAuth(t, tools != nil && tools["state"] == "done" && fmt.Sprint(tools["tools"]) == "[map[name:hello-tool state:done]]", "the tools step: %v", tools)
	waitLong(t, "its status", func() bool {
		_, auth = call(t, mux, "GET", "/api/v1/extensions/example-auth/-/auth", master, "")
		return auth["state"] == "signed_out"
	})
	assertAuth(t, auth["message"] == "hello-tool 3.1.0" && auth["title"] == "示例登录" && auth["page"] == "login", "its tool runs from its PATH: %v", auth)
	assertAuth(t, !hasKey(auth, "expires_at"), "signed-out status should omit an absent expiration: %v", auth)
	assertAuth(t, capabilityExtensionAt(t, h, "example-auth").Blocker == "signed_out", "catalog missed the cached sign-in requirement")
	_, detail := call(t, mux, "GET", "/api/v1/extensions/example-auth/-/", master, "")
	assertAuth(t, detail["auth"].(map[string]any)["state"] == "signed_out" && strings.Contains(fmt.Sprint(detail["warnings"]), "还没登录（示例登录）"), "the detail says so, for old apps too: %v %v", detail["auth"], detail["warnings"])
	assertAuth(t, fmt.Sprint(detail["tools"]) == "[map[name:hello-tool title:Hello version:3.1.0]]", "%v", detail["tools"])
	_, step := call(t, mux, "POST", "/api/v1/extensions/example-auth/-/auth/step", master, `{"step": ""}`)
	assertAuth(t, step["kind"] == "device_code" && step["user_code"] == "ABCD-1234" && step["qr"] != nil, "a device code with its link's QR code: %v", step)
	_, step = call(t, mux, "POST", "/api/v1/extensions/example-auth/-/auth/step", master, `{"step": "wait"}`)
	assertAuth(t, step["done"] != true, "not approved yet")
	_ = os.WriteFile(filepath.Join(h.extensions.reg.DataDir("example-auth"), "approved"), nil, 0o600)
	_, step = call(t, mux, "POST", "/api/v1/extensions/example-auth/-/auth/step", master, `{"step": "wait"}`)
	assertAuth(t, step["done"] == true && step["account"] == "me@example.com", "%v", step)
	_, auth = call(t, mux, "GET", "/api/v1/extensions/example-auth/-/auth", master, "")
	assertAuth(t, auth["state"] == "signed_in" && auth["account"] == "me@example.com" && auth["expires_at"] == testAuthExpiry, "%v", auth)
	assertAuth(t, capabilityExtensionAt(t, h, "example-auth").Blocker == "", "catalog still blocked after sign-in")
	waitLong(t, "extension_auth signed_in", func() bool {
		return strings.Contains(fmt.Sprint(hubOf(h).broadcastsOf("extension_auth")), "state:signed_in")
	})
	assertAuth(t, !strings.Contains(fmt.Sprint(hubOf(h).broadcastsOf("extension_auth")), "secret-session") && strings.Contains(fmt.Sprint(hubOf(h).broadcastsOf("extension_auth")), "extension:example-auth"), "what signing in yields never leaves the extension")
	_, auth = call(t, mux, "POST", "/api/v1/extensions/example-auth/-/auth/logout", master, "")
	assertAuth(t, auth["state"] == "signed_out" && !hasKey(auth, "expires_at"), "logout status: %v", auth)
	code, out = call(t, mux, "GET", "/api/v1/extensions/nope/-/auth", master, "")
	assertAuth(t, code == 404, "%d %v", code, out)
	toolsStat := func() error { _, err := os.Stat(h.extensions.reg.ToolsDir("example-auth")); return err }
	assertAuth(t, toolsStat() == nil, "%v", toolsStat())
	code, out = call(t, mux, "DELETE", "/api/v1/extensions/example-auth/-/", master, "")
	assertAuth(t, code == 200, "%d %v", code, out)
	assertAuth(t, os.IsNotExist(toolsStat()), "tools left behind: %v", toolsStat())
}

func TestExtensionAuthCommandSecretInput(t *testing.T) {
	oldTerm, oldRead := authIsTerminal, authReadPassword
	t.Cleanup(func() { authIsTerminal, authReadPassword = oldTerm, oldRead })
	gotCh := make(chan map[string]string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Step   string            `json:"step"`
			Values map[string]string `json:"values"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Step == "" {
			_, _ = w.Write([]byte(`{"step":"creds","fields":[{"name":"token","label":"Token","secret":true}]}`))
		} else {
			gotCh <- req.Values
			_, _ = w.Write([]byte(`{"done":true,"account":"me@example.com"}`))
		}
	}))
	t.Cleanup(srv.Close)
	errRead := errors.New("tty read failed")
	for _, tc := range []struct {
		name, readOut, stdinData, wantVal, wantLeft string
		usePipe, tty                                bool
		readErr                                     error
	}{
		{name: "empty TTY secret does not fall back to stdin", usePipe: true, tty: true, stdinData: "leaked\n", wantLeft: "leaked\n"},
		{name: "non-empty TTY secret trims and leaves stdin unread", usePipe: true, tty: true, readOut: " s3cr3t ", stdinData: "next\n", wantVal: "s3cr3t", wantLeft: "next\n"},
		{name: "non-TTY pipe secret reads from stdin", usePipe: true, stdinData: " piped-pipe \n", wantVal: "piped-pipe"},
		{name: "non-file stdin secret reads from stdin", stdinData: " piped-secret \n", wantVal: "piped-secret"},
		{name: "TTY ReadPassword error returns without falling back to stdin", usePipe: true, tty: true, readErr: errRead, stdinData: "leaked\n", wantLeft: "leaked\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			authIsTerminal = func(int) bool { return tc.tty }
			authReadPassword = func(int) ([]byte, error) { calls++; return []byte(tc.readOut), tc.readErr }
			var in io.Reader = strings.NewReader(tc.stdinData)
			if tc.usePipe {
				r, w, err := os.Pipe()
				assertAuth(t, err == nil, "pipe: %v", err)
				defer r.Close()
				_, _ = w.WriteString(tc.stdinData)
				_ = w.Close()
				in = r
			}
			err := extensionAuthCommand(context.Background(), &extensionClient{cfg: &Config{Listen: srv.Listener.Addr().String(), Token: "t"}, lang: i18n.En}, []string{"demo", "login"}, in, &bytes.Buffer{})
			assertAuth(t, errors.Is(err, tc.readErr), "err = %v, want %v", err, tc.readErr)
			assertAuth(t, (calls == 1) == tc.tty && (calls == 0 || calls == 1), "ReadPassword calls = %d, tty = %v", calls, tc.tty)
			if tc.readErr == nil {
				got := <-gotCh
				assertAuth(t, got["token"] == tc.wantVal && len(got) == 1, "submitted = %v, want token=%q", got, tc.wantVal)
			}
			left, _ := io.ReadAll(in)
			assertAuth(t, string(left) == tc.wantLeft, "unread stdin = %q, want %q", string(left), tc.wantLeft)
		})
	}
}
