package clientop

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestValidateSendControls(t *testing.T) {
	t.Run("steer validation", func(t *testing.T) {
		p := map[string]any{"steer": true}
		if st, code, key := ValidateSendControls(p, true); st != 0 || code != "" || key != "" {
			t.Fatalf("valid steer returned (%d, %q, %q)", st, code, key)
		}
		st, code, key := ValidateSendControls(map[string]any{"steer": "yes"}, true)
		if st != http.StatusBadRequest || code != "invalid_steer" || key != "hub-send.invalid_steer" {
			t.Fatalf("invalid steer returned (%d, %q, %q)", st, code, key)
		}
	})

	t.Run("migrate_auth_mode empty or nil is stripped even when migration is disallowed", func(t *testing.T) {
		for _, val := range []any{nil, "", "   \t "} {
			p := map[string]any{"text": "hi", "migrate_auth_mode": val}
			if st, code, key := ValidateSendControls(p, false); st != 0 || code != "" || key != "" {
				t.Fatalf("empty migrate_auth_mode (%#v) returned (%d, %q, %q)", val, st, code, key)
			}
			if _, exists := p["migrate_auth_mode"]; exists {
				t.Fatalf("empty migrate_auth_mode (%#v) was not deleted: %v", val, p)
			}
		}
	})

	t.Run("valid migrate_auth_mode canonicalizes for owner and forbids non-owner", func(t *testing.T) {
		for _, tc := range []struct {
			in   string
			want string
		}{
			{"oauth", proto.AgyAuthModeOAuth},
			{" OAuth ", proto.AgyAuthModeOAuth},
			{"gemini-api-key", proto.AgyAuthModeGeminiAPIKey},
			{" GEMINI-API-KEY ", proto.AgyAuthModeGeminiAPIKey},
		} {
			p := map[string]any{"text": "hi", "migrate_auth_mode": tc.in}
			if st, code, key := ValidateSendControls(p, true); st != 0 || code != "" || key != "" {
				t.Fatalf("owner migrate %q returned (%d, %q, %q)", tc.in, st, code, key)
			}
			if p["migrate_auth_mode"] != tc.want {
				t.Fatalf("canonicalized mode = %#v, want %q", p["migrate_auth_mode"], tc.want)
			}
			blocked := map[string]any{"text": "hi", "migrate_auth_mode": tc.in}
			st, code, key := ValidateSendControls(blocked, false)
			if st != http.StatusForbidden || code != "forbidden" || key != "hub-send.migrate_forbidden" {
				t.Fatalf("non-owner migrate %q returned (%d, %q, %q)", tc.in, st, code, key)
			}
		}
	})

	t.Run("invalid migrate_auth_mode fails with 400", func(t *testing.T) {
		for _, bad := range []any{true, 42, []string{"oauth"}, "api-key", "native", "corp"} {
			for _, allow := range []bool{true, false} {
				st, code, key := ValidateSendControls(map[string]any{"migrate_auth_mode": bad}, allow)
				if st != http.StatusBadRequest || code != "invalid_migrate_auth_mode" || key != "hub-send.invalid_migrate_auth_mode" {
					t.Fatalf("bad=%#v allow=%v returned (%d, %q, %q)", bad, allow, st, code, key)
				}
			}
		}
	})

	t.Run("case-variant keys cannot bypass steer or migrate_auth_mode validation or authz", func(t *testing.T) {
		// Non-owner smuggling Migrate_Auth_Mode via case variant must be forbidden.
		for _, k := range []string{"Migrate_Auth_Mode", "MIGRATE_AUTH_MODE", "migrate_Auth_Mode"} {
			blocked := map[string]any{"text": "hi", k: "oauth"}
			st, code, key := ValidateSendControls(blocked, false)
			if st != http.StatusForbidden || code != "forbidden" || key != "hub-send.migrate_forbidden" {
				t.Fatalf("non-owner %q returned (%d, %q, %q), want 403 forbidden", k, st, code, key)
			}

			// Owner valid case variant is canonicalized to lowercase key and value.
			allowed := map[string]any{"text": "hi", k: " OAuth "}
			if st, code, key := ValidateSendControls(allowed, true); st != 0 || code != "" || key != "" {
				t.Fatalf("owner %q returned (%d, %q, %q)", k, st, code, key)
			}
			if _, oldExists := allowed[k]; oldExists {
				t.Fatalf("non-canonical key %q was not removed: %v", k, allowed)
			}
			if allowed["migrate_auth_mode"] != proto.AgyAuthModeOAuth {
				t.Fatalf("canonicalized mode = %#v, want %q", allowed["migrate_auth_mode"], proto.AgyAuthModeOAuth)
			}

			// Empty/nil case variant is stripped cleanly.
			empty := map[string]any{"text": "hi", k: "  "}
			if st, code, key := ValidateSendControls(empty, false); st != 0 || code != "" || key != "" {
				t.Fatalf("empty %q returned (%d, %q, %q)", k, st, code, key)
			}
			if _, exists := empty[k]; exists {
				t.Fatalf("empty %q was not deleted: %v", k, empty)
			}

			// Invalid case-variant value returns 400.
			bad := map[string]any{k: "native"}
			st, code, key = ValidateSendControls(bad, true)
			if st != http.StatusBadRequest || code != "invalid_migrate_auth_mode" || key != "hub-send.invalid_migrate_auth_mode" {
				t.Fatalf("bad %q returned (%d, %q, %q)", k, st, code, key)
			}
		}

		// Duplicate/colliding case-variant keys for migrate_auth_mode fail closed with 400.
		for _, dup := range []map[string]any{
			{"migrate_auth_mode": "", "Migrate_Auth_Mode": "oauth"},
			{"migrate_auth_mode": nil, "MIGRATE_AUTH_MODE": "oauth"},
			{"migrate_auth_mode": "oauth", "Migrate_Auth_Mode": "gemini-api-key"},
		} {
			for _, allow := range []bool{true, false} {
				p := make(map[string]any, len(dup))
				for k, v := range dup {
					p[k] = v
				}
				st, code, key := ValidateSendControls(p, allow)
				if st != http.StatusBadRequest || code != "invalid_migrate_auth_mode" || key != "hub-send.invalid_migrate_auth_mode" {
					t.Fatalf("duplicate migrate_auth_mode %v (allow=%v) returned (%d, %q, %q)", dup, allow, st, code, key)
				}
			}
		}

		// Case-variant steer validation and collision rejection.
		for _, k := range []string{"Steer", "STEER", "sTeEr"} {
			bad := map[string]any{k: "yes"}
			st, code, key := ValidateSendControls(bad, true)
			if st != http.StatusBadRequest || code != "invalid_steer" || key != "hub-send.invalid_steer" {
				t.Fatalf("bad %q returned (%d, %q, %q)", k, st, code, key)
			}
			good := map[string]any{k: true}
			if st, code, key := ValidateSendControls(good, true); st != 0 || code != "" || key != "" {
				t.Fatalf("good %q returned (%d, %q, %q)", k, st, code, key)
			}
			if _, oldExists := good[k]; oldExists || good["steer"] != true {
				t.Fatalf("canonicalized steer map = %v", good)
			}
		}
		st, code, key := ValidateSendControls(map[string]any{"steer": false, "Steer": true}, true)
		if st != http.StatusBadRequest || code != "invalid_steer" || key != "hub-send.invalid_steer" {
			t.Fatalf("duplicate steer returned (%d, %q, %q)", st, code, key)
		}
	})
}

func TestRapidValidateSendControlsCaseFoldInvariants(t *testing.T) {
	steerVariants := []string{"steer", "Steer", "STEER", "sTeEr"}
	migrateVariants := []string{"migrate_auth_mode", "Migrate_Auth_Mode", "MIGRATE_AUTH_MODE", "migrate_Auth_Mode"}
	rapid.Check(t, func(rt *rapid.T) {
		allowMigrate := rapid.Bool().Draw(rt, "allowMigrate")
		// Any single case-variant migrate_auth_mode carrying a valid mode must be forbidden when !allowMigrate
		// and canonicalized to exact lowercase key+value when allowMigrate.
		mk := rapid.SampledFrom(migrateVariants).Draw(rt, "migrateKey")
		mode := rapid.SampledFrom([]string{"oauth", " OAuth ", "gemini-api-key", " GEMINI-API-KEY "}).Draw(rt, "mode")
		p := map[string]any{"text": "hi", mk: mode}
		st, code, key := ValidateSendControls(p, allowMigrate)
		if !allowMigrate {
			if st != http.StatusForbidden || code != "forbidden" || key != "hub-send.migrate_forbidden" {
				rt.Fatalf("non-owner %q=%q got (%d, %q, %q)", mk, mode, st, code, key)
			}
		} else {
			if st != 0 || code != "" || key != "" {
				rt.Fatalf("owner %q=%q got (%d, %q, %q)", mk, mode, st, code, key)
			}
			for k := range p {
				if strings.EqualFold(k, "migrate_auth_mode") && k != "migrate_auth_mode" {
					rt.Fatalf("non-canonical key %q remained after validation: %v", k, p)
				}
			}
			if _, ok := p["migrate_auth_mode"].(string); !ok {
				rt.Fatalf("canonical migrate_auth_mode missing: %v", p)
			}
		}

		// Two distinct case-variant keys for migrate_auth_mode always fail closed with 400.
		mk2 := rapid.SampledFrom(migrateVariants).Filter(func(s string) bool { return s != mk }).Draw(rt, "migrateKey2")
		dupM := map[string]any{mk: "", mk2: mode}
		st, code, key = ValidateSendControls(dupM, allowMigrate)
		if st != http.StatusBadRequest || code != "invalid_migrate_auth_mode" || key != "hub-send.invalid_migrate_auth_mode" {
			rt.Fatalf("colliding migrate keys (%q, %q) got (%d, %q, %q)", mk, mk2, st, code, key)
		}

		// Two distinct case-variant keys for steer always fail closed with 400.
		sk := rapid.SampledFrom(steerVariants).Draw(rt, "steerKey")
		sk2 := rapid.SampledFrom(steerVariants).Filter(func(s string) bool { return s != sk }).Draw(rt, "steerKey2")
		dupS := map[string]any{sk: false, sk2: true}
		st, code, key = ValidateSendControls(dupS, allowMigrate)
		if st != http.StatusBadRequest || code != "invalid_steer" || key != "hub-send.invalid_steer" {
			rt.Fatalf("colliding steer keys (%q, %q) got (%d, %q, %q)", sk, sk2, st, code, key)
		}
	})
}

func TestRapidValidateSendControlsInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		allowMigrate := rapid.Bool().Draw(t, "allowMigrate")
		steerKind := rapid.SampledFrom([]string{"absent", "bool", "bad"}).Draw(t, "steerKind")
		migrateKind := rapid.SampledFrom([]string{"absent", "nil", "blank", "oauth", "gemini-api-key", "bad-string", "bad-type"}).Draw(t, "migrateKind")

		p := map[string]any{"text": "ping"}
		switch steerKind {
		case "bool":
			p["steer"] = rapid.Bool().Draw(t, "steerBool")
		case "bad":
			p["steer"] = rapid.SampledFrom([]any{"true", 1, nil, []any{}}).Draw(t, "steerBad")
		}
		switch migrateKind {
		case "nil":
			p["migrate_auth_mode"] = nil
		case "blank":
			p["migrate_auth_mode"] = rapid.SampledFrom([]string{"", " ", "\t\n"}).Draw(t, "blank")
		case "oauth":
			p["migrate_auth_mode"] = rapid.SampledFrom([]string{"oauth", "OAUTH", " OAuth "}).Draw(t, "oauth")
		case "gemini-api-key":
			p["migrate_auth_mode"] = rapid.SampledFrom([]string{"gemini-api-key", "GEMINI-API-KEY", " Gemini-API-Key "}).Draw(t, "apiKey")
		case "bad-string":
			p["migrate_auth_mode"] = rapid.String().Filter(func(s string) bool {
				trim := strings.ToLower(strings.TrimSpace(s))
				return trim != "" && trim != proto.AgyAuthModeOAuth && trim != proto.AgyAuthModeGeminiAPIKey
			}).Draw(t, "badMode")
		case "bad-type":
			p["migrate_auth_mode"] = rapid.SampledFrom([]any{true, 0, map[string]any{}, []string{}}).Draw(t, "badType")
		}

		st, code, key := ValidateSendControls(p, allowMigrate)
		if steerKind == "bad" {
			if st != http.StatusBadRequest || code != "invalid_steer" || key != "hub-send.invalid_steer" {
				t.Fatalf("bad steer: got (%d, %q, %q)", st, code, key)
			}
			return
		}
		switch migrateKind {
		case "absent", "nil", "blank":
			if st != 0 || code != "" || key != "" {
				t.Fatalf("absent/empty migrate: got (%d, %q, %q)", st, code, key)
			}
			if _, exists := p["migrate_auth_mode"]; exists {
				t.Fatalf("empty migrate_auth_mode left in params: %v", p)
			}
		case "bad-string", "bad-type":
			if st != http.StatusBadRequest || code != "invalid_migrate_auth_mode" || key != "hub-send.invalid_migrate_auth_mode" {
				t.Fatalf("bad migrate (%s): got (%d, %q, %q)", migrateKind, st, code, key)
			}
		case "oauth", "gemini-api-key":
			if !allowMigrate {
				if st != http.StatusForbidden || code != "forbidden" || key != "hub-send.migrate_forbidden" {
					t.Fatalf("disallowed migrate: got (%d, %q, %q)", st, code, key)
				}
			} else {
				if st != 0 || code != "" || key != "" || p["migrate_auth_mode"] != migrateKind {
					t.Fatalf("allowed migrate (%s): got (%d, %q, %q) val=%#v", migrateKind, st, code, key, p["migrate_auth_mode"])
				}
			}
		}
	})
}

func TestKeepableMessageMigrateAuthMode(t *testing.T) {
	t.Run("preserves canonical native migrate_auth_mode and strips non-whitelisted fields", func(t *testing.T) {
		for _, tc := range []struct {
			in   string
			want string
		}{
			{"oauth", proto.AgyAuthModeOAuth},
			{" OAuth ", proto.AgyAuthModeOAuth},
			{"gemini-api-key", proto.AgyAuthModeGeminiAPIKey},
			{" GEMINI-API-KEY ", proto.AgyAuthModeGeminiAPIKey},
		} {
			got := KeepableMessage(context.Background(), map[string]any{
				"text":                "resume conversation",
				"client_msg_id":       "m-1",
				"launcher":            "agy",
				"model":               "gemini-2.5-pro",
				"effort":              "high",
				"migrate_auth_mode":   tc.in,
				"live_snapshot":       "must-not-keep",
				"recover_owner_input": true,
				"steer":               false,
			}, true)
			if got["migrate_auth_mode"] != tc.want {
				t.Fatalf("in=%q: migrate_auth_mode=%#v, want %q", tc.in, got["migrate_auth_mode"], tc.want)
			}
			if got["text"] != "resume conversation" || got["client_msg_id"] != "m-1" || got["launcher"] != "agy" || got["model"] != "gemini-2.5-pro" || got["effort"] != "high" {
				t.Fatalf("in=%q: standard fields altered: %#v", tc.in, got)
			}
			for _, dropped := range []string{"live_snapshot", "recover_owner_input", "steer"} {
				if _, exists := got[dropped]; exists {
					t.Fatalf("in=%q: non-whitelisted field %q leaked into kept params: %#v", tc.in, dropped, got)
				}
			}
		}
	})

	t.Run("drops absent, empty, non-string, and unknown migrate_auth_mode fail-closed", func(t *testing.T) {
		for _, bad := range []any{nil, "", "   ", true, 42, []string{"oauth"}, map[string]any{"mode": "oauth"}, "api-key", "agy@work", "native"} {
			got := KeepableMessage(context.Background(), map[string]any{
				"text":              "hello",
				"client_msg_id":     "m-bad",
				"migrate_auth_mode": bad,
			}, true)
			if _, exists := got["migrate_auth_mode"]; exists {
				t.Fatalf("bad=%#v: unexpected migrate_auth_mode kept: %#v", bad, got)
			}
		}
		got := KeepableMessage(context.Background(), map[string]any{"text": "hello", "client_msg_id": "m-absent"}, true)
		if _, exists := got["migrate_auth_mode"]; exists {
			t.Fatalf("absent migrate_auth_mode unexpectedly populated: %#v", got)
		}
	})
}

func TestRapidKeepableMessageMigrateAuthMode(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		kind := rapid.SampledFrom([]string{"absent", "nil", "blank", "oauth", "gemini-api-key", "bad-string", "bad-type"}).Draw(t, "kind")
		extraKey := rapid.SampledFrom([]string{"live_snapshot", "steer", "recover_owner_input", "public", "channel"}).Draw(t, "extraKey")
		in := map[string]any{
			"text":          "msg",
			"client_msg_id": "id-1",
			extraKey:        "drop-me",
		}
		var wantMode string
		switch kind {
		case "nil":
			in["migrate_auth_mode"] = nil
		case "blank":
			in["migrate_auth_mode"] = rapid.SampledFrom([]string{"", " ", "\t\n"}).Draw(t, "blank")
		case "oauth":
			in["migrate_auth_mode"] = rapid.SampledFrom([]string{"oauth", "OAUTH", " OAuth "}).Draw(t, "oauth")
			wantMode = proto.AgyAuthModeOAuth
		case "gemini-api-key":
			in["migrate_auth_mode"] = rapid.SampledFrom([]string{"gemini-api-key", "GEMINI-API-KEY", " Gemini-API-Key "}).Draw(t, "apiKey")
			wantMode = proto.AgyAuthModeGeminiAPIKey
		case "bad-string":
			in["migrate_auth_mode"] = rapid.String().Filter(func(s string) bool {
				trim := strings.ToLower(strings.TrimSpace(s))
				return trim != proto.AgyAuthModeOAuth && trim != proto.AgyAuthModeGeminiAPIKey
			}).Draw(t, "badString")
		case "bad-type":
			in["migrate_auth_mode"] = rapid.SampledFrom([]any{true, 7, []any{"oauth"}, map[string]any{}}).Draw(t, "badType")
		}

		got := KeepableMessage(context.Background(), in, true)
		if _, leaked := got[extraKey]; leaked {
			t.Fatalf("non-whitelisted key %q leaked: %#v", extraKey, got)
		}
		if wantMode == "" {
			if _, exists := got["migrate_auth_mode"]; exists {
				t.Fatalf("kind=%s: expected migrate_auth_mode omitted, got %#v", kind, got["migrate_auth_mode"])
			}
		} else if got["migrate_auth_mode"] != wantMode {
			t.Fatalf("kind=%s: migrate_auth_mode=%#v, want %q", kind, got["migrate_auth_mode"], wantMode)
		}
	})
}
