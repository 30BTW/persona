package larkcli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
	adapter "github.com/nwverse/persona/server/internal/modules/lark/larkcli"
)

func fakeScriptConnector(t *testing.T, body string, timeout time.Duration) (c *Connector, argsLog string) {
	t.Helper()
	dir := t.TempDir()
	argsLog = filepath.Join(dir, "args.log")
	bin := filepath.Join(dir, "lark-cli")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + argsLog + "'\n" + body + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if timeout == 0 {
		timeout = 5 * time.Second
	}
	return New(adapter.Config{Bin: bin, Timeout: timeout}), argsLog
}

func TestReplyRefCapturesMessageID(t *testing.T) {
	t.Run("chat send returns wrapped message_id", func(t *testing.T) {
		c, _ := fakeScriptConnector(t, `printf '{"ok":true,"data":{"message_id":"om_example_sent"}}\n'`, 0)
		ref, err := c.ReplyRef(context.Background(), connectorwire.InboxReply{
			Thread: "larkcli:chat:oc_example_group",
			Text:   "Hello",
		})
		if err != nil || ref != "om_example_sent" {
			t.Fatalf("ReplyRef = (%q, %v), want (om_example_sent, nil)", ref, err)
		}
	})

	t.Run("thread reply returns top-level message_id", func(t *testing.T) {
		c, _ := fakeScriptConnector(t, `printf '{"message_id":"om_example_reply"}\n'`, 0)
		ref, err := c.ReplyRef(context.Background(), connectorwire.InboxReply{
			Thread: "larkcli:chat:oc_example_group:thread:omt_topic_1",
			Last:   "om_parent_msg",
			Text:   "Reply text",
		})
		if err != nil || ref != "om_example_reply" {
			t.Fatalf("ReplyRef = (%q, %v), want (om_example_reply, nil)", ref, err)
		}
	})

	t.Run("thread reply never records parent message_id", func(t *testing.T) {
		c, _ := fakeScriptConnector(t, `printf '{"ok":true,"data":{"message_id":"om_parent_msg"}}\n'`, 0)
		ref, err := c.ReplyRef(context.Background(), connectorwire.InboxReply{
			Thread: "larkcli:chat:oc_example_group:thread:omt_topic_1",
			Last:   "om_parent_msg",
			Text:   "Reply text",
		})
		if err != nil || ref != "" {
			t.Fatalf("ReplyRef = (%q, %v), want (\"\", nil)", ref, err)
		}
	})

	t.Run("missing message_id still succeeds", func(t *testing.T) {
		c, _ := fakeScriptConnector(t, `printf '{"code":0,"data":{}}\n'`, 0)
		ref, err := c.ReplyRef(context.Background(), connectorwire.InboxReply{
			Thread: "larkcli:chat:oc_example_group",
			Text:   "Hello",
		})
		if err != nil || ref != "" {
			t.Fatalf("ReplyRef = (%q, %v), want (\"\", nil)", ref, err)
		}
	})
}

func TestCanRecall(t *testing.T) {
	c := connectorWithRunner(nil)
	for _, age := range []time.Duration{0, time.Minute, 24 * time.Hour} {
		if !c.CanRecall("message_send", age) {
			t.Errorf("CanRecall(message_send, %v) = false, want true", age)
		}
	}
	for _, age := range []time.Duration{-time.Second, 24*time.Hour + time.Second, 48 * time.Hour} {
		if c.CanRecall("message_send", age) {
			t.Errorf("CanRecall(message_send, %v) = true, want false", age)
		}
	}
	for _, action := range []string{"", "sent.record", "POST /conversations/c1/messages", "larkcli_chats", "github_comment", "inbox_reply"} {
		if c.CanRecall(action, time.Minute) {
			t.Errorf("CanRecall(%q, 1m) = true, want false", action)
		}
	}
}

func TestRecallIdentityAndValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		target string
		wantAs string
	}{
		{"bot identity", `{"chat":"oc_example","identity":"bot"}`, "bot"},
		{"user identity", `{"chat":"oc_example","identity":"user"}`, "user"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, argsLog := fakeScriptConnector(t, `printf '{"ok":true,"data":{}}\n'`, 0)
			err := c.Recall(context.Background(), connectorwire.SentMessage{
				Action: "message_send",
				Ref:    "om_example_recall",
				Target: json.RawMessage(tc.target),
			})
			if err != nil {
				t.Fatalf("Recall: %v", err)
			}
			raw, err := os.ReadFile(argsLog)
			if err != nil {
				t.Fatal(err)
			}
			want := "im messages delete --message-id=om_example_recall --yes --as " + tc.wantAs + " --format json"
			if got := strings.TrimSpace(string(raw)); got != want {
				t.Fatalf("argv = %q, want %q", got, want)
			}
		})
	}

	c, argsLog := fakeScriptConnector(t, `printf '{"ok":true,"data":{}}\n'`, 0)
	badMessages := []struct {
		name string
		msg  connectorwire.SentMessage
	}{
		{"wrong action", connectorwire.SentMessage{Action: "sent.record", Ref: "om_1", Target: json.RawMessage(`{"identity":"bot"}`)}},
		{"empty ref", connectorwire.SentMessage{Action: "message_send", Ref: "", Target: json.RawMessage(`{"identity":"bot"}`)}},
		{"untrimmed ref", connectorwire.SentMessage{Action: "message_send", Ref: " om_1 ", Target: json.RawMessage(`{"identity":"bot"}`)}},
		{"flag injection ref", connectorwire.SentMessage{Action: "message_send", Ref: "--yes", Target: json.RawMessage(`{"identity":"bot"}`)}},
		{"path traversal ref", connectorwire.SentMessage{Action: "message_send", Ref: "../om_1", Target: json.RawMessage(`{"identity":"bot"}`)}},
		{"whitespace ref", connectorwire.SentMessage{Action: "message_send", Ref: "om_1 om_2", Target: json.RawMessage(`{"identity":"bot"}`)}},
		{"newline ref", connectorwire.SentMessage{Action: "message_send", Ref: "om_1\nom_2", Target: json.RawMessage(`{"identity":"bot"}`)}},
		{"empty target missing identity", connectorwire.SentMessage{Action: "message_send", Ref: "om_1"}},
		{"omitted identity", connectorwire.SentMessage{Action: "message_send", Ref: "om_1", Target: json.RawMessage(`{"chat":"oc_example"}`)}},
		{"empty identity", connectorwire.SentMessage{Action: "message_send", Ref: "om_1", Target: json.RawMessage(`{"chat":"oc_example","identity":""}`)}},
		{"null identity", connectorwire.SentMessage{Action: "message_send", Ref: "om_1", Target: json.RawMessage(`{"chat":"oc_example","identity":null}`)}},
		{"unsupported identity", connectorwire.SentMessage{Action: "message_send", Ref: "om_1", Target: json.RawMessage(`{"identity":"admin"}`)}},
		{"non-string identity", connectorwire.SentMessage{Action: "message_send", Ref: "om_1", Target: json.RawMessage(`{"identity":1}`)}},
		{"null target", connectorwire.SentMessage{Action: "message_send", Ref: "om_1", Target: json.RawMessage(`null`)}},
		{"array target", connectorwire.SentMessage{Action: "message_send", Ref: "om_1", Target: json.RawMessage(`[]`)}},
		{"malformed target", connectorwire.SentMessage{Action: "message_send", Ref: "om_1", Target: json.RawMessage(`{bad`)}},
	}
	for _, tc := range badMessages {
		t.Run(tc.name, func(t *testing.T) {
			err := c.Recall(context.Background(), tc.msg)
			if !errors.Is(err, connectorwire.ErrCannotRecall) {
				t.Fatalf("got %v, want ErrCannotRecall", err)
			}
		})
	}
	if _, err := os.Stat(argsLog); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("CLI was invoked for invalid recall input: err=%v", err)
	}
}

func TestRecallErrorSemantics(t *testing.T) {
	const secret = "SECRET-RECALL-BODY"

	t.Run("nil runner is unavailable", func(t *testing.T) {
		c := connectorWithRunner(nil)
		err := c.Recall(context.Background(), connectorwire.SentMessage{
			Action: "message_send",
			Ref:    "om_1",
			Target: json.RawMessage(`{"identity":"bot"}`),
		})
		if !errors.Is(err, connectorwire.ErrRecallUnavailable) {
			t.Fatalf("got %v, want ErrRecallUnavailable", err)
		}
	})

	cases := []struct {
		name      string
		body      string
		timeout   time.Duration
		wantNil   bool
		wantWrap  error
		wantPlain bool
	}{
		{
			name:    "already recalled 230011 succeeds idempotently",
			body:    `printf '{"code":230011,"msg":"The message is recalled"}\n' >&2; exit 1`,
			wantNil: true,
		},
		{
			name:    "already deleted 231003 succeeds idempotently",
			body:    `printf '{"code":231003,"msg":"The message is not found"}\n' >&2; exit 1`,
			wantNil: true,
		},
		{
			name:     "recall window expired maps to ErrCannotRecall",
			body:     `printf '{"error":{"type":"api","code":230040,"message":"recall time expired %s"}}\n' '` + secret + `' >&2; exit 1`,
			wantWrap: connectorwire.ErrCannotRecall,
		},
		{
			name:     "230014 without english text maps to ErrCannotRecall",
			body:     `printf '{"code":230014,"msg":"disallowed %s"}\n' '` + secret + `' >&2; exit 1`,
			wantWrap: connectorwire.ErrCannotRecall,
		},
		{
			name:     "rate limited maps to ErrRecallUnavailable",
			body:     `printf '{"error":{"type":"rate_limit","subtype":"rate_limited","message":"%s"}}\n' '` + secret + `' >&2; exit 1`,
			wantWrap: connectorwire.ErrRecallUnavailable,
		},
		{
			name:     "not logged in maps to ErrRecallUnavailable",
			body:     `printf '{"error":{"type":"authentication","subtype":"not_logged_in","message":"%s"}}\n' '` + secret + `' >&2; exit 1`,
			wantWrap: connectorwire.ErrRecallUnavailable,
		},
		{
			name:     "token expired maps to ErrRecallUnavailable",
			body:     `printf '{"error":{"type":"authentication","subtype":"token_expired","message":"%s"}}\n' '` + secret + `' >&2; exit 1`,
			wantWrap: connectorwire.ErrRecallUnavailable,
		},
		{
			name:      "bot not in chat maps to plain refusal without send wording",
			body:      `printf '{"code":230002,"msg":"Bot not in the chat %s"}\n' '` + secret + `' >&2; exit 1`,
			wantPlain: true,
		},
		{
			name:      "not sender 230012 maps to plain refusal",
			body:      `printf '{"code":230012,"msg":"not sender %s"}\n' '` + secret + `' >&2; exit 1`,
			wantPlain: true,
		},
		{
			name:      "230027 with already recalled text maps to plain refusal",
			body:      `printf '{"code":230027,"msg":"denied: already recalled %s"}\n' '` + secret + `' >&2; exit 1`,
			wantPlain: true,
		},
		{
			name:      "missing scope maps to plain refusal",
			body:      `printf '{"error":{"type":"permission","subtype":"missing_scope","missing_scopes":["im:message:recall"],"message":"%s"}}\n' '` + secret + `' >&2; exit 1`,
			wantPlain: true,
		},
		{
			name:      "missing scope code 99991679 maps to plain refusal",
			body:      `printf '{"code":99991679,"msg":"scope required %s"}\n' '` + secret + `' >&2; exit 1`,
			wantPlain: true,
		},
		{
			name:     "certificate expired maps to ErrRecallUnknown",
			body:     `printf 'x509: certificate has expired %s\n' '` + secret + `' >&2; exit 1`,
			wantWrap: connectorwire.ErrRecallUnknown,
		},
		{
			name:     "dry_run true exit 0 maps to ErrRecallUnknown",
			body:     `printf '{"ok":true,"dry_run":true}\n'`,
			wantWrap: connectorwire.ErrRecallUnknown,
		},
		{
			name:     "timeout maps to ErrRecallUnknown",
			body:     `exec sleep 5`,
			timeout:  40 * time.Millisecond,
			wantWrap: connectorwire.ErrRecallUnknown,
		},
		{
			name:     "5xx server error maps to ErrRecallUnknown",
			body:     `printf '{"error":{"type":"server","code":500,"message":"%s"}}\n' '` + secret + `' >&2; exit 1`,
			wantWrap: connectorwire.ErrRecallUnknown,
		},
		{
			name:     "crash maps to ErrRecallUnknown",
			body:     `printf 'fatal %s\n' '` + secret + `' >&2; exit 9`,
			wantWrap: connectorwire.ErrRecallUnknown,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := fakeScriptConnector(t, tc.body, tc.timeout)
			err := c.Recall(context.Background(), connectorwire.SentMessage{
				Action: "message_send",
				Ref:    "om_example_1",
				Target: json.RawMessage(`{"chat":"oc_example","identity":"bot"}`),
			})
			if tc.wantNil {
				if err != nil {
					t.Fatalf("got %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatal("got nil, want error")
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error leaked secret: %v", err)
			}
			if strings.Contains(err.Error(), "before sending") {
				t.Fatalf("recall error used send wording: %v", err)
			}
			if tc.wantWrap != nil && !errors.Is(err, tc.wantWrap) {
				t.Fatalf("got %v, want %v", err, tc.wantWrap)
			}
			if tc.wantPlain {
				for _, sentinel := range []error{connectorwire.ErrCannotRecall, connectorwire.ErrRecallUnavailable, connectorwire.ErrRecallUnknown} {
					if errors.Is(err, sentinel) {
						t.Fatalf("plain refusal unexpectedly wrapped %v: %v", sentinel, err)
					}
				}
			}
		})
	}
}
