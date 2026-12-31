//go:build !node_shard || node_larkgate

package node

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestLarkCheckProducesCleanGatewayCardSummary(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/agent/v1/conversations/7123456789":
			_, _ = w.Write([]byte(`{"item":{"id":"7123456789","name":"架构讨论群"}}`))
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	gate := proxiedGate(srv.URL + "/agent/v1")
	gate.Command = "ol"
	gate.Title = "飞书"
	gate.PathPrefix = "/agent/v1"

	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	fh.mu.Lock()
	fh.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: boolp(false)} }
	fh.mu.Unlock()
	n.setPolicy(proto.AssistantLark{Gates: []proto.CommandGate{gate}}, time.Now().Add(time.Hour))
	t.Cleanup(func() { n.gates().Close() })

	// 1) Resolved chat via gate HTTP
	cmdResolved := `ol POST /conversations/7123456789/messages '{"text":"CI 已通过","mentions":[{"userId":"42","name":"王五"}],"clientId":"11111111-1111-4111-8111-111111111111","expectedSenderId":"100001"}'`
	_, _, err := n.larkCheck(context.Background(), "s1", t.TempDir(), cmdResolved, proto.Interaction{SessionID: "s1", ExpiresAt: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	// 2) Unresolved chat (500 from gate) still produces clean summary
	cmdUnresolved := `ol POST /conversations/9988776655/messages '{"text":"稍后同步","clientId":"22222222-2222-4222-8222-222222222222"}'`
	_, _, err = n.larkCheck(context.Background(), "s1", t.TempDir(), cmdUnresolved, proto.Interaction{SessionID: "s1", ExpiresAt: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	cards := fh.interactions()
	if len(cards) != 2 {
		t.Fatalf("got %d cards, want 2", len(cards))
	}
	for _, want := range []string{"以你的身份在飞书上给「架构讨论群」发消息", "@提及：@王五", "CI 已通过"} {
		if !strings.Contains(cards[0].Summary, want) {
			t.Errorf("resolved card lacks %q:\n%s", want, cards[0].Summary)
		}
	}
	for _, unwanted := range []string{"POST /conversations/", "clientId", "expectedSenderId", "userId"} {
		if strings.Contains(cards[0].Summary, unwanted) {
			t.Errorf("resolved card exposes %q:\n%s", unwanted, cards[0].Summary)
		}
	}
	for _, want := range []string{"以你的身份在飞书上给「9988776655」发消息", "稍后同步"} {
		if !strings.Contains(cards[1].Summary, want) {
			t.Errorf("unresolved card lacks %q:\n%s", want, cards[1].Summary)
		}
	}
	for _, unwanted := range []string{"POST /conversations/", "clientId"} {
		if strings.Contains(cards[1].Summary, unwanted) {
			t.Errorf("unresolved card exposes %q:\n%s", unwanted, cards[1].Summary)
		}
	}
}
