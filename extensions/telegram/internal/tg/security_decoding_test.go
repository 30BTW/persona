package telegram

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/nwverse/persona-extensions/extensions/telegram/internal/connector"
	"github.com/nwverse/persona-extensions/extensions/telegram/internal/prompts"
)

// TestProxyRedactsCredentialsAndBoundsHandshake verifies proxy error
// redaction, empty-host rejection, CONNECT response header bounding, and
// preservation of buffered tunneled payload bytes.
func TestProxyRedactsCredentialsAndBoundsHandshake(t *testing.T) {
	t.Run("malformed proxy env error redacts credentials", func(t *testing.T) {
		dial := proxyDial(func(*http.Request) (*url.URL, error) {
			return nil, errors.New(`invalid proxy address "http://alice:super-secret-pass@bad host:8080": parse error`)
		})
		_, err := dial(context.Background(), "tcp", "dc.example.invalid:443")
		if err == nil {
			t.Fatal("expected proxy error")
		}
		got := explain(err)
		if strings.Contains(got, "super-secret-pass") || strings.Contains(got, "alice") {
			t.Fatalf("proxy error leaked credentials: %q (raw: %v)", got, err)
		}
		if !strings.Contains(got, "proxy") {
			t.Fatalf("proxy error lost context: %q", got)
		}
	})

	t.Run("unsupported proxy scheme omits userinfo", func(t *testing.T) {
		pu, err := url.Parse("socks5://alice:super-secret-pass@proxy.example.invalid:1080")
		if err != nil {
			t.Fatal(err)
		}
		dial := proxyDial(func(*http.Request) (*url.URL, error) { return pu, nil })
		_, err = dial(context.Background(), "tcp", "dc.example.invalid:443")
		if err == nil {
			t.Fatal("expected unsupported scheme error")
		}
		for _, secret := range []string{"alice", "super-secret-pass"} {
			if strings.Contains(err.Error(), secret) || strings.Contains(explain(err), secret) {
				t.Fatalf("unsupported proxy error leaked %q: %v", secret, err)
			}
		}
		if !strings.Contains(explain(err), "proxy") {
			t.Fatalf("unsupported proxy error missing proxy prefix: %v", err)
		}
	})

	t.Run("empty proxy host rejected before dialing localhost", func(t *testing.T) {
		for _, raw := range []string{"http://", "http://:8080", "http://user:pass@"} {
			pu, err := url.Parse(raw)
			if err != nil {
				t.Fatal(err)
			}
			dial := proxyDial(func(*http.Request) (*url.URL, error) { return pu, nil })
			_, err = dial(context.Background(), "tcp", "dc.example.invalid:443")
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), "host") {
				t.Fatalf("proxy %q: err = %v, want empty host error", raw, err)
			}
		}
	})

	t.Run("oversized CONNECT response headers fail bounded", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()

		bytesSent := make(chan int, 1)
		go func() {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			defer c.Close()
			_, _ = http.ReadRequest(bufio.NewReader(c))
			_, _ = c.Write([]byte("HTTP/1.1 200 Connection established\r\n"))
			line := []byte("X-Flood: " + strings.Repeat("A", 1024) + "\r\n")
			total := 0
			for range 512 { // up to ~512 KiB if unbounded
				n, werr := c.Write(line)
				total += n
				if werr != nil {
					break
				}
			}
			bytesSent <- total
		}()

		pu, _ := url.Parse("http://" + ln.Addr().String())
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var d net.Dialer
		conn, err := connectTunnel(ctx, &d, pu, "dc.example.invalid:443")
		if conn != nil {
			conn.Close()
		}
		if err == nil {
			t.Fatal("connectTunnel accepted unbounded CONNECT response headers")
		}
		if !strings.Contains(strings.ToLower(err.Error()), "large") {
			t.Fatalf("connectTunnel err = %v, want header-too-large rejection", err)
		}
	})

	t.Run("buffered tunneled payload past CONNECT headers is preserved unbounded", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()

		payload := strings.Repeat("M", 96<<10) // larger than CONNECT header cap
		go func() {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			defer c.Close()
			_, _ = http.ReadRequest(bufio.NewReader(c))
			// Send response headers and initial payload bytes in one write.
			_, _ = c.Write(append([]byte("HTTP/1.1 200 OK\r\n\r\n"), []byte(payload)...))
		}()

		pu, _ := url.Parse("http://" + ln.Addr().String())
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var d net.Dialer
		conn, err := connectTunnel(ctx, &d, pu, "dc.example.invalid:443")
		if err != nil {
			t.Fatalf("connectTunnel: %v", err)
		}
		defer conn.Close()
		got, err := io.ReadAll(conn)
		if err != nil {
			t.Fatalf("read tunneled payload: %v", err)
		}
		if string(got) != payload {
			t.Fatalf("tunneled payload len = %d, want %d", len(got), len(payload))
		}
	})

	t.Run("explain redacts URL credentials and strips control/BiDi chars", func(t *testing.T) {
		raw := errors.New("dial https://alice:secret123@proxy.example.com:8080 failed \u202e\x1b[31m\rspoofed\nsecond")
		got := explain(raw)
		for _, bad := range []string{"alice", "secret123", "\u202e", "\x1b", "\r", "spoofed", "second"} {
			if strings.Contains(got, bad) {
				t.Errorf("explain(%q) leaked/kept %q in %q", raw, bad, got)
			}
		}
		if !strings.Contains(got, "proxy.example.com:8080") {
			t.Errorf("explain lost host context: %q", got)
		}
	})
}

// TestStrictToolArgDecodingAndValidation verifies strict single-JSON-object
// decoding, duplicate/case-mismatch/cross-tool field rejection, and input bounds
// across read tools, CLI tools, actions, and telegram_cli.
func TestStrictToolArgDecodingAndValidation(t *testing.T) {
	c, _, ctx := archiveAccount(t)
	if _, err := c.Call(ctx, "telegram_list_chats", nil); err != nil {
		t.Fatal(err)
	}

	// Read tools (tools.go): reject trailing tokens, null, non-objects,
	// case-mismatched keys, duplicate keys, cross-tool fields, negative before.
	for _, tc := range []struct {
		name, args, want string
	}{
		{"telegram_chats", `{"limit":1} {}`, "trailing"},
		{"telegram_chats", `{"limit":1} garbage`, "trailing"},
		{"telegram_chats", `null`, "object"},
		{"telegram_chats", `[]`, "object"},
		{"telegram_chats", `{"Limit":1}`, "unknown field"},
		{"telegram_chats", `{"limit":1,"limit":2}`, "duplicate"},
		{"telegram_chats", `{"chat":"u1"}`, "unknown field"},
		{"telegram_chats", `{"query":"x"}`, "unknown field"},
		{"telegram_messages", `{"chat":"u1","query":"x"}`, "unknown field"},
		{"telegram_messages", `{"chat":"u1","before":-1}`, "before"},
		{"telegram_search", `{"query":"示例","unread_only":true}`, "unknown field"},
		{"telegram_search", `{"query":"示例"} null`, "trailing"},
	} {
		if _, err := c.Call(ctx, tc.name, json.RawMessage(tc.args)); err == nil || !strings.Contains(strings.ToLower(err.Error()), tc.want) {
			t.Errorf("%s(%s): err = %v, want substring %q", tc.name, tc.args, err, tc.want)
		}
	}

	// CLI reads & telegram_cli: reject null, duplicate keys, cross-tool fields, negative before.
	for _, tc := range []struct {
		name, args, want string
	}{
		{"telegram_cli", `null`, "object"},
		{"telegram_cli", `[]`, "object"},
		{"telegram_cli", `{"argv":["help"],"argv":["chats"]}`, "duplicate"},
		{"telegram_list_chats", `null`, "object"},
		{"telegram_list_chats", `{"chat":"u1"}`, "unknown field"},
		{"telegram_list_chats", `{"limit":1,"limit":2}`, "duplicate"},
		{"telegram_read_messages", `{"chat":"u1","before":-5}`, "before"},
		{"telegram_read_messages", `{"chat":"u1","emoji":"👍"}`, "unknown field"},
		{"telegram_get_chat", `{"chat":"u1","limit":1}`, "unknown field"},
		{"telegram_get_message", `{"chat":"u1","id":1,"to":"c2"}`, "unknown field"},
	} {
		if _, err := c.Call(ctx, tc.name, json.RawMessage(tc.args)); err == nil || !strings.Contains(strings.ToLower(err.Error()), tc.want) {
			t.Errorf("%s(%s): err = %v, want substring %q", tc.name, tc.args, err, tc.want)
		}
	}

	// CLI write actions: reject null, duplicate keys, cross-tool fields,
	// non-positive forward IDs, and blank/control/BiDi emojis.
	for _, tc := range []struct {
		name, args string
	}{
		{"telegram_send", `null`},
		{"telegram_send", `{"chat":"u1","chat":"c2","text":"hi"}`},
		{"telegram_send", `{"chat":"u1","text":"hi","to":"c2"}`},
		{"telegram_forward", `{"chat":"c2","ids":[0],"to":"u1"}`},
		{"telegram_forward", `{"chat":"c2","ids":[11,-5],"to":"u1"}`},
		{"telegram_forward", `{"chat":"c2","ids":[11],"to":"u1","text":"extra"}`},
		{"telegram_react", `{"chat":"c2","id":12,"emoji":"   "}`},
		{"telegram_react", `{"chat":"c2","id":12,"emoji":" 👍"}`},
		{"telegram_react", "{\"chat\":\"c2\",\"id\":12,\"emoji\":\"👍\\nfake\"}"},
		{"telegram_react", "{\"chat\":\"c2\",\"id\":12,\"emoji\":\"\\u202e👍\"}"},
		{"telegram_react", "{\"chat\":\"c2\",\"id\":12,\"emoji\":\"\\u001b👍\"}"},
		{"telegram_mark_read", `{"chat":"u1","text":"extra"}`},
	} {
		if _, _, err := c.Describe(ctx, tc.name, json.RawMessage(tc.args)); err == nil {
			t.Errorf("Describe(%s, %s) succeeded, want validation error", tc.name, tc.args)
		}
		if _, err := c.Do(ctx, tc.name, json.RawMessage(tc.args)); err == nil {
			t.Errorf("Do(%s, %s) succeeded, want validation error", tc.name, tc.args)
		}
	}

	// parseArgs itself must reject null and duplicate keys.
	if _, err := parseArgs(json.RawMessage(`null`)); err == nil {
		t.Fatal("parseArgs(null) succeeded, want error")
	}
	if _, err := parseArgs(json.RawMessage(`{"chat":"u1","chat":"c2"}`)); err == nil {
		t.Fatal("parseArgs duplicate keys succeeded, want error")
	}

	// decodeStrictObject must also reject case and Unicode SimpleFold shadowed
	// keys even when allowed is nil.
	for _, raw := range []string{
		`{"chat":"u1","CHAT":"c2"}`,
		`{"status":"a","\u017ftatus":"b"}`,
		`{"key":"a","\u212aey":"b"}`,
		`{"nested":{"status":"a","\u017ftatus":"b"}}`,
	} {
		var dst struct {
			Chat   string `json:"chat"`
			Status string `json:"status"`
			Key    string `json:"key"`
			Nested struct {
				Status string `json:"status"`
			} `json:"nested"`
		}
		if err := decodeStrictObject(json.RawMessage(raw), nil, &dst); err == nil || !strings.Contains(strings.ToLower(err.Error()), "duplicate") {
			t.Errorf("decodeStrictObject(%s, nil): err = %v, want duplicate field error", raw, err)
		}
	}

	// Ensure toolArgNames stays in exact 1-to-1 sync with every embedded MCP
	// tool schema (guarding against schema/code drift).
	for _, name := range prompts.ToolNames() {
		tl := prompts.Tool(name)
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if err := json.Unmarshal(tl.InputSchema, &schema); err != nil {
			t.Fatalf("schema %s: %v", name, err)
		}
		allowed := toolArgNames[name]
		if len(allowed) != len(schema.Properties) {
			t.Errorf("tool %s: toolArgNames has %d keys, schema has %d", name, len(allowed), len(schema.Properties))
		}
		for prop := range schema.Properties {
			if !allowed[prop] {
				t.Errorf("tool %s: schema property %q missing from toolArgNames", name, prop)
			}
		}
	}
}

// TestApprovalCardSanitizesBiDiAndControlCharacters verifies that untrusted
// chat names, usernames, and message text cannot inject BiDi overrides, ANSI
// escape sequences, or forged audience headers into Describe cards.
func TestApprovalCardSanitizesBiDiAndControlCharacters(t *testing.T) {
	c, f, ctx := archiveAccount(t)
	f.mu.Lock()
	f.dialogs[0].Name = "Boss\n\n谁会看到：仅自己\u202e(spoof)\x1b[31m"
	f.dialogs[0].Username = "bad\u202euser\r\n"
	f.dialogs[1].Name = "Alice\u2066RTL\u2069\x00"
	f.mu.Unlock()
	if _, err := c.Call(ctx, "telegram_list_chats", nil); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		args string
	}{
		{"telegram_send", `{"chat":"c2","text":"Hello \u202e\u001b[31mworld\r\nLine2"}`},
		{"telegram_send", `{"chat":"c2","reply_to":11,"text":"Reply \u2067test\u2069"}`},
		{"telegram_forward", `{"chat":"c2","ids":[11],"to":"u1"}`},
		{"telegram_react", `{"chat":"c2","id":12,"emoji":"👍"}`},
		{"telegram_mark_read", `{"chat":"c2"}`},
	}
	for _, tc := range cases {
		act, summary, err := c.Describe(ctx, tc.name, json.RawMessage(tc.args))
		if err != nil {
			t.Fatalf("Describe(%s): %v", tc.name, err)
		}
		for _, field := range []struct {
			label, val string
		}{{"Visible", act.Visible}, {"Summary", summary}} {
			for _, bad := range []string{"\u202e", "\u2066", "\u2067", "\u2069", "\x1b", "\x00", "\r"} {
				if strings.Contains(field.val, bad) {
					t.Errorf("%s %s retained forbidden char %q: %q", tc.name, field.label, bad, field.val)
				}
			}
		}
		if strings.Contains(act.Visible, "\n") {
			t.Errorf("%s Visible broke across lines: %q", tc.name, act.Visible)
		}
		// Header line before message body must stay single-line so a crafted
		// chat name cannot forge a fake "谁会看到：" block.
		header, _, _ := strings.Cut(summary, "\n\n")
		if strings.Contains(header, "\n") {
			t.Errorf("%s summary header broke across lines: %q", tc.name, header)
		}
	}
}

// TestPageNegativeSizeClampedAndLimitEnforced verifies negative document sizes
// are clamped to zero and Thread enforces connector.ThreadMost even if a client
// returns more messages than requested.
func TestPageNegativeSizeClampedAndLimitEnforced(t *testing.T) {
	md := pageMediaOf(&tg.MessageMediaDocument{
		Document: &tg.Document{
			ID:       7,
			DCID:     2,
			Size:     -123,
			MimeType: "application/octet-stream",
		},
	})
	if md == nil || md.Size < 0 {
		t.Fatalf("negative document size was not clamped: %+v", md)
	}

	// Construct an offline client returning more than ThreadMost messages.
	const total = connector.ThreadMost + 15
	msgs := make([]tg.MessageClass, 0, total)
	now := int(time.Now().Unix())
	for id := total; id >= 1; id-- {
		msgs = append(msgs, &tg.Message{
			ID:      id,
			PeerID:  &tg.PeerUser{UserID: 1},
			FromID:  &tg.PeerUser{UserID: 1},
			Date:    now,
			Message: fmt.Sprintf("msg %d", id),
		})
	}
	user := &tg.User{ID: 1, AccessHash: 11, FirstName: "Alice"}
	gc := offlineGotd(func(input bin.Encoder, output bin.Decoder) error {
		switch input.(type) {
		case *tg.MessagesGetHistoryRequest:
			output.(*tg.MessagesMessagesBox).Messages = &tg.MessagesMessages{
				Messages: msgs,
				Users:    []tg.UserClass{user},
			}
		default:
			return fmt.Errorf("unexpected %T", input)
		}
		return nil
	})
	c := newConn(&memSecrets{}, nil)
	c.cl = gc
	c.noteDialogs([]dialog{{Peer: peer{Kind: 'u', ID: 1, Hash: 11}, Name: "Alice", Kind: "dm", Top: total}})

	page, err := c.Thread(context.Background(), "u1", "", 10)
	if err != nil {
		t.Fatalf("Thread: %v", err)
	}
	if len(page.Messages) > 10 {
		t.Fatalf("Thread returned %d messages for limit 10", len(page.Messages))
	}
	if page.Before == "" {
		t.Fatalf("Thread dropped pagination cursor when capped at limit: %+v", page)
	}
}
