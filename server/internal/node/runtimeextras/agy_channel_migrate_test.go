package runtimeextras

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

func TestNormalizeAgyChannelRefusal(t *testing.T) {
	for _, code := range []string{proto.CodeAgyChannelRequired, proto.CodeAgyChannelMismatch} {
		legacy := &rpc.Error{Code: code, Message: "bare refusal"}
		var receipts sessionexec.Deliveries
		err := receipts.Once("send-1", func() error {
			return NormalizeAgyPreExecError(true, legacy, "agy")
		})
		var refusal *rpc.Error
		if !errors.As(err, &refusal) || refusal.Code != code || !sessionexec.ConfirmedNotDelivered(err) {
			t.Fatalf("normalized %s = %+v, want confirmed non-delivery", code, err)
		}
		if prior, _ := receipts.Completed("send-1"); prior != nil {
			t.Fatalf("cached a refused %s send", code)
		}
		if NormalizeAgyPreExecError(false, legacy, "claude") != legacy {
			t.Fatalf("modified non-Antigravity %s refusal", code)
		}
		detailed := &rpc.Error{
			Code:    code,
			Message: "detailed",
			Data:    json.RawMessage(`{"delivered":"none","retryable":false,"reason":"sign_in_changed","migratable":true}`),
		}
		if got := NormalizeAgyPreExecError(true, detailed, "agy"); got != detailed {
			t.Fatalf("altered structured %s refusal: %+v", code, got)
		}
		for _, raw := range []string{`{"delivered":"unknown"}`, `{"delivered":"yes"}`} {
			uncertain := &rpc.Error{Code: code, Data: json.RawMessage(raw)}
			if NormalizeAgyPreExecError(true, uncertain, "agy") != uncertain {
				t.Fatalf("downgraded delivery evidence for %s: %s", code, raw)
			}
		}
	}
}

func TestWithAgyMigrateAuthMode(t *testing.T) {
	base := context.Background()
	for _, raw := range []string{
		``,
		`{}`,
		`{"text":"hi"}`,
		`{"migrate_auth_mode":null}`,
		`{"migrate_auth_mode":""}`,
		`{"migrate_auth_mode":"   "}`,
		`not-json`,
	} {
		ctx := WithAgyMigrateAuthMode(base, json.RawMessage(raw))
		if HasAgyMigrateAuthMode(ctx) {
			t.Fatalf("WithAgyMigrateAuthMode(%s) unexpectedly marked present", raw)
		}
	}

	for _, tc := range []struct {
		raw  string
		want string
	}{
		{`{"migrate_auth_mode":"gemini-api-key"}`, proto.AgyAuthModeGeminiAPIKey},
		{`{"migrate_auth_mode":" OAuth "}`, proto.AgyAuthModeOAuth},
	} {
		ctx := WithAgyMigrateAuthMode(base, json.RawMessage(tc.raw))
		if !HasAgyMigrateAuthMode(ctx) {
			t.Fatalf("WithAgyMigrateAuthMode(%s) not marked present", tc.raw)
		}
		spec, err := AgyNativeMigrateChannel(ctx, true, false, nil)
		if err != nil {
			t.Fatalf("AgyNativeMigrateChannel(%s): %v", tc.raw, err)
		}
		if spec == nil || spec.ID != "native" || spec.AuthMode != tc.want || !spec.Migrate || len(spec.Env) != 0 {
			t.Fatalf("channel spec for %s = %#v", tc.raw, spec)
		}
	}

	for _, bad := range []string{
		`{"migrate_auth_mode":true}`,
		`{"migrate_auth_mode":123}`,
		`{"migrate_auth_mode":["oauth"]}`,
		`{"migrate_auth_mode":"unknown"}`,
	} {
		ctx := WithAgyMigrateAuthMode(base, json.RawMessage(bad))
		if !HasAgyMigrateAuthMode(ctx) {
			t.Fatalf("WithAgyMigrateAuthMode(%s) must be present so downstream fails closed", bad)
		}
		_, err := AgyNativeMigrateChannel(ctx, true, false, nil)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != "bad_request" || !sessionexec.ConfirmedNotDelivered(err) {
			t.Fatalf("AgyNativeMigrateChannel(%s) = %+v, want undelivered bad_request", bad, err)
		}
	}
}

func TestApplyAgyChannelMigrationBoundaries(t *testing.T) {
	ctx := WithAgyMigrateAuthMode(context.Background(), json.RawMessage(`{"migrate_auth_mode":"gemini-api-key"}`))
	managed := &panebind.ChannelSpec{ID: "corp", AuthMode: "oauth", Rev: "r1"}

	t.Run("runtime send rejects non-agy, forbidden, and existing managed channels", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			isAgy     bool
			forbidden bool
			ch        *panebind.ChannelSpec
		}{
			{"non-agy", false, false, nil},
			{"forbidden", true, true, nil},
			{"managed channel already set", true, false, managed},
		} {
			ch, err := AgyNativeMigrateChannel(ctx, tc.isAgy, tc.forbidden, tc.ch)
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != proto.CodeAgyChannelMismatch || !sessionexec.ConfirmedNotDelivered(err) {
				t.Fatalf("%s: got %+v, want undelivered channel_mismatch", tc.name, err)
			}
			if ch != nil {
				t.Fatalf("%s: a refusal gave the channel %#v", tc.name, ch)
			}
		}
	})

	t.Run("assistant turn attaches migrate only for existing native owner sessions", func(t *testing.T) {
		spec, native, err := AgyAssistantChannel(ctx, true, false, false, true, nil)
		if err != nil {
			t.Fatalf("valid assistant migrate: %v", err)
		}
		if spec == nil || spec.ID != "native" || spec.AuthMode != proto.AgyAuthModeGeminiAPIKey || !spec.Migrate {
			t.Fatalf("assistant migrate spec = %#v", spec)
		}
		if native {
			t.Fatal("a migrated assistant turn also leaves its account")
		}

		for _, tc := range []struct {
			name        string
			isAgy       bool
			startedNew  bool
			noOwnerData bool
			ch          *panebind.ChannelSpec
		}{
			{"non-agy", false, false, false, nil},
			{"started new", true, true, false, nil},
			{"visitor/noOwnerData", true, false, true, nil},
			{"managed launcher", true, false, false, managed},
		} {
			ch, native, err := AgyAssistantChannel(ctx, tc.isAgy, tc.startedNew, tc.noOwnerData, true, tc.ch)
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != proto.CodeAgyChannelMismatch || !sessionexec.ConfirmedNotDelivered(err) {
				t.Fatalf("%s: got %+v, want undelivered channel_mismatch", tc.name, err)
			}
			if ch != nil || native {
				t.Fatalf("%s: blocked call gave a channel: %v, %v", tc.name, ch, native)
			}
		}
	})

	t.Run("assistant turn without migrate preserves existing channel and native_channel routing", func(t *testing.T) {
		if ch, native, err := AgyAssistantChannel(context.Background(), true, false, false, true, managed); err != nil || ch != managed || native {
			t.Fatalf("managed assistant turn = %v, %v, %v", ch, native, err)
		}
		if ch, native, err := AgyAssistantChannel(context.Background(), true, false, false, true, nil); err != nil || ch != nil || !native {
			t.Fatalf("launcher-changed native turn = %v, %v, %v", ch, native, err)
		}
	})
}

func TestRapidAgyMigrateRoutingInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		modeKind := rapid.SampledFrom([]string{"absent", "null", "empty", "oauth", "gemini-api-key", "bad-string", "bad-type"}).Draw(t, "modeKind")
		var raw json.RawMessage
		switch modeKind {
		case "absent":
			raw = json.RawMessage(`{"text":"hello"}`)
		case "null":
			raw = json.RawMessage(`{"migrate_auth_mode":null}`)
		case "empty":
			raw = json.RawMessage(`{"migrate_auth_mode":"   "}`)
		case "oauth":
			raw = json.RawMessage(`{"migrate_auth_mode":" OAuth "}`)
		case "gemini-api-key":
			raw = json.RawMessage(`{"migrate_auth_mode":"GEMINI-API-KEY"}`)
		case "bad-string":
			s := rapid.String().Filter(func(v string) bool {
				trim := strings.ToLower(strings.TrimSpace(v))
				return trim != "" && trim != proto.AgyAuthModeOAuth && trim != proto.AgyAuthModeGeminiAPIKey
			}).Draw(t, "badString")
			b, _ := json.Marshal(map[string]any{"migrate_auth_mode": s})
			raw = b
		case "bad-type":
			raw = rapid.SampledFrom([]json.RawMessage{
				json.RawMessage(`{"migrate_auth_mode":42}`),
				json.RawMessage(`{"migrate_auth_mode":false}`),
				json.RawMessage(`{"migrate_auth_mode":{}}`),
			}).Draw(t, "badType")
		}

		ctx := WithAgyMigrateAuthMode(context.Background(), raw)
		isAgy := rapid.Bool().Draw(t, "isAgy")
		forbidden := rapid.Bool().Draw(t, "forbidden")
		startedNew := rapid.Bool().Draw(t, "startedNew")
		noOwnerData := rapid.Bool().Draw(t, "noOwnerData")
		launcherChanged := rapid.Bool().Draw(t, "launcherChanged")
		hasManaged := rapid.Bool().Draw(t, "hasManaged")
		managed := &panebind.ChannelSpec{ID: "corp", AuthMode: "oauth", Rev: "r1"}

		var agyCh *panebind.ChannelSpec
		if hasManaged {
			agyCh = managed
		}
		spec, errRuntime := AgyNativeMigrateChannel(ctx, isAgy, forbidden, agyCh)
		switch modeKind {
		case "absent", "null", "empty":
			if HasAgyMigrateAuthMode(ctx) || errRuntime != nil || spec != agyCh {
				t.Fatalf("absent/empty modeKind=%s unexpectedly triggered: present=%v err=%v", modeKind, HasAgyMigrateAuthMode(ctx), errRuntime)
			}
		case "bad-string", "bad-type":
			var re *rpc.Error
			if !errors.As(errRuntime, &re) || re.Code != "bad_request" || !sessionexec.ConfirmedNotDelivered(errRuntime) {
				t.Fatalf("invalid runtime migrate must fail closed with bad_request: %+v", errRuntime)
			}
		default:
			if !isAgy || forbidden || hasManaged {
				var re *rpc.Error
				if !errors.As(errRuntime, &re) || re.Code != proto.CodeAgyChannelMismatch || !sessionexec.ConfirmedNotDelivered(errRuntime) {
					t.Fatalf("disallowed runtime migrate must fail closed with channel_mismatch: %+v", errRuntime)
				}
			} else {
				if errRuntime != nil {
					t.Fatalf("valid runtime migrate failed: %v", errRuntime)
				}
				if spec == nil || spec.ID != "native" || spec.AuthMode != modeKind || !spec.Migrate || len(spec.Env) != 0 {
					t.Fatalf("unexpected runtime spec: %+v", spec)
				}
			}
		}

		ch, native, errAsst := AgyAssistantChannel(ctx, isAgy, startedNew, noOwnerData, launcherChanged, agyCh)
		switch modeKind {
		case "absent", "null", "empty":
			if errAsst != nil {
				t.Fatalf("absent/empty assistant modeKind=%s failed: %v", modeKind, errAsst)
			}
			if ch != agyCh {
				t.Fatalf("managed assistant channel lost")
			}
			if native != (!hasManaged && isAgy && !startedNew && launcherChanged) {
				t.Fatalf("native_channel flag lost")
			}
		case "bad-string", "bad-type":
			var re *rpc.Error
			if !errors.As(errAsst, &re) || re.Code != "bad_request" || !sessionexec.ConfirmedNotDelivered(errAsst) {
				t.Fatalf("invalid assistant migrate must fail closed with bad_request: %+v", errAsst)
			}
		default:
			if !isAgy || startedNew || noOwnerData || hasManaged {
				var re *rpc.Error
				if !errors.As(errAsst, &re) || re.Code != proto.CodeAgyChannelMismatch || !sessionexec.ConfirmedNotDelivered(errAsst) {
					t.Fatalf("disallowed assistant migrate must fail closed with channel_mismatch: %+v", errAsst)
				}
			} else {
				if errAsst != nil {
					t.Fatalf("valid assistant migrate failed: %v", errAsst)
				}
				if ch == nil || ch.ID != "native" || ch.AuthMode != modeKind || !ch.Migrate || len(ch.Env) != 0 {
					t.Fatalf("unexpected assistant spec: %+v", ch)
				}
				if native {
					t.Fatalf("native_channel must not coexist with migrate channel")
				}
			}
		}
	})
}
