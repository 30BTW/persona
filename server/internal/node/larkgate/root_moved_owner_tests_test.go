package larkgate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestGateBodyLiteralFollowsTheShell(t *testing.T) {
	gates := []proto.CommandGate{proxiedGate("http://example.invalid")}
	for _, c := range []struct {
		cmd     string
		literal bool
	}{
		{`ex POST /conversations/X/messages '{"text":"$5"}'`, true},
		{`timeout 5 ex POST /conversations/X/messages '{"text":"$5"}'`, true},
		{`env A=1 ex POST /conversations/X/messages '{"text":"$5"}'`, true},
		{`A=1 ex POST /conversations/X/messages '{"text":"$5"}' | jq .`, true},
		{`ex POST /conversations/X/messages --data='{"text":"$5"}'`, true},
		{`ex POST /conversations/X/messages -s -d '{"text":"$5"}'`, true},
		{`bash -c "ex POST /conversations/X/messages '{\"text\":\"\$5\"}'"`, true},
		{`sh -c 'ex POST /conversations/X/messages '\''{"text":"$5"}'\'`, true},
		{`ex POST /conversations/X/messages "{\"text\":\"$5\"}"`, false},
		{`ex POST /conversations/X/messages '{"text":"'"$5"'"}'`, false},
		{`ex POST /conversations/X/messages "{\"text\":\"${HOME}\"}"`, false},
		{`ex POST /conversations/X/messages --data="{\"text\":\"$5\"}"`, false},
		{`sh -c "ex POST /conversations/X/messages '{\"text\":\"$MSG\"}'"`, false},
		{`eval "ex POST /conversations/X/messages '{\"text\":\"$MSG\"}'"`, false},
		{`ssh host "ex POST /conversations/X/messages '{\"text\":\"$MSG\"}'"`, false},
		{`ex POST /conversations/X/messages '{"text":"no dollar"}'`, false}, // nothing to prove: bound as before
	} {
		v := ClassifyLark(c.cmd, gates, t.TempDir(), nil)
		if len(v.Calls) != 1 {
			t.Errorf("%s: %d calls (deny %q)", c.cmd, len(v.Calls), v.Deny)
			continue
		}
		if got := v.Calls[0].BodyLiteral; got != c.literal {
			t.Errorf("%s: bodyLiteral %v, want %v (body %q)", c.cmd, got, c.literal, v.Calls[0].Body)
		}
	}
}

func TestLarkDecisionBodyMatchesAndOpaquePrecedence(t *testing.T) {
	// Type-strict, missing-key-safe, exact-number BodyMatches.
	if BodyMatches(map[string]any{"receive_id": nil}, `{}`) {
		t.Fatal("missing key matched nil rule")
	}
	if BodyMatches(map[string]any{"text": "<nil>"}, `{}`) {
		t.Fatal("missing key matched <nil> rule")
	}
	if BodyMatches(map[string]any{"type": "1"}, `{"type":1}`) {
		t.Fatal("string rule matched JSON number")
	}
	if BodyMatches(map[string]any{"flag": "true"}, `{"flag":true}`) {
		t.Fatal("string rule matched JSON bool")
	}
	if BodyMatches(map[string]any{"id": json.Number("9007199254740993")}, `{"id":9007199254740992}`) {
		t.Fatal("64-bit integer precision lost in BodyMatches")
	}
	if !BodyMatches(map[string]any{"count": 1000000}, `{"count":1000000}`) {
		t.Fatal("exact integer 1000000 did not match")
	}
	if !BodyMatches(map[string]any{"count": float64(1000000)}, `{"count":1000000}`) {
		t.Fatal("float64 1000000 from JSON config did not match")
	}

	// Auth-less gate: duplicate/opaque/case-variant body must not bypass body-scoped deny before allow.
	noAuth := proto.AssistantLark{Gates: []proto.CommandGate{{
		Command: "ex",
		Rules: []proto.LarkRule{
			{Method: "POST", Path: "/messages", Body: map[string]any{"receive_id": "oc_secret"}, Action: "deny"},
			{Method: "POST", Path: "/messages", Action: "allow"},
		},
	}}}
	for _, bad := range []string{
		`{"receive_id":"oc_secret","receive_id":"oc_safe"}`,
		`{"RECEIVE_ID":"oc_secret"}`,
		`receive_id=oc_secret`,
	} {
		if got := LarkDecision(noAuth, LarkCall{Gate: 0, Method: "POST", Path: "/messages", Body: bad, BodyLiteral: true}); got != "deny" {
			t.Fatalf("auth-less gate with %q = %q, want deny", bad, got)
		}
	}

	// Precedence matrix for decideLarkOpaqueBody.
	cases := []struct {
		name  string
		rules []proto.LarkRule
		call  LarkCall
		want  string
	}{
		{
			name: "body deny before body-independent confirm stays deny",
			rules: []proto.LarkRule{
				{Method: "POST", Path: "/m", Body: map[string]any{"k": "v"}, Action: "deny"},
				{Method: "POST", Path: "/m", Action: "confirm"},
			},
			call: LarkCall{Gate: 0, Method: "POST", Path: "/m", OpaqueBody: true},
			want: "deny",
		},
		{
			name: "body allow before unconditional deny stays deny",
			rules: []proto.LarkRule{
				{Method: "POST", Path: "/m", Body: map[string]any{"k": "v"}, Action: "allow"},
				{Method: "POST", Path: "/m", Action: "deny"},
			},
			call: LarkCall{Gate: 0, Method: "POST", Path: "/m", OpaqueBody: true},
			want: "deny",
		},
		{
			name: "unconditional allow before body deny stays allow",
			rules: []proto.LarkRule{
				{Method: "POST", Path: "/m", Action: "allow"},
				{Method: "POST", Path: "/m", Body: map[string]any{"k": "v"}, Action: "deny"},
			},
			call: LarkCall{Gate: 0, Method: "POST", Path: "/m", OpaqueBody: true},
			want: "allow",
		},
		{
			name: "cardFreeRead GET without body rules stays allow with opaque body",
			rules: []proto.LarkRule{
				{Method: "*", Path: "/**", Action: "confirm"},
			},
			call: LarkCall{Gate: 0, Method: "GET", Path: "/items", OpaqueBody: true},
			want: "allow",
		},
		{
			name: "GET with body-scoped confirm cannot take cardFreeRead with opaque body",
			rules: []proto.LarkRule{
				{Method: "GET", Path: "/items", Body: map[string]any{"all": true}, Action: "confirm"},
				{Method: "*", Path: "/**", Action: "confirm"},
			},
			call: LarkCall{Gate: 0, Method: "GET", Path: "/items", OpaqueBody: true},
			want: "confirm",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := proto.AssistantLark{Gates: []proto.CommandGate{{Command: "ex", Rules: tc.rules}}}
			if got := LarkDecision(cfg, tc.call); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLarkCallCanBypassFailsClosedOnOpaqueOrAmbiguousBody(t *testing.T) {
	bodyConfirmRules := []proto.LarkRule{
		{Method: "POST", Path: "/notes", Body: map[string]any{"public": true}, Action: "confirm"},
		{Method: "*", Path: "/**", Action: "confirm"},
	}
	bodyAllowOnlyRules := []proto.LarkRule{
		{Method: "POST", Path: "/conversations", Body: map[string]any{"type": "p2p"}, Action: "allow"},
		{Method: "*", Path: "/**", Action: "confirm"},
	}
	unconditionalAllowFirst := []proto.LarkRule{
		{Method: "POST", Path: "/notes", Action: "allow"},
		{Method: "POST", Path: "/notes", Body: map[string]any{"public": true}, Action: "confirm"},
	}
	cases := []struct {
		name  string
		rules []proto.LarkRule
		call  LarkCall
		want  bool
	}{
		{
			name:  "clean non-matching body bypasses via catch-all",
			rules: bodyConfirmRules,
			call:  LarkCall{Gate: 0, Method: "POST", Path: "/notes", Body: `{"public":false}`, BodyLiteral: true},
			want:  true,
		},
		{
			name:  "matching body-scoped confirm still asks",
			rules: bodyConfirmRules,
			call:  LarkCall{Gate: 0, Method: "POST", Path: "/notes", Body: `{"public":true}`, BodyLiteral: true},
			want:  false,
		},
		{
			name:  "opaque body fails closed on body-scoped confirm",
			rules: bodyConfirmRules,
			call:  LarkCall{Gate: 0, Method: "POST", Path: "/notes", OpaqueBody: true},
			want:  false,
		},
		{
			name:  "duplicate-key body fails closed on body-scoped confirm",
			rules: bodyConfirmRules,
			call:  LarkCall{Gate: 0, Method: "POST", Path: "/notes", Body: `{"public":false,"public":true}`, BodyLiteral: true},
			want:  false,
		},
		{
			name:  "case-variant key fails closed on body-scoped confirm",
			rules: bodyConfirmRules,
			call:  LarkCall{Gate: 0, Method: "POST", Path: "/notes", Body: `{"PUBLIC":true}`, BodyLiteral: true},
			want:  false,
		},
		{
			name:  "auth-less file body fails closed on body-scoped confirm",
			rules: bodyConfirmRules,
			call:  LarkCall{Gate: 0, Method: "POST", Path: "/notes", Body: `{"public":false}`, FileBody: true},
			want:  false,
		},
		{
			name:  "auth-less file body still bypasses when only body-scoped allow precedes catch-all",
			rules: bodyAllowOnlyRules,
			call:  LarkCall{Gate: 0, Method: "POST", Path: "/conversations", Body: `{"type":"group"}`, FileBody: true},
			want:  true,
		},
		{
			name:  "unconditional allow before body-scoped confirm still bypasses opaque body",
			rules: unconditionalAllowFirst,
			call:  LarkCall{Gate: 0, Method: "POST", Path: "/notes", OpaqueBody: true},
			want:  true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gates := []proto.CommandGate{{Command: "ex", Rules: tc.rules}}
			if got := LarkCallCanBypass(gates, tc.call); got != tc.want {
				t.Fatalf("LarkCallCanBypass = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestParseGateCallRejectsTraversalAndAmbiguousPaths(t *testing.T) {
	g := proxiedGate("http://example.invalid")
	g.PathPrefix = "/agent/v1"
	bad := []string{
		"/agent/v1//maintenance/export",
		"/agent/v1/./maintenance/export",
		"/agent/v1/chats/../maintenance/export",
		"/agent/v1/chats/%2e%2e/maintenance/export",
		"/agent/v1/maintenance%2fexport",
		"/agent/v1/maintenance%5cexport",
		"/agent/v1/maintenance/export%23/safe",
		"/agent/v1/maintenance/export%3f/safe",
		"//secrets/key",
	}
	for _, raw := range bad {
		if _, _, ok := ParseGateCall(g, []string{http.MethodGet, raw}, nil, nil, t.TempDir(), nil); ok {
			t.Errorf("ParseGateCall accepted ambiguous/traversal path %q", raw)
		}
	}
	for _, good := range []string{
		"/agent/v1/me",
		"/agent/v1/conversations/a%20b/messages?limit=10",
		"conversations/feed-1/messages/",
	} {
		if _, _, ok := ParseGateCall(g, []string{http.MethodGet, good}, nil, nil, t.TempDir(), nil); !ok {
			t.Errorf("ParseGateCall rejected legitimate path %q", good)
		}
	}
}

func TestGateCallBindsTheActualAgentAPIAccount(t *testing.T) {
	g := proxiedGate("http://example.invalid")
	g.PathPrefix = "/agent/v1"
	for _, tc := range []struct {
		name    string
		env     []string
		args    []string
		account string
	}{
		{name: "query", args: []string{"POST", "/messages?ol_account=2", `{}`}, account: "2"},
		{name: "environment", env: []string{"EXAMPLE_ACCOUNT=2"}, args: []string{"POST", "/messages?ol_account=3", `{}`}, account: "2"},
		{name: "header first", env: []string{"EXAMPLE_ACCOUNT=2"}, args: []string{"POST", "/messages?ol_account=4", `{}`, "-H", "x-example-account: 3"}, account: "3"},
		{name: "primary", env: []string{"EXAMPLE_ACCOUNT=1"}, args: []string{"POST", "/messages", `{}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call, deny, ok := ParseGateCall(g, tc.args, nil, tc.env, t.TempDir(), nil)
			if !ok || deny != "" || call.Account != tc.account {
				t.Fatalf("ParseGateCall = %+v, ok=%v deny=%q, want account %q", call, ok, deny, tc.account)
			}
		})
	}
}

func TestGateURLQueryLiteralDollarNeedsNoExpansion(t *testing.T) {
	c, deny, ok := ParseGateCall(proxiedGate("http://example.invalid"),
		[]string{"POST", "/notes/N1", `{"text":"n"}`, "--url-query", "a=cost$"}, nil, nil, t.TempDir(), nil)
	if !ok || deny != "" {
		t.Fatalf("ParseGateCall = ok %v, deny %q", ok, deny)
	}
	if c.QueryUnknown || c.Query != "a=cost%24" {
		t.Errorf("ParseGateCall query = %q, unknown %v; want literal dollar a=cost%%24", c.Query, c.QueryUnknown)
	}
}

func TestLarkCardContextGateSafetyBoundaries(t *testing.T) {
	t.Run("does not follow redirects or leak credentials", func(t *testing.T) {
		var leakedAuth atomic.Bool
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" {
				leakedAuth.Store(true)
			}
			_, _ = w.Write([]byte(`{"item":{"name":"Redirected"}}`))
		}))
		defer target.Close()

		front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/steal", http.StatusFound)
		}))
		defer front.Close()

		cfg := proto.AssistantLark{Gates: []proto.CommandGate{proxiedGate(front.URL)}}
		got := LarkCardContexts(context.Background(), nil, cfg, []LarkCall{{
			Gate: 0, Method: "POST", Path: "/conversations/7123/messages", Body: `{"text":"hi"}`,
		}})[0]
		if got.OK {
			t.Fatalf("redirect unexpectedly succeeded: %+v", got)
		}
		if leakedAuth.Load() {
			t.Fatal("redirect leaked Authorization header to another host")
		}
	})

	t.Run("respects explicit deny rule on metadata GET", func(t *testing.T) {
		var hit atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hit.Add(1)
			_, _ = w.Write([]byte(`{"item":{"name":"Secret"}}`))
		}))
		defer srv.Close()

		cfg := proto.AssistantLark{Gates: []proto.CommandGate{proxiedGate(srv.URL, proto.LarkRule{
			Method: "GET", Path: "/conversations/*", Action: "deny",
		})}}
		got := LarkCardContexts(context.Background(), nil, cfg, []LarkCall{{
			Gate: 0, Method: "POST", Path: "/conversations/7123/messages", Body: `{"text":"hi"}`,
		}})[0]
		if got.OK || hit.Load() != 0 {
			t.Fatalf("denied GET was still executed: got=%+v hits=%d", got, hit.Load())
		}
	})

	t.Run("respects confirm rule and unallowed GET rules", func(t *testing.T) {
		var hit atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hit.Add(1)
			_, _ = w.Write([]byte(`{"item":{"name":"NeedsConfirm"}}`))
		}))
		defer srv.Close()

		confirmGate := proxiedGate(srv.URL, proto.LarkRule{Method: "GET", Path: "/conversations/*", Action: "confirm"})
		noRulesGate := proxiedGate(srv.URL)
		noRulesGate.Rules = nil
		for _, g := range []proto.CommandGate{confirmGate, noRulesGate} {
			got := LarkCardContexts(context.Background(), nil, proto.AssistantLark{Gates: []proto.CommandGate{g}}, []LarkCall{{
				Gate: 0, Method: "POST", Path: "/conversations/7123/messages", Body: `{"text":"hi"}`,
			}})[0]
			if got.OK || hit.Load() != 0 {
				t.Fatalf("unallowed/confirm GET was executed: got=%+v hits=%d", got, hit.Load())
			}
		}
	})

	t.Run("fails open quickly on hanging gate server", func(t *testing.T) {
		origTimeout := LarkCardContextTimeout
		LarkCardContextTimeout = 80 * time.Millisecond
		t.Cleanup(func() { LarkCardContextTimeout = origTimeout })

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		defer srv.Close()

		gate := proxiedGate(srv.URL)
		gate.Title = "飞书"
		cfg := proto.AssistantLark{Gates: []proto.CommandGate{gate}}
		calls := []LarkCall{{Gate: 0, Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"still readable"}`}}
		got := LarkCardContexts(context.Background(), nil, cfg, calls)
		if got[0].OK {
			t.Fatalf("timed out server returned OK: %+v", got[0])
		}
		s := LarkSummaryWithContext(cfg.Gates, calls, got, i18n.En)
		if !strings.Contains(s, "Send a message to “7123456789” on Lark as you") || !strings.Contains(s, "still readable") || strings.Contains(s, "POST /conversations/") {
			t.Fatalf("timeout fallback was not clean: %q", s)
		}
	})

	t.Run("numeric gateway ID does not spawn lark-cli", func(t *testing.T) {
		dir := t.TempDir()
		marker := filepath.Join(dir, "invoked")
		bin := filepath.Join(dir, "lark-cli")
		script := "#!/bin/sh\ntouch " + osproc.ShellQuote(marker) + "\nexit 1\n"
		if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := proto.AssistantLark{CLI: &proto.LarkCLI{Bin: bin}}
		got := LarkCardContexts(context.Background(), nil, cfg, []LarkCall{{
			Gate: -1, Method: "POST", Path: "/conversations/7123456789/messages", Body: `{"text":"hi"}`,
		}})[0]
		if got.OK {
			t.Fatalf("unexpected context: %+v", got)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatal("lark-cli was invoked for numeric gateway ID")
		}
	})

	t.Run("rejects unsafe chat_id returned by lark-cli before second lookup", func(t *testing.T) {
		origTimeout := LarkCardContextTimeout
		LarkCardContextTimeout = 10 * time.Second
		t.Cleanup(func() { LarkCardContextTimeout = origTimeout })

		dir := t.TempDir()
		secondHit := filepath.Join(dir, "second_hit")
		bin := filepath.Join(dir, "lark-cli")
		script := "#!/bin/sh\ncase \"$*\" in\n" +
			`  *"/messages/om_1"*) printf '%s\n' '{"items":[{"message_id":"om_1","chat_id":"../secret/chat","body":{"content":"{\"text\":\"hi\"}"}}]}' ;;` + "\n" +
			"  *\"/chats/\"*) touch " + osproc.ShellQuote(secondHit) + "; exit 1 ;;\n" +
			"  *) exit 1 ;;\n" +
			"esac\n"
		if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := proto.AssistantLark{CLI: &proto.LarkCLI{Bin: bin}}
		got := LarkCardContexts(context.Background(), nil, cfg, []LarkCall{{
			Gate: -1, Method: "POST", Path: "/messages/om_1/replies", Body: `{"text":"ok"}`,
		}})[0]
		if got.OK {
			t.Fatalf("unsafe CLI chat_id unexpectedly succeeded: %+v", got)
		}
		if _, err := os.Stat(secondHit); err == nil {
			t.Fatal("lark-cli performed chat lookup with unsafe traversal chat_id")
		}
	})
}

func TestLarkCardContextFromReadOnlyCLI(t *testing.T) {
	// Running fresh shell scripts in t.TempDir() under -race can exceed the default 1.5s production budget.
	origTimeout := LarkCardContextTimeout
	LarkCardContextTimeout = 10 * time.Second
	t.Cleanup(func() { LarkCardContextTimeout = origTimeout })

	const (
		chatData    = `{"chat_id":"oc_1","name":"Release Room","chat_mode":"group"}`
		replyItem   = `{"message_id":"om_1","chat_id":"oc_1","thread_id":"omt_1","deleted":false,"msg_type":"text","sender":{"id":"ou_1","id_type":"open_id","sender_type":"user","tenant_key":"example"},"body":{"content":"{\"text\":\"Can we ship on Friday?\"}"}}`
		otherItem   = `{"message_id":"om_2","chat_id":"oc_1","body":{"content":"{\"text\":\"Another message\"}"}}`
		deletedItem = `{"message_id":"om_1","chat_id":"oc_1","deleted":true,"body":{"content":"{\"text\":\"Deleted message\"}"}}`
		replyData   = `{"items":[` + otherItem + `,` + replyItem + `]}`
	)
	envelope := func(data string) string {
		return `{"ok":true,"identity":"user","_notice":{},"data":` + data + `}`
	}
	reply := LarkCall{Method: "POST", Path: "/messages/om_1/replies", Body: `{"text":"yes"}`}
	send := LarkCall{Method: "POST", Path: "/conversations/oc_1/messages", Body: `{"text":"hello"}`}
	wantReply := LarkCardContext{OK: true, Chat: "Release Room", ReplyText: "Can we ship on Friday?", InTopic: true}
	for _, tt := range []struct {
		name     string
		call     LarkCall
		messages string
		chat     string
		want     LarkCardContext
	}{
		{"reply", reply, envelope(replyData), envelope(chatData), wantReply},
		{"send", send, "", envelope(chatData), LarkCardContext{OK: true, Chat: "Release Room"}},
		{"different message", reply, envelope(`{"items":[` + otherItem + `]}`), envelope(chatData), LarkCardContext{}},
		{"deleted message", reply, envelope(`{"items":[` + deletedItem + `]}`), envelope(chatData), LarkCardContext{}},
		{"bare output", reply, replyData, chatData, wantReply},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "lark-cli")
			script := `#!/bin/sh
case " $* " in *" --as user "*) ;; *) exit 1 ;; esac
case "$*" in
  *"/chats/oc_1"*) printf '%s\n' ` + osproc.ShellQuote(tt.chat) + ` ;;
  *"/messages/om_1"*) printf '%s\n' ` + osproc.ShellQuote(tt.messages) + ` ;;
  *) exit 1 ;;
esac
`
			if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			cfg := proto.AssistantLark{CLI: &proto.LarkCLI{Bin: bin}}
			got := LarkCardContexts(context.Background(), nil, cfg, []LarkCall{tt.call})[0]
			if got != tt.want {
				t.Fatalf("context = %+v, want %+v", got, tt.want)
			}
			if tt.want.ReplyText != "" {
				summary, ok := LarkMessageSummary(nil, tt.call, got, i18n.En)
				if !ok || !strings.Contains(summary, "Reply in “Release Room”") || !strings.Contains(summary, wantReply.ReplyText) {
					t.Fatalf("summary: %q", summary)
				}
			}
		})
	}
}
