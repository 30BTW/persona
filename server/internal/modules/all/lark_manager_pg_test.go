//go:build !persona_without_lark && !persona_core_only

package all

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/extensions/lark/botcodec"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func storageDB(t *testing.T) *db.DB {
	t.Helper()
	address := os.Getenv(dbtest.Env)
	if address == "" {
		t.Skip(dbtest.Env + " not set")
	}
	d, err := db.Open(t.Context(), address, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	if err := d.TruncateForTest(t.Context()); err != nil {
		t.Fatal(err)
	}
	return d
}

// larkPlatform is a made-up open platform: it takes the bot's calls and holds its long connections.
type larkPlatform struct {
	*httptest.Server
	conns   chan *websocket.Conn
	ended   chan struct{} // one for each connection that is over
	mu      sync.Mutex
	replies []string       // the bodies of the replies under om_anchor
	answers map[string]int // the code each event was answered with
}

func newLarkPlatform(t *testing.T) *larkPlatform {
	t.Helper()
	p := &larkPlatform{conns: make(chan *websocket.Conn, 8), ended: make(chan struct{}, 8), answers: map[string]int{}}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/ws":
			p.serve(w, r)
			return
		case strings.HasPrefix(r.URL.Path, "/callback/ws/endpoint"):
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"URL": "ws" + strings.TrimPrefix(p.URL, "http") + "/ws?device_id=d&service_id=9"}})
			return
		case strings.HasSuffix(r.URL.Path, "/om_anchor/reply"):
			body, _ := io.ReadAll(r.Body)
			p.mu.Lock()
			p.replies = append(p.replies, string(body))
			p.mu.Unlock()
		}
		_, _ = w.Write([]byte(`{"code":0,"tenant_access_token":"synthetic","expire":7200,"data":{"message_id":"om_line","items":[{"message_id":"om_anchor","chat_id":"oc_group"}]},"bot":{"open_id":"ou_bot"}}`))
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *larkPlatform) serve(w http.ResponseWriter, r *http.Request) {
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { p.ended <- struct{}{} }()
	p.conns <- c
	for {
		_, raw, err := c.Read(context.Background())
		if err != nil {
			return
		}
		f, err := botcodec.UnmarshalFrame(raw)
		if err != nil || f.Method != botcodec.FrameData {
			continue
		}
		var answer struct {
			Code int `json:"code"`
		}
		_ = json.Unmarshal(f.Payload, &answer)
		p.mu.Lock()
		p.answers[f.Header("message_id")] = answer.Code
		p.mu.Unlock()
	}
}

func (p *larkPlatform) answered(id string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.answers[id]
}

func (p *larkPlatform) replied() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.replies)
}

// larkStore is the database with reads and saves of the bot's settings that can fail or wait.
type larkStore struct {
	*db.DB
	fail   atomic.Bool
	hold   atomic.Pointer[chan struct{}] // a read waits until it is closed
	save   atomic.Pointer[heldSave]      // the next save waits
	audits atomic.Pointer[func()]        // runs in the next audit, which is written with no lock held
}

type heldSave struct{ under, release chan struct{} }

func (s *larkStore) SettingWithTenure(ctx context.Context, key, capability string, out any) (capabilitywire.Tenure, error) {
	if c := s.hold.Load(); c != nil {
		select {
		case <-*c:
		case <-ctx.Done():
			return capabilitywire.Tenure{}, ctx.Err()
		}
	}
	if s.fail.Load() {
		return capabilitywire.Tenure{}, errors.New("synthetic outage")
	}
	return s.DB.SettingWithTenure(ctx, key, capability, out)
}

func (s *larkStore) PutSetting(ctx context.Context, key string, v any) error {
	if key == "bots.feishu" {
		if h := s.save.Swap(nil); h != nil {
			close(h.under)
			<-h.release
		}
	}
	return s.DB.PutSetting(ctx, key, v)
}

func (s *larkStore) AddExtensionAudit(ctx context.Context, id, action, actor string, detail json.RawMessage) error {
	if f := s.audits.Swap(nil); f != nil {
		(*f)()
	}
	return s.DB.AddExtensionAudit(ctx, id, action, actor, detail)
}

type larkManager struct {
	*extmgr.Manager
	t        *testing.T
	store    *larkStore
	platform *larkPlatform
	mu       sync.Mutex
	taken    []string // the owner's messages the assistant was given
}

// startLark is a real manager with the real Lark module on a real database, its bot paired.
func startLark(t *testing.T) *larkManager {
	t.Helper()
	m := &larkManager{t: t, store: &larkStore{DB: storageDB(t)}, platform: newLarkPlatform(t)}
	lease, err := m.store.AcquireManagerWriterLease(t.Context(), "lark-manager-test", 5*time.Minute)
	if err != nil || lease == nil {
		t.Fatalf("writer lease: %v", err)
	}
	m.store.SetWriterLease(lease)
	if err := m.store.PutSetting(t.Context(), "bots.feishu", extmgr.FeishuBotSettings{Enabled: true, Features: extmgr.BotFeatures{Main: true},
		Owner:      &extmgr.BotOwner{OpenID: "ou_owner", ChatID: "oc_owner", At: time.Unix(1, 0).UTC()},
		TopicChats: []extmgr.BotChat{{ChatID: "oc_group"}}}); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("", "lm-") // short: sockets live under it
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	config := &extmgr.Config{Listen: ":18660", Token: "synthetic", PublicURL: "http://hub.example:18660"}
	config.Bots.Feishu.AppID, config.Bots.Feishu.AppSecret, config.Bots.Feishu.Domain = "cli_example", "synthetic", m.platform.URL
	m.Manager = extmgr.New(extmgr.Options{Dir: filepath.Join(dir, "home"), Store: m.store, Lang: func() i18n.Lang { return i18n.En },
		Config: config, Logf: func(string, ...any) {},
		Assistant: func(_ context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
			if method == assistantwire.MethodFeishuMessage {
				m.mu.Lock()
				m.taken = append(m.taken, string(params))
				m.mu.Unlock()
			}
			return json.RawMessage(`{}`), nil
		}})
	run, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- m.Run(run) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case <-m.Started():
	case <-time.After(30 * time.Second):
		t.Fatal("the manager did not start")
	}
	return m
}

func (m *larkManager) role(standby bool) {
	raw, _ := json.Marshal(assistantwire.Hello{Assistant: assistantwire.Placement{Standby: standby}})
	m.Hello(raw)
}

func (m *larkManager) bot(change string) {
	r := httptest.NewRequestWithContext(context.Background(), http.MethodPut, "/api/v1/bots/feishu", strings.NewReader(change))
	r.Header.Set(extwire.HeaderRole, "full")
	r.Header.Set(extwire.HeaderOwner, "1")
	r.Header.Set(extwire.HeaderAdmin, "1")
	w := httptest.NewRecorder()
	if m.ServeHTTP(w, r); w.Code != http.StatusOK {
		m.t.Errorf("%s: %d %s", change, w.Code, w.Body)
	}
}

func (m *larkManager) eventually(what string, ok func() bool) {
	m.t.Helper()
	tick, end := time.NewTicker(2*time.Millisecond), time.After(15*time.Second)
	defer tick.Stop()
	for !ok() {
		select {
		case <-tick.C:
		case <-end:
			m.t.Fatalf("waited in vain for %s", what)
		}
	}
}

func (m *larkManager) connection() *websocket.Conn {
	m.t.Helper()
	select {
	case c := <-m.platform.conns:
		return c
	case <-time.After(15 * time.Second):
		m.t.Fatal("the bot did not connect")
		return nil
	}
}

// delivers has the platform bring the owner's message id.
func (m *larkManager) delivers(c *websocket.Conn, id string) {
	m.t.Helper()
	payload := fmt.Sprintf(`{"schema":"2.0","header":{"event_id":"ev_%[1]s","event_type":"im.message.receive_v1","app_id":"cli_example"},"event":{
		"sender":{"sender_id":{"open_id":"ou_owner"},"sender_type":"user"},"message":{"message_id":%[1]q,"chat_id":"oc_owner","chat_type":"p2p","message_type":"text",
		"content":"{\"text\":\"hello\"}","create_time":"%[2]d"}}}`, id, time.Now().UnixMilli())
	f := &botcodec.Frame{Service: 9, Method: botcodec.FrameData, Payload: []byte(payload),
		Headers: []botcodec.Header{{Key: "type", Value: "event"}, {Key: "message_id", Value: id}}}
	if err := c.Write(context.Background(), websocket.MessageBinary, f.Marshal()); err != nil {
		m.t.Fatal(err)
	}
}

func (m *larkManager) given(id string) (n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range m.taken {
		n += min(1, strings.Count(p, `"`+id+`"`))
	}
	return n
}

// waits says whether the manager's function fn waits for a lock.
func waits(fn string) bool {
	buf := make([]byte, 16<<20)
	for g := range strings.SplitSeq(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
		if strings.Contains(g, "[sync.Mutex.Lock") && strings.Contains(g, "extmgr.(*Manager)."+fn+"(") {
			return true
		}
	}
	return false
}

// A message comes just as the bot goes away, and its turn at the bot is right after the bot went. The old connection does
// not acknowledge it, so the platform brings it again.
func TestAMessageAsTheBotGoesIsNotAcknowledged(t *testing.T) {
	for name, c := range map[string]struct {
		leave func(*larkManager)
		in    string // what takes the bot away
		back  func(*larkManager)
	}{
		"standby":      {func(m *larkManager) { m.role(true) }, "followRole", func(m *larkManager) { m.role(false) }},
		"switched off": {func(m *larkManager) { m.bot(`{"enabled":false}`) }, "restartBot", func(m *larkManager) { m.bot(`{"enabled":true}`) }},
		"another app": {func(m *larkManager) {
			m.bot(fmt.Sprintf(`{"app_id":"cli_new","app_secret":"synthetic","domain":%q}`, m.platform.URL))
		}, "restartBot", nil},
	} {
		t.Run(name, func(t *testing.T) {
			m := startLark(t)
			conn := m.connection()
			m.delivers(conn, "om_before")
			m.eventually("the first message", func() bool { return m.platform.answered("om_before") == 200 && m.given("om_before") == 1 })

			// The bot's lock is held by a save, and whoever comes for it then gets it in turn.
			held := &heldSave{under: make(chan struct{}), release: make(chan struct{})}
			hold := func() {
				m.store.save.Store(held)
				go m.bot(`{"features":{"cards":true}}`)
				<-held.under
			}
			if c.in == "followRole" {
				hold()
			} else {
				m.store.audits.Store(&hold) // the change is saved by then, and the connection comes next
			}
			left := make(chan struct{})
			go func() { defer close(left); c.leave(m) }()
			<-held.under
			m.eventually("the bot to go", func() bool { return waits(c.in) })
			m.delivers(conn, "om_between")
			m.eventually("the message to wait", func() bool { return waits("botEventFrom") })
			close(held.release)
			<-left
			select {
			case <-m.platform.ended:
			case <-time.After(15 * time.Second):
				t.Fatal("the old connection did not end")
			}
			if code := m.platform.answered("om_between"); code != 0 || m.given("om_between") != 0 {
				t.Fatalf("the old connection answered %d; the assistant has it %d times", code, m.given("om_between"))
			}
			if c.back == nil {
				m.connection()
				return
			}
			c.back(m)
			m.delivers(m.connection(), "om_between")
			m.eventually("the message brought again", func() bool { return m.platform.answered("om_between") == 200 && m.given("om_between") == 1 })
		})
	}
}
