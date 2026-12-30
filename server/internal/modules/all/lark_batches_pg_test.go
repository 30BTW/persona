//go:build !persona_without_lark && !persona_core_only

package all

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modules/lark"
)

// topicHost is the core as the lark module needs it for a to-do's topic lines; the calls go to the real manager.
type topicHost struct {
	lark.Host
	manager *larkManager
}

func (topicHost) ThreadOf(string) (string, string, bool)          { return "oc_group", "omt_topic", true }
func (topicHost) Hello(context.Context) assistantwire.Hello       { return assistantwire.Hello{Locale: "en"} }
func (topicHost) RunCtx() context.Context                         { return context.Background() }
func (topicHost) LinkNamer(context.Context) func(*url.URL) string { return nil }
func (topicHost) PutSetting(context.Context, string, any) error   { return nil }
func (topicHost) Setting(_ context.Context, _ string, out any) (bool, error) {
	return true, json.Unmarshal([]byte(`{"topics":{"oc_group/omt_topic":{"message_id":"om_anchor","at":"2099-01-01T00:00:00Z"}}}`), out)
}
func (topicHost) DeliverTopicLine(_ context.Context, _, _, _, _, _, _ string, send func() error) error {
	return send()
}
func (h topicHost) Call(ctx context.Context, method string, params, out any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	res, _, err := h.manager.AppCall(ctx, assistantwire.AppCall{AppID: assistantwire.AppFeishu, Method: method, Params: raw})
	if err != nil || out == nil {
		return err
	}
	return json.Unmarshal(res, out)
}

// Lines for a to-do's topic are due while a new host has yet to read whose bot it is. They stay, with what comes
// meanwhile, and go out once when it has. With the bot switched off they are dropped. The module, the manager, its client
// and the database are the real ones.
func TestTopicLinesWaitForANewHostToReadTheBot(t *testing.T) {
	for name, outage := range map[string]func(*larkStore) (over func()){
		"the read fails": func(s *larkStore) func() { s.fail.Store(true); return func() { s.fail.Store(false) } },
		"the read hangs": func(s *larkStore) func() {
			c := make(chan struct{})
			s.hold.Store(&c)
			return func() { s.hold.Store(nil); close(c) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := startLark(t)
			var due []func()
			fire := func() {
				now := due
				due = nil
				for _, f := range now {
					f()
				}
			}
			lines := func() *lark.Layer {
				return lark.New(topicHost{manager: m}, lark.Start{Logf: t.Logf, PostNow: time.Now, ChatNow: time.Now, Now: time.Now,
					PostLater: func(_ time.Duration, f func()) { due = append(due, f) }})
			}
			layer := lines()
			say := func(words string) {
				layer.ThreadPost("todo_example", assistantwire.ThreadEvent{Kind: assistantwire.ThreadDecision, Text: words})
			}
			m.role(true)
			over := outage(m.store)
			m.role(false)
			say("first decision")
			for range 2 {
				if fire(); len(due) != 1 || len(m.platform.replied()) != 0 {
					t.Fatalf("unread: %d looks to come, said %q", len(due), m.platform.replied())
				}
			}
			say("second decision")
			over()
			m.eventually("the line", func() bool { fire(); return len(m.platform.replied()) > 0 })
			fire()
			if got := m.platform.replied(); len(got) != 1 || !strings.Contains(got[0], "first decision") || !strings.Contains(got[0], "second decision") || len(due) != 0 {
				t.Fatalf("the topic got %q, %d looks to come", got, len(due))
			}

			m.bot(`{"enabled":false}`)
			layer = lines() // the status is kept for 3 s
			say("third decision")
			if fire(); len(due) != 0 {
				t.Fatal("a line waits for a bot that is off")
			}
			m.bot(`{"enabled":true}`)
			if fire(); len(m.platform.replied()) != 1 {
				t.Fatalf("a dropped line came: %q", m.platform.replied())
			}
		})
	}
}
