package extmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/cliport"
	"github.com/nwverse/persona/server/internal/cliwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
)

func larkCLIRecallScript(t *testing.T, deleteBody string) (bin, deleteLog string) {
	t.Helper()
	fixtureDir, err := filepath.Abs(filepath.Join("..", "..", "extensions", "lark", "larkcli", "testdata"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	deleteLog = filepath.Join(dir, "delete.log")
	bin = filepath.Join(dir, "lark-cli")
	script := fmt.Sprintf(`#!/bin/sh
set -eu
case "${1:-}" in
  --version)
    printf 'lark-cli version 1.0.99\n'
    exit 0
    ;;
  auth)
    cat '%s/auth_status.json'
    exit 0
    ;;
  im)
    case "${2:-}:${3:-}" in
      +messages-send:*|+messages-reply:*)
        printf '{"ok":true,"data":{"message_id":"om_example_e2e_sent"}}\n'
        exit 0
        ;;
      messages:delete)
        printf '%%s\n' "$*" >> '%s'
        %s
        exit 0
        ;;
    esac
    ;;
esac
printf '{"ok":true,"data":{}}\n'
`, fixtureDir, deleteLog, deleteBody)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, deleteLog
}

func newLarkCLIRecallManager(t *testing.T, deleteBody string, timeout time.Duration) (*Manager, *sentLedgerStore, string, time.Time) {
	t.Helper()
	needsLarkCLI(t)
	if timeout == 0 {
		timeout = 5 * time.Second
	}
	bin, deleteLog := larkCLIRecallScript(t, deleteBody)
	h := newTestManager(t)
	st := newSentLedgerStore()
	h.store = st
	h.connectors = h.newConnectors(nil)
	if err := h.addConnector(cliport.NewConnector(cliwire.Config{Bin: bin, Timeout: timeout})); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	sentLedgerNow = func() time.Time { return now }
	t.Cleanup(func() { sentLedgerNow = time.Now })
	return h, st, deleteLog, now
}

func TestLarkCLIInboxReplyReturnsMessageRef(t *testing.T) {
	h, _, _, _ := newLarkCLIRecallManager(t, `printf '{"ok":true,"data":{}}\n'`, 0)
	raw, _ := json.Marshal(map[string]any{
		"source":          cliwire.ConnectorID,
		"sender_identity": "bot",
		"send_id":         "e2e-send-1",
		"reply":           connector.InboxReply{Thread: "larkcli:chat:oc_example_group", Text: "Hello group"},
	})
	out, handled, err := h.AppCall(context.Background(), assistantwire.AppCall{
		AppID:  assistantwire.AppInbox,
		Method: assistantwire.InboxReply,
		Params: raw,
	})
	if err != nil || !handled {
		t.Fatalf("AppCall = handled=%v err=%v", handled, err)
	}
	var sent assistantwire.InboxSent
	if err := json.Unmarshal(out, &sent); err != nil {
		t.Fatal(err)
	}
	if sent.Already || sent.MessageRef != "om_example_e2e_sent" {
		t.Fatalf("InboxSent = %+v, want MessageRef om_example_e2e_sent", sent)
	}
}

func TestLarkCLISentLedgerCanRecallAndRecallRouteEndToEnd(t *testing.T) {
	h, st, deleteLog, now := newLarkCLIRecallManager(t, `printf '{"ok":true,"data":{}}\n'`, 0)
	ctx := context.Background()
	mux := h.routes()
	phone := deviceToken("dev_phone", roleFull)

	// Record rows covering bot/user recallable rows and non-recallable cases.
	botID, err := st.RecordSentAsUser(ctx, db.SentAsUser{
		At:         now.Add(-time.Hour),
		Connector:  cliwire.ConnectorID,
		Action:     "message_send",
		Target:     json.RawMessage(`{"chat":"oc_example_group","thread":"larkcli:chat:oc_example_group","identity":"bot"}`),
		Text:       "Bot message",
		Summary:    "Bot message",
		MessageRef: "om_example_bot",
	})
	if err != nil {
		t.Fatal(err)
	}
	userID, err := st.RecordSentAsUser(ctx, db.SentAsUser{
		At:         now.Add(-30 * time.Minute),
		Connector:  cliwire.ConnectorID,
		Action:     "message_send",
		Target:     json.RawMessage(`{"chat":"oc_example_group","thread":"larkcli:chat:oc_example_group","identity":"user"}`),
		Text:       "User message",
		Summary:    "User message",
		MessageRef: "om_example_user",
	})
	if err != nil {
		t.Fatal(err)
	}
	noRefID, _ := st.RecordSentAsUser(ctx, db.SentAsUser{
		At:        now.Add(-time.Hour),
		Connector: cliwire.ConnectorID,
		Action:    "message_send",
		Target:    json.RawMessage(`{"chat":"oc_example_group","identity":"bot"}`),
	})
	tooOldID, _ := st.RecordSentAsUser(ctx, db.SentAsUser{
		At:         now.Add(-25 * time.Hour),
		Connector:  cliwire.ConnectorID,
		Action:     "message_send",
		Target:     json.RawMessage(`{"chat":"oc_example_group","identity":"bot"}`),
		MessageRef: "om_example_old",
	})
	wrongActionID, _ := st.RecordSentAsUser(ctx, db.SentAsUser{
		At:         now.Add(-time.Hour),
		Connector:  cliwire.ConnectorID,
		Action:     "POST /conversations/c1/messages",
		Target:     json.RawMessage(`{"command":"examplecli"}`),
		MessageRef: "om_example_gate",
	})

	// GET /api/v1/connectors/sent reports can_recall accurately for every row.
	page := ledgerPage(t, h)
	if page[botID]["can_recall"] != true || page[userID]["can_recall"] != true {
		t.Fatalf("recent larkcli rows should be recallable: bot=%v user=%v", page[botID], page[userID])
	}
	for name, id := range map[string]int64{"no ref": noRefID, "too old": tooOldID, "wrong action": wrongActionID} {
		if page[id]["can_recall"] != false {
			t.Fatalf("%s row should not be recallable: %v", name, page[id])
		}
	}

	// POST /api/v1/connectors/sent/{id}/recall recalls both bot and user rows
	// with their recorded identities and marks recalled_at.
	for _, tc := range []struct {
		id     int64
		ref    string
		wantAs string
	}{
		{botID, "om_example_bot", "bot"},
		{userID, "om_example_user", "user"},
	} {
		code, out := call(t, mux, "POST", recallPath(tc.id), phone, `{"confirm":true}`)
		if code != 200 || out["ok"] != true {
			t.Fatalf("recall %d: %d %v", tc.id, code, out)
		}
		item, _ := out["item"].(map[string]any)
		if item["can_recall"] != false || item["recalled_at"] == nil || item["message_ref"] != tc.ref {
			t.Fatalf("recalled item %d = %v", tc.id, item)
		}
		row, ok, _ := st.SentAsUserByID(ctx, tc.id)
		if !ok || row.RecalledAt == nil || !row.RecalledAt.Equal(now) {
			t.Fatalf("row %d recalled_at = %v, want %v", tc.id, row.RecalledAt, now)
		}
	}

	// Verify exact lark-cli delete invocations.
	logged, err := os.ReadFile(deleteLog)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(logged)), "\n")
	if len(lines) != 2 ||
		lines[0] != "im messages delete --message-id=om_example_bot --yes --as bot --format json" ||
		lines[1] != "im messages delete --message-id=om_example_user --yes --as user --format json" {
		t.Fatalf("delete invocations = %q", lines)
	}

	// Repeating recall returns 409 already_recalled without calling lark-cli again.
	code, out := call(t, mux, "POST", recallPath(botID), phone, `{"confirm":true}`)
	if code != 409 || out["code"] != RecallAlreadyRecalled {
		t.Fatalf("repeat recall = %d %v", code, out)
	}
	loggedAfter, _ := os.ReadFile(deleteLog)
	if string(loggedAfter) != string(logged) {
		t.Fatalf("repeat recall invoked CLI again: %q", loggedAfter)
	}
}

func TestLarkCLIRecallRouteDisabledConnectorAndErrors(t *testing.T) {
	phone := deviceToken("dev_phone", roleFull)
	ctx := context.Background()

	t.Run("disabled connector hides can_recall and returns 503", func(t *testing.T) {
		h, st, _, now := newLarkCLIRecallManager(t, `printf '{"ok":true,"data":{}}\n'`, 0)
		id, _ := st.RecordSentAsUser(ctx, db.SentAsUser{
			At:         now.Add(-time.Minute),
			Connector:  cliwire.ConnectorID,
			Action:     "message_send",
			Target:     json.RawMessage(`{"chat":"oc_example","identity":"bot"}`),
			MessageRef: "om_example_disabled",
		})
		h.connectors.SetEnabled(cliwire.ConnectorID, false)
		if page := ledgerPage(t, h); page[id]["can_recall"] != false {
			t.Fatalf("disabled larkcli offered recall: %v", page[id])
		}
		code, out := call(t, h.routes(), "POST", recallPath(id), phone, `{"confirm":true}`)
		if code != 503 || out["code"] != RecallUnavailable {
			t.Fatalf("disabled recall = %d %v", code, out)
		}
	})

	cases := []struct {
		name         string
		ref          string
		target       string
		deleteBody   string
		timeout      time.Duration
		wantHTTP     int
		wantCode     string
		wantMarked   bool
		wantNoCLIRun bool
	}{
		{
			name:       "already recalled 230011 marks row",
			ref:        "om_example_gone",
			target:     `{"chat":"oc_example","identity":"bot"}`,
			deleteBody: `printf '{"code":230011,"msg":"The message is recalled"}\n' >&2; exit 1`,
			wantHTTP:   200,
			wantMarked: true,
		},
		{
			name:       "permission refused 230027 returns 502 recall_refused",
			ref:        "om_example_denied",
			target:     `{"chat":"oc_example","identity":"bot"}`,
			deleteBody: `printf '{"code":230027,"msg":"no permission SECRET"}\n' >&2; exit 1`,
			wantHTTP:   502,
			wantCode:   RecallRefused,
		},
		{
			name:       "rate limited returns 503 connector_unavailable",
			ref:        "om_example_rl",
			target:     `{"chat":"oc_example","identity":"bot"}`,
			deleteBody: `printf '{"error":{"type":"rate_limit","subtype":"rate_limited"}}\n' >&2; exit 1`,
			wantHTTP:   503,
			wantCode:   RecallUnavailable,
		},
		{
			name:       "crash returns 504 recall_unknown",
			ref:        "om_example_crash",
			target:     `{"chat":"oc_example","identity":"bot"}`,
			deleteBody: `printf 'boom SECRET\n' >&2; exit 17`,
			wantHTTP:   504,
			wantCode:   RecallUnknown,
		},
		{
			name:       "timeout returns 504 recall_unknown",
			ref:        "om_example_timeout",
			target:     `{"chat":"oc_example","identity":"bot"}`,
			deleteBody: `exec sleep 5`,
			timeout:    100 * time.Millisecond,
			wantHTTP:   504,
			wantCode:   RecallUnknown,
		},
		{
			name:         "injection ref returns 409 not_recallable without invoking CLI",
			ref:          "--yes",
			target:       `{"chat":"oc_example","identity":"bot"}`,
			deleteBody:   `printf '{"ok":true,"data":{}}\n'`,
			wantHTTP:     409,
			wantCode:     RecallNotRecallable,
			wantNoCLIRun: true,
		},
		{
			name:         "bad identity returns 409 not_recallable without invoking CLI",
			ref:          "om_example_id",
			target:       `{"chat":"oc_example","identity":"admin"}`,
			deleteBody:   `printf '{"ok":true,"data":{}}\n'`,
			wantHTTP:     409,
			wantCode:     RecallNotRecallable,
			wantNoCLIRun: true,
		},
		{
			name:         "missing identity returns 409 not_recallable without invoking CLI",
			ref:          "om_example_missing_id",
			target:       `{"chat":"oc_example"}`,
			deleteBody:   `printf '{"ok":true,"data":{}}\n'`,
			wantHTTP:     409,
			wantCode:     RecallNotRecallable,
			wantNoCLIRun: true,
		},
		{
			name:         "empty identity returns 409 not_recallable without invoking CLI",
			ref:          "om_example_empty_id",
			target:       `{"chat":"oc_example","identity":""}`,
			deleteBody:   `printf '{"ok":true,"data":{}}\n'`,
			wantHTTP:     409,
			wantCode:     RecallNotRecallable,
			wantNoCLIRun: true,
		},
		{
			name:         "null identity returns 409 not_recallable without invoking CLI",
			ref:          "om_example_null_id",
			target:       `{"chat":"oc_example","identity":null}`,
			deleteBody:   `printf '{"ok":true,"data":{}}\n'`,
			wantHTTP:     409,
			wantCode:     RecallNotRecallable,
			wantNoCLIRun: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, st, deleteLog, now := newLarkCLIRecallManager(t, tc.deleteBody, 0)
			if tc.timeout > 0 {
				prev := sentRecallTimeout
				sentRecallTimeout = tc.timeout
				t.Cleanup(func() { sentRecallTimeout = prev })
			}
			id, err := st.RecordSentAsUser(ctx, db.SentAsUser{
				At:         now.Add(-time.Minute),
				Connector:  cliwire.ConnectorID,
				Action:     "message_send",
				Target:     json.RawMessage(tc.target),
				MessageRef: tc.ref,
			})
			if err != nil {
				t.Fatal(err)
			}
			code, out := call(t, h.routes(), "POST", recallPath(id), phone, `{"confirm":true}`)
			if code != tc.wantHTTP {
				t.Fatalf("status = %d (%v), want %d", code, out, tc.wantHTTP)
			}
			if tc.wantCode != "" && out["code"] != tc.wantCode {
				t.Fatalf("code = %v, want %q (%v)", out["code"], tc.wantCode, out)
			}
			if strings.Contains(fmt.Sprint(out), "SECRET") {
				t.Fatalf("response leaked secret: %v", out)
			}
			row, _, _ := st.SentAsUserByID(ctx, id)
			if (row.RecalledAt != nil) != tc.wantMarked {
				t.Fatalf("recalled_at = %v, wantMarked=%v", row.RecalledAt, tc.wantMarked)
			}
			if tc.wantNoCLIRun {
				if _, err := os.Stat(deleteLog); !os.IsNotExist(err) {
					t.Fatalf("CLI ran unexpectedly: err=%v", err)
				}
			}
		})
	}
}
