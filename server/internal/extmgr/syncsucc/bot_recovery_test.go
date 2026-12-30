package syncsucc_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extmgr/syncsucc"
	"github.com/nwverse/persona/server/internal/testkit"
)

type unreadBot struct {
	*db.DB
	fail   atomic.Bool
	failed atomic.Int32
}

func (s *unreadBot) SettingWithTenure(ctx context.Context, key, capability string, out any) (capabilitywire.Tenure, error) {
	if s.fail.Load() {
		s.failed.Add(1)
		return capabilitywire.Tenure{}, errors.New("synthetic outage")
	}
	return s.DB.SettingWithTenure(ctx, key, capability, out)
}

// Nothing arrives while the bot is disconnected and nobody opens a page. After a promotion whose read failed, the
// meetings layer's look every minute reads again, and the bot connects.
func TestADisconnectedBotReadsAgainByItself(t *testing.T) {
	if !botport.InBuild() {
		t.Skip("the lark module is not in this build")
	}
	testkit.Slow(t, "waits for the meetings layer's look, once a minute")
	var asked atomic.Int32
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/callback/ws/endpoint") {
			asked.Add(1)
		}
		_, _ = w.Write([]byte(`{"code":1,"msg":"nothing here"}`))
	}))
	t.Cleanup(platform.Close)
	store := &unreadBot{DB: openStore(t)}
	m := startManagedWith(t, store, func(c *extmgr.Config) {
		c.Bots.Feishu.AppID, c.Bots.Feishu.AppSecret, c.Bots.Feishu.Domain = "cli_example", "synthetic", platform.URL
	}, extmgr.FeishuBotSettings{Enabled: true})
	role := func(standby bool) {
		raw, _ := json.Marshal(assistantwire.Hello{Assistant: assistantwire.Placement{Standby: standby}})
		m.manager.Hello(raw)
	}
	// within asks ok until it says yes or d is over.
	within := func(d time.Duration, ok func() bool) bool {
		tick, end := time.NewTicker(50*time.Millisecond), time.After(d)
		defer tick.Stop()
		for !ok() {
			select {
			case <-tick.C:
			case <-end:
				return false
			}
		}
		return true
	}
	if !within(10*time.Second, func() bool { return asked.Load() > 0 }) {
		t.Fatal("the bot did not connect")
	}
	time.Sleep(2 * time.Second) // sleep-ok: the meeting service asks every second until it has restored; then only the look every minute is left
	role(true)
	store.fail.Store(true)
	role(false)
	// The read comes after the old connection ended, so nothing of it is left to ask the platform.
	if !within(10*time.Second, func() bool { return store.failed.Load() > 0 }) {
		t.Fatal("the new host did not read")
	}
	before := asked.Load()
	again := func() bool { return asked.Load() != before }
	if within(time.Second, again) {
		t.Fatal("connected although the bot is unread")
	}
	store.fail.Store(false)
	if !within(75*time.Second, again) {
		t.Fatal("the bot did not come back by itself")
	}
}

// A local package stored with the hub's own channel id, from before the rule or put there by hand, neither runs nor
// shows as a channel.
func TestAStoredPackageCannotKeepTheHubsChannel(t *testing.T) {
	store := openStore(t)
	files := packageFiles(t, "lark", "1.0.0", `"activation_events":["on_startup"],"contributes":{"channel":[
		{"id":"feishu","name":"Taken","kind":"im","capabilities":{}},{"id":"examplechat","name":"Ordinary","kind":"im","capabilities":{}}]}`)
	now := time.Now().UTC()
	if err := store.PutExtension(t.Context(), extension.Record{ID: "lark", Source: extension.SourceInstalled, Origin: "dir:/packages/lark",
		Version: "1.0.0", Manifest: json.RawMessage(files[extension.ManifestFile]), Enabled: true, InstalledAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	m := startManaged(t, store)
	raw, _, err := m.manager.AppCall(t.Context(), assistantwire.AppCall{AppID: assistantwire.AppChannels, Method: assistantwire.ChannelsList})
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Channels []struct{ ID, Name, Plugin string } `json:"channels"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	for _, c := range list.Channels {
		if c.ID == "feishu" && c.Plugin != "" {
			t.Errorf("the package shows as the hub's channel: %+v", c)
		}
	}
	if status := m.do("GET", "/api/v1/extensions/lark/-/", nil, http.StatusOK)["status"]; status == "running" {
		t.Errorf("it is %v", status)
	}
}

// The signed successor may be installed before it has the bot. Until it does, the hub calls it for nothing: no message,
// edit or typing hint. Once it is the saved owner the same calls get as far as its program, which is not here.
func TestTheHubCallsOnlyTheOwnersProgram(t *testing.T) {
	if !botport.InBuild() {
		t.Skip("the lark module is not in this build")
	}
	spec, err := extension.ParseMarket(extension.Official.Spec)
	if err != nil {
		t.Fatal(err)
	}
	for _, owns := range []bool{false, true} {
		t.Run(map[bool]string{false: "built-in owner", true: "extension owner"}[owns], func(t *testing.T) {
			store := openStore(t)
			files := packageFiles(t, "lark", "1.0.0", `"activation_events":["on_startup"],"contributes":{"channel":[
				{"id":"feishu","name":"Successor","kind":"im","capabilities":{}}]}`)
			now := time.Now().UTC()
			if err := store.PutExtension(t.Context(), extension.Record{ID: "lark", Source: extension.SourceInstalled,
				Origin: extension.MarketOrigin(extension.MarketID(spec), "lark"), MarketKey: extension.Official.SigningKey,
				Version: "1.0.0", Manifest: json.RawMessage(files[extension.ManifestFile]), Enabled: true, InstalledAt: now, UpdatedAt: now}); err != nil {
				t.Fatal(err)
			}
			if owns {
				if _, err := store.ChangeCapabilityOwner(t.Context(), "lark.bot", capabilitywire.FirstTenure(), capabilitywire.OwnerExtension,
					"lark", func(pgx.Tx) error { return nil }); err != nil {
					t.Fatal(err)
				}
			}
			m := startManaged(t, store)
			for _, method := range []string{assistantwire.ChannelsSend, assistantwire.ChannelsEdit, assistantwire.ChannelsTyping} {
				t.Run(method, func(t *testing.T) {
					t.Parallel() // a send that fails is tried again for 7 s
					_, _, err := m.manager.AppCall(t.Context(), assistantwire.AppCall{AppID: assistantwire.AppChannels, Method: method,
						Params: json.RawMessage(`{"channel":"feishu","ref":"r1","text":"hello","on":true}`)})
					if err == nil || errors.Is(err, syncsucc.ErrNotOwner) == owns {
						t.Errorf("owner %v: %v", owns, err)
					}
				})
			}
		})
	}
}
