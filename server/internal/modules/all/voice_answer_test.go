//go:build !persona_without_voice && !persona_core_only

package all

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/urgentcall"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modules/voice"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/update"
)

type answerHost struct {
	urgentcall.Host
	d *db.DB
}

func (h answerHost) Store() platform.Store        { return h.d }
func (answerHost) Lang(context.Context) i18n.Lang { return i18n.En }

const answerHeader = "X-Persona-Answerable-Calls"

// Build the marketplace executable for the real installed manifest, with the
// speech service and session directory confined to the test's loopback ports.
func serveMarketVoice(t *testing.T, d *db.DB, listen string, calls func(context.Context, string, bool) string) (*extmgr.Manager, string) {
	t.Helper()
	ctx := t.Context()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		var f map[string]any
		for wsjson.Read(r.Context(), c, &f) == nil {
			if f["type"] == "session.start" {
				_ = wsjson.Write(r.Context(), c, map[string]any{"type": "session.started", "session": map[string]any{}})
			}
		}
	}))
	t.Cleanup(up.Close)
	home, err := os.MkdirTemp("/tmp", "answer-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	src := filepath.Join("..", "..", "..", "..", "extensions", "voice")
	raw, err := os.ReadFile(filepath.Join(src, "persona-extension.json"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := extension.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := extension.ParseMarket(extension.Official.Spec)
	if err != nil {
		t.Fatal(err)
	}
	row := retiredMarketRow(m.ID, raw)
	row.Version = m.Version
	row.Origin = extension.MarketOrigin(extension.MarketID(spec), m.ID)
	row.MarketKey = extension.Official.SigningKey
	row.Granted, row.GrantedDigest = m.Permissions, extension.Digest(m)
	row.Config = json.RawMessage(fmt.Sprintf(`{"services":[{"_id":"local","name":"Local","kind":"live","url":"ws%s/v1/live","models":"live"}]}`, strings.TrimPrefix(up.URL, "http")))
	dir := filepath.Join(home, "extensions", "installed", row.StorageKey(), row.Version)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "persona-extension.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	build := exec.CommandContext(ctx, "go", "build", "-buildvcs=false", "-o", filepath.Join(dir, "bin", "voice-"+runtime.GOOS+"-"+runtime.GOARCH), ".")
	build.Dir = src
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	if err := d.PutExtension(ctx, row); err != nil {
		t.Fatal(err)
	}
	if err := d.PutSetting(ctx, "extension_sandbox", map[string]any{"seeded": true, "on": map[string]bool{m.ID: false}}); err != nil {
		t.Fatal(err)
	}
	socket := answerSocket(t, home)
	manager := extmgr.New(extmgr.Options{Dir: home, Store: d, Modules: answerModules(), Build: update.Build{Number: 209901010000},
		Config: &extmgr.Config{Token: "synthetic", Listen: listen,
			Extensions: []extmgr.ExtensionConfig{{ID: "other", Kind: "utility", Socket: socket}}},
		AnswerableCalls: func(ctx context.Context, ext string, full bool) string {
			if ext != m.ID || full {
				t.Errorf("market provider %q, hub credential %t", ext, full)
			}
			return calls(ctx, ext, full)
		},
	})
	startAnswerManager(t, manager)
	return manager, m.ID
}

func answerSocket(t *testing.T, home string) string {
	t.Helper()
	socket := filepath.Join(home, "listener.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ws" {
			w.Header().Set("Seen", r.Header.Get(answerHeader))
		}
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { _ = srv.Close() })
	return socket
}

func answerModules() moduleswitch.Set {
	var off []string
	for _, program := range builtinext.StandardExtensions(moduleswitch.Set{}) {
		if program.EnabledByDefault {
			off = append(off, program.Module)
		}
	}
	return moduleswitch.Off(off...)
}

func startAnswerManager(t *testing.T, manager *extmgr.Manager) {
	t.Helper()
	run, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- manager.Run(run) }()
	t.Cleanup(func() { cancel(); <-done })
	<-manager.Started()
}

// The session directory deliberately has no incoming-call lookup route.
func TestAnswerThroughMarketVoice(t *testing.T) {
	ctx := t.Context()
	d := retiredUninstallDB(t)
	var hidden atomic.Bool
	liveCalls := urgentcall.AnswerableCalls(urgentcall.New(answerHost{d: d}), d, time.Now,
		func(context.Context, string, []string) map[string]bool {
			return map[string]bool{"a1": !hidden.Load()}
		})
	hub := sessionHub(t)
	var reads atomic.Int32
	manager, provider := serveMarketVoice(t, d, hub.Listener.Addr().String(), func(ctx context.Context, ext string, hasHubCredential bool) string {
		reads.Add(1)
		return liveCalls(ctx, ext, hasHubCredential)
	})
	srv := httptest.NewServer(manager)
	t.Cleanup(srv.Close)
	cfg, err := voice.Merge(voice.Sources{HubJSON: []byte(`{"providers":[{"id":"dev","dialect":"fake"}]}`)})
	if err != nil {
		t.Fatal(err)
	}
	built := voice.New(cfg, hub.URL, "test", log.New(io.Discard, "", 0))
	local := httptest.NewServer(built.Handler())
	t.Cleanup(local.Close)
	base := "/api/v1/extensions/" + provider
	market := srv.URL + base + "/ws"
	start := func(t *testing.T, url, id, session string, onOpen func()) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		headers := http.Header{}
		headers.Set(extwire.HeaderRole, "full")
		headers.Set(extwire.HeaderDevice, "phone")
		if url == market {
			fake, _ := json.Marshal([]map[string]string{{"call_id": id, "conversation_id": session, "opening_line": "forged"}})
			headers.Set(answerHeader, base64.RawURLEncoding.EncodeToString(fake))
		} else if live := liveCalls(ctx, "direct", true); live != "" {
			headers.Set(answerHeader, live)
		}
		var c *websocket.Conn
		for { // the lazily started voice program answers 502 until its socket is up; retry like voice_avatar_socket_test
			var dialErr error
			c, _, dialErr = websocket.Dial(ctx, "ws"+strings.TrimPrefix(url, "http"), &websocket.DialOptions{HTTPHeader: headers})
			if dialErr == nil {
				break
			}
			if ctx.Err() != nil {
				t.Fatalf("WebSocket dial did not become ready: %v", dialErr)
			}
			select {
			case <-ctx.Done():
				t.Fatalf("WebSocket dial did not become ready: %v", dialErr)
			case <-time.After(20 * time.Millisecond):
			}
		}
		defer c.CloseNow()
		if onOpen != nil {
			onOpen()
		}
		if err := wsjson.Write(ctx, c, map[string]any{"type": "start", "protocol": 2, "mode": "call", "call_id": id, "target": map[string]string{"machine_id": "m", "session_id": session},
			"context_packet": map[string]string{"opening_line": "forged"}}); err != nil {
			t.Fatal(err)
		}
		for {
			var f map[string]any
			if err := wsjson.Read(ctx, c, &f); err != nil {
				t.Fatal(err)
			}
			switch f["type"] {
			case "ready":
				if f["call_id"] != id || !strings.Contains(fmt.Sprint(f["opening_line"]), "Network alert") {
					t.Fatalf("context: %v", f)
				}
				return "ready"
			case "error":
				return fmt.Sprint(f["code"])
			}
		}
	}
	call := db.UrgentCall{ID: "one", Conversation: "a1", Title: "Network alert", State: "ringing", CreatedAt: time.Now()}
	if err := d.InsertUrgentCall(ctx, call); err != nil {
		t.Fatal(err)
	}
	set := func(t *testing.T, state string, age time.Duration) {
		call.State, call.AnsweredAt = state, nil
		if age != 0 {
			answered := time.Now().Add(-age)
			call.AnsweredAt = &answered
		}
		if ok, err := d.UpdateUrgentCall(ctx, call); err != nil || !ok {
			t.Fatalf("set %s: %v, %v", state, ok, err)
		}
		call.Version++
	}
	t.Run("invisible call and forged header", func(t *testing.T) {
		hidden.Store(true)
		defer hidden.Store(false)
		if got := start(t, market, "one", "a1", nil); got != "call_invalid" {
			t.Fatalf("hidden call: %s", got)
		}
	})
	t.Run("answered between upgrade and start", func(t *testing.T) {
		got := start(t, market, "one", "a1", func() { set(t, "answered", time.Second) })
		if got != "ready" {
			t.Fatal(got)
		}
	})
	for _, tc := range []struct {
		name, state, id, session, want string
		age                            time.Duration
	}{
		{"reconnect", "answered", "one", "a1", "ready", time.Minute},
		{"ringing", "ringing", "one", "a1", "ready", 0},
		{"wrong conversation", "answered", "one", "a2", "call_invalid", time.Minute},
		{"forged ID", "ringing", "forged", "a1", "call_invalid", 0},
		{"expired", "answered", "one", "a1", "call_invalid", 5*time.Minute + time.Second},
		{"forged header after end", "ended", "one", "a1", "call_invalid", time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set(t, tc.state, tc.age)
			if got := start(t, market, tc.id, tc.session, nil); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
	t.Run("parity", func(t *testing.T) {
		// Compare the two handlers and the original independent four predicates,
		// including answers on either side of the first-frame deadline.
		rapid.Check(t, func(rt *rapid.T) {
			state := rapid.SampledFrom([]string{"ringing", "answered", "declined", "missed", "ended", "failed", "cancelled"}).Draw(rt, "state")
			age := time.Duration(rapid.IntRange(0, 600).Draw(rt, "seconds")) * time.Second
			if state == "ringing" || rapid.Bool().Draw(rt, "no answer time") {
				age = 0
			}
			if age == 5*time.Minute {
				age += time.Second
			} // The exact boundary uses an injected clock in TestAnswerCallAtFirstStart.
			id := rapid.SampledFrom([]string{"one", "missing"}).Draw(rt, "id")
			session := rapid.SampledFrom([]string{"a1", "a2"}).Draw(rt, "conversation")
			set(t, state, age)
			want := "call_invalid"
			if id == call.ID && (state == "ringing" || state == "answered") && age <= 5*time.Minute && session == call.Conversation {
				want = "ready"
			}
			a, b := start(t, market, id, session, nil), start(t, local.URL+"/ws", id, session, nil)
			if a != want || b != want {
				rt.Fatalf("market %s, built-in %s, want %s", a, b, want)
			}
		})
	})
	set(t, "ringing", 0)
	check := func(method, path, role, body string, upgrade bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/v1/extensions/"+path, strings.NewReader(body))
		switch role {
		case "extension":
			r.Header.Set(extwire.HeaderExtension, "caller")
			r.Header.Set(extwire.HeaderScopes, extension.ScopeCallPrefix+provider)
		case "pair":
			role = "full"
			r.Header.Set(extwire.HeaderPaired, "1")
		}
		r.Header.Set(extwire.HeaderRole, role)
		r.Header.Set(extwire.HeaderDevice, "phone")
		r.Header.Set(answerHeader, "forged")
		if upgrade {
			r.Header.Set("Connection", "Upgrade")
			r.Header.Set("Upgrade", "websocket")
		}
		w := httptest.NewRecorder()
		manager.ServeHTTP(w, r)
		return w
	}
	before := reads.Load()
	if w := check("GET", "other/ws", "full", "", true); w.Code != 200 || w.Header().Get("Seen") != "" {
		t.Fatalf("non-voice: %d %v", w.Code, w.Header())
	}
	if w := check("GET", provider+"/ws", "answer", "", true); w.Code != 403 {
		t.Fatalf("read only: %d", w.Code)
	}
	check("GET", provider+"/ws", "extension", "", true)
	check("GET", provider+"/ws", "pair", "", true)
	check("GET", provider+"/ws", "full", "", false)
	for _, leaf := range []string{"avatar/ws", "transcription/ws", "meeting-audio/ws", "info"} {
		check("GET", provider+"/"+leaf, "full", "", true)
	}
	if w := check("PUT", provider+"/-/enabled", "full", `{"enabled":false}`, false); w.Code != 200 {
		t.Fatalf("disable: %d %s", w.Code, w.Body)
	}
	if w := check("GET", provider+"/ws", "full", "", true); w.Code != 404 {
		t.Fatalf("disabled: %d", w.Code)
	}
	if reads.Load() != before {
		t.Fatal("read call context outside an app's voice handshake")
	}
}

// A configured provider can have any ID. The same full grant yields a hub
// credential only when the manager runs as the hub's local child.
func TestConfiguredVoiceAnswerCredential(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "answer-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	socket := answerSocket(t, home)
	hub := sessionHub(t)
	for _, tc := range []struct {
		name   string
		remote bool
		want   string
	}{
		{"child", false, "talk:all"},
		{"relayed", true, "talk:limited"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager := extmgr.New(extmgr.Options{Dir: filepath.Join(home, tc.name), Modules: answerModules(), HubRemote: tc.remote, HubURL: hub.URL,
				Config: &extmgr.Config{Listen: hub.Listener.Addr().String(), Token: "synthetic", Extensions: []extmgr.ExtensionConfig{{ID: "talk", Kind: "voice", Socket: socket}}},
				AnswerableCalls: func(_ context.Context, ext string, full bool) string {
					if full {
						return ext + ":all"
					}
					return ext + ":limited"
				},
			})
			startAnswerManager(t, manager)
			r := httptest.NewRequest(http.MethodGet, "/api/v1/extensions/talk/ws", nil)
			r.Header.Set(extwire.HeaderRole, "full")
			r.Header.Set(extwire.HeaderDevice, "phone")
			r.Header.Set("Connection", "Upgrade")
			r.Header.Set("Upgrade", "websocket")
			r.Header.Set(answerHeader, "forged")
			w := httptest.NewRecorder()
			manager.ServeHTTP(w, r)
			if got := w.Header().Get("Seen"); w.Code != 200 || got != tc.want {
				t.Fatalf("handshake %d: got %q, want %q", w.Code, got, tc.want)
			}
		})
	}
}
