package botmuxhost

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Without a BotMux Owner Union ID a send never speaks for the owner, even to a botmux that takes actor "owner": it is
// the plain external-event trigger, and the session says why (owner_unset), not "upgrade botmux".
func TestBotmuxOwnerUnsetSendsExternalTrigger(t *testing.T) {
	ctx := context.Background()
	fs := newFakeBotmuxTurnsServer(t)
	fs.caps = []string{transcript.BotmuxCapOwnerActor, transcript.BotmuxCapOwnerUnionID}
	h := fs.makeHost("")
	h.SetOwner("")

	if err := h.Prompt(ctx, host.PaneRef{Kind: host.Botmux, ID: bmxSIDa}, "hello"); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	last := fs.triggers[len(fs.triggers)-1]
	if _, ok := last["actor"]; ok {
		t.Fatalf("no owner set: the trigger must not carry actor: %+v", last)
	}
	if _, ok := last["actorUnionId"]; ok {
		t.Fatalf("no owner set: the trigger must not carry actorUnionId: %+v", last)
	}
	if got := h.ExternalTriggerNotice(); got != proto.BotmuxTriggerOwnerUnset {
		t.Fatalf("notice = %q, want owner_unset", got)
	}

	// Setting one switches the next send to the owner, and the notice goes.
	h.SetOwner(bmxOwner)
	if got := h.ExternalTriggerNotice(); got != "" {
		t.Fatalf("notice with an owner = %q, want none", got)
	}
	if err := h.Prompt(ctx, host.PaneRef{Kind: host.Botmux, ID: bmxSIDa}, "as owner"); err != nil {
		t.Fatalf("prompt as owner: %v", err)
	}
	last = fs.triggers[len(fs.triggers)-1]
	if last["actor"] != "owner" || last["actorUnionId"] != string(bmxOwner) {
		t.Fatalf("with an owner and ownerUnionId: want actor owner and actorUnionId, got %+v", last)
	}
}

// A botmux that takes actor "owner" but not actorUnionId (before the ownerUnionId capability) gets only actor: an
// unknown field could be refused with a 400. One older still (no ownerActor) gets neither.
func TestBotmuxOwnerUnionIDNeedsItsCapability(t *testing.T) {
	for _, tc := range []struct {
		name      string
		caps      []string
		actor     any
		unionID   any
		wantNotes proto.BotmuxExternalTriggerReason
	}{
		{"ownerActor only", []string{transcript.BotmuxCapOwnerActor}, "owner", nil, ""},
		{"ownerUnionId without ownerActor", []string{transcript.BotmuxCapOwnerUnionID}, nil, nil, proto.BotmuxTriggerUpgrade},
		{"neither", []string{}, nil, nil, proto.BotmuxTriggerUpgrade},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := newFakeBotmuxTurnsServer(t)
			fs.caps = tc.caps
			h := fs.makeHost("")
			if err := h.Prompt(context.Background(), host.PaneRef{Kind: host.Botmux, ID: bmxSIDa}, "hello"); err != nil {
				t.Fatalf("prompt: %v", err)
			}
			last := fs.triggers[len(fs.triggers)-1]
			if last["actor"] != tc.actor || last["actorUnionId"] != tc.unionID {
				t.Fatalf("trigger = %+v, want actor %v actorUnionId %v", last, tc.actor, tc.unionID)
			}
			if got := h.ExternalTriggerNotice(); got != tc.wantNotes {
				t.Fatalf("notice = %q, want %q", got, tc.wantNotes)
			}
		})
	}
}

// botmux's 403 owner_unresolved / owner_mismatch refuses the owner, not the token: one POST, no dashboard refresh, and
// the host classifies the code. The node maps that code to its localized refusal reason (covered by the node bridge
// tests).
func TestBotmuxOwnerRefusalIsClearAndNotRetried(t *testing.T) {
	for _, code := range []string{"owner_unresolved", "owner_mismatch", "owner_disabled"} {
		t.Run(code, func(t *testing.T) {
			fs := newFakeBotmuxTurnsServer(t)
			fs.caps = []string{transcript.BotmuxCapOwnerActor, transcript.BotmuxCapOwnerUnionID}
			fs.triggerStatus, fs.triggerErr = http.StatusForbidden, code
			h := fs.makeHost("")
			dashboards := 0
			run := h.run
			h.run = func(ctx context.Context, args ...string) ([]byte, error) {
				if len(args) > 0 && args[0] == "dashboard" {
					dashboards++
				}
				return run(ctx, args...)
			}
			err := h.Prompt(context.Background(), host.PaneRef{Kind: host.Botmux, ID: bmxSIDa}, "hello")
			if !errors.Is(err, host.ErrNotDelivered) {
				t.Fatalf("err = %v, want not delivered", err)
			}
			if got, ok := OwnerRefusalKind(err); !ok || got != code {
				t.Fatalf("OwnerRefusalKind(%v) = %q, %v; want %q", err, got, ok, code)
			}
			if len(fs.triggers) != 1 {
				t.Fatalf("an owner refusal must not be retried: %d POSTs", len(fs.triggers))
			}
			if dashboards != 1 {
				t.Fatalf("an owner refusal must not refresh the dashboard token: %d dashboard reads", dashboards)
			}
		})
	}

	// A 403 without an owner code is still a stale token: refreshed and tried once more.
	fs := newFakeBotmuxTurnsServer(t)
	fs.caps = []string{transcript.BotmuxCapOwnerActor}
	fs.triggerStatus = http.StatusForbidden
	h := fs.makeHost("")
	if err := h.Prompt(context.Background(), host.PaneRef{Kind: host.Botmux, ID: bmxSIDa}, "hello"); !errors.Is(err, host.ErrNotDelivered) {
		t.Fatalf("err = %v, want not delivered", err)
	}
	if len(fs.triggers) != 2 {
		t.Fatalf("a plain 403 is retried once after a refresh: %d POSTs", len(fs.triggers))
	}
}

// The scan reads only union_ids from bots.json: the ownerUnionId and allowedUsers' on_… entries, deduplicated, those a
// bot names as its only person first. Secrets, open_ids, e-mail addresses and the path never reach the answer.
func TestBotmuxOwnerCandidatesScan(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bots.json")
	bots := []map[string]any{
		{"larkAppId": "cli_a", "larkAppSecret": "s3cr3t-a", "allowedUsers": []any{"on_alice"}, "ownerOpenId": "ou_alice"},
		{"larkAppId": "cli_b", "larkAppSecret": "s3cr3t-b", "allowedUsers": []any{"on_alice"}},
		{"larkAppId": "cli_c", "larkAppSecret": "s3cr3t-c", "allowedUsers": []any{"on_bob", "carol@example.com", "on_alice", 7}},
		{"larkAppId": "cli_d", "ownerUnionId": "on_dave", "allowedUsers": []any{"on_bob", "on_dave"}, "env": map[string]any{"TOKEN": "on_fake"}},
		{"larkAppId": "cli_e", "ownerUnionId": "bad value", "allowedUsers": []any{"on_x y"}},
	}
	b, _ := json.Marshal(bots)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	got := CandidatesAt(path)
	want := []proto.BotmuxOwnerCandidate{
		{UnionID: "on_alice", Bots: 3, Sole: 2},
		{UnionID: "on_dave", Bots: 1, Sole: 1},
		{UnionID: "on_bob", Bots: 2, Sole: 0},
	}
	if !reflect.DeepEqual(got.Candidates, want) {
		t.Fatalf("candidates = %+v, want %+v", got.Candidates, want)
	}
	raw, _ := json.Marshal(got)
	for _, secret := range []string{"s3cr3t", "ou_alice", "example.com", "cli_", "on_fake", dir} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("the answer leaks %q: %s", secret, raw)
		}
	}
	before, _ := os.ReadFile(path)
	if !reflect.DeepEqual(before, b) {
		t.Fatal("the scan changed bots.json")
	}

	// {"bots": [...]} is read the same; a missing, oversized or broken file is no candidates.
	wrapped, _ := json.Marshal(map[string]any{"bots": bots[:1]})
	_ = os.WriteFile(path, wrapped, 0o600)
	if got := CandidatesAt(path).Candidates; len(got) != 1 || got[0].UnionID != "on_alice" {
		t.Fatalf("wrapped bots = %+v", got)
	}
	_ = os.WriteFile(path, []byte("{not json"), 0o600)
	if got := CandidatesAt(path).Candidates; got == nil || len(got) != 0 {
		t.Fatalf("broken file = %+v, want an empty list", got)
	}
	if got := CandidatesAt(filepath.Join(dir, "missing.json")).Candidates; got == nil || len(got) != 0 {
		t.Fatalf("missing file = %+v, want an empty list", got)
	}
	big := make([]byte, botsMaxBytes+1)
	_ = os.WriteFile(path, big, 0o600)
	if got := CandidatesAt(path).Candidates; len(got) != 0 {
		t.Fatalf("oversized file = %+v, want an empty list", got)
	}
}

// BOTS_CONFIG names the exact file botmux loads; else ~/.botmux/bots.json.
func TestBotmuxBotsPath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BOTS_CONFIG", "")
	if got := BotsPath(); got != filepath.Join(home, ".botmux", "bots.json") {
		t.Fatalf("default path = %q", got)
	}
	custom := filepath.Join(home, "alt", "bots.json")
	t.Setenv("BOTS_CONFIG", custom)
	if got := BotsPath(); got != custom {
		t.Fatalf("BOTS_CONFIG path = %q, want %q", got, custom)
	}
}

// botmux puts its code in errorCode and its words in error (deepcoldy/botmux#3954); an answer with only a bare code in
// error is read the same, and words alone are no code.
func TestBotmuxTriggerAnswerCode(t *testing.T) {
	for _, tc := range []struct {
		raw, code string
	}{
		{`{"ok":false,"errorCode":"owner_mismatch","error":"actorUnionId does not name this bot's owner"}`, "owner_mismatch"},
		{`{"ok":false,"error":"owner_unresolved"}`, "owner_unresolved"},
		{`{"ok":false,"error":"bot owner is not configured"}`, ""},
		{`{"ok":true}`, ""},
	} {
		var a triggerAnswer
		if err := json.Unmarshal([]byte(tc.raw), &a); err != nil {
			t.Fatal(err)
		}
		if got := a.code(); got != tc.code {
			t.Errorf("%s: code = %q, want %q", tc.raw, got, tc.code)
		}
	}
}

// Who a message to a Cursor session speaks for is decided exactly as for a Claude Code one: the same requests, byte for
// byte, and the same refusals, whatever the owner setting, the instance's capabilities and its answer. The target is
// always the botmux session, never the Cursor conversation.
func TestBotmuxCursorSendsKeepTheOwnerCheck(t *testing.T) {
	both := []string{transcript.BotmuxCapOwnerActor, transcript.BotmuxCapOwnerUnionID}
	for _, tc := range []struct {
		name           string
		owner          proto.BotmuxOwnerUnionID
		caps           []string
		status         int
		code           string
		actor, unionID any
		refused        string
		posts          int
	}{
		{name: "no owner set", caps: both, posts: 1},
		{name: "owner", owner: bmxOwner, caps: both, actor: "owner", unionID: string(bmxOwner), posts: 1},
		{name: "botmux names no owner id", owner: bmxOwner, caps: both[:1], actor: "owner", posts: 1},
		{name: "botmux takes no owner", owner: bmxOwner, posts: 1},
		{name: "another person's id", owner: bmxOwner, caps: both, status: http.StatusForbidden, code: "owner_mismatch",
			actor: "owner", unionID: string(bmxOwner), refused: "owner_mismatch", posts: 1},
		{name: "owner unresolved", owner: bmxOwner, caps: both, status: http.StatusForbidden, code: "owner_unresolved",
			actor: "owner", unionID: string(bmxOwner), refused: "owner_unresolved", posts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			send := func(row map[string]any) ([]map[string]any, error) {
				fs := newFakeBotmuxTurnsServer(t)
				fs.caps, fs.triggerStatus, fs.triggerErr = tc.caps, tc.status, tc.code
				h := fs.makeHost("")
				h.SetOwner(tc.owner)
				run := h.run
				h.run = func(ctx context.Context, args ...string) ([]byte, error) {
					if args[0] != "observe" {
						return run(ctx, args...)
					}
					return json.Marshal(map[string]any{"schemaVersion": 1, "daemons": []any{map[string]any{
						"larkAppId": bmxApp, "probe": map[string]any{"status": "ok"}, "sessions": []any{row}}}})
				}
				err := h.Prompt(context.Background(), host.PaneRef{Kind: host.Botmux, ID: bmxSIDa}, "hello")
				return fs.triggers, err
			}
			got, err := send(bmxCursorRow(bmxSIDa, "alive", "idle", bmxCursorConv))
			like, likeErr := send(bmxRow(bmxSIDa, "claude-code", "alive", "idle", false, "topic"))
			if !reflect.DeepEqual(got, like) || (err == nil) != (likeErr == nil) {
				t.Fatalf("Cursor sent %+v (%v), Claude Code %+v (%v)", got, err, like, likeErr)
			}
			if len(got) != tc.posts {
				t.Fatalf("%d POSTs, want %d", len(got), tc.posts)
			}
			req := got[0]
			if req["actor"] != tc.actor || req["actorUnionId"] != tc.unionID {
				t.Fatalf("spoke as %v %v, want %v %v", req["actor"], req["actorUnionId"], tc.actor, tc.unionID)
			}
			if env := req["envelope"].(map[string]any); env["trusted"] != false {
				t.Fatalf("envelope = %v", env)
			}
			if target := req["target"].(map[string]any); target["sessionId"] != bmxSIDa || target["botId"] != bmxApp {
				t.Fatalf("target = %v", target)
			}
			kind, isOwner := OwnerRefusalKind(err)
			if kind != tc.refused || isOwner != (tc.refused != "") || isOwner != errors.Is(err, host.ErrNotDelivered) {
				t.Fatalf("err = %v, want refusal %q", err, tc.refused)
			}
		})
	}

	// The conversation id is no address: only a session botmux listed takes a message.
	fs := newFakeBotmuxTurnsServer(t)
	h := fs.makeHost("")
	if err := h.Prompt(context.Background(), host.PaneRef{Kind: host.Botmux, ID: bmxCursorConv}, "x"); !errors.Is(err, host.ErrNotDelivered) || len(fs.triggers) != 0 {
		t.Fatalf("sent by conversation id: %v, %d POSTs", err, len(fs.triggers))
	}
}
