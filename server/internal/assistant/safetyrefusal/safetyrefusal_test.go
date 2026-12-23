package safetyrefusal

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func fallbackSession(answered bool) proto.Session {
	return proto.Session{
		SessionID: "agent01",
		Status:    proto.StatusDone,
		State:     proto.StateIdle,
		LastText:  "All tests pass; the migration is in place.",
		ModelFallback: &proto.ModelRefusal{
			Subtype:          "model_refusal_fallback",
			OriginalModel:    "claude-original",
			FallbackModel:    "claude-fallback",
			Category:         proto.ModelRecoveryReasonSafeguards,
			Scope:            "session",
			Explanation:      "the model's safety classifier refused the request",
			FallbackAnswered: answered,
		},
	}
}

func TestBlocksAutoRetry(t *testing.T) {
	cases := []struct {
		name    string
		session func() proto.Session
		code    string
		want    bool
	}{
		{
			name: "direct_safeguards_turn_error",
			session: func() proto.Session {
				return proto.Session{Status: proto.StatusDone, TurnError: "The model's safeguards flagged this request."}
			},
			want: true,
		},
		{
			name: "refusal_wrapped_in_500_transient",
			session: func() proto.Session {
				return proto.Session{Status: proto.StatusDone, TurnErrorKind: proto.TurnErrorTransient, TurnError: "API Error: 500 safety classifier refused"}
			},
			want: true,
		},
		{
			name: "content_filter_with_503",
			session: func() proto.Session {
				return proto.Session{Status: proto.StatusDone, TurnError: "API Error: 503 content_filter"}
			},
			want: true,
		},
		{
			name: "stop_reason_refusal_json",
			session: func() proto.Session {
				return proto.Session{Status: proto.StatusDone, TurnError: `{"stop_reason":"refusal"}`}
			},
			want: true,
		},
		{
			name: "cant_help_start_new_session",
			session: func() proto.Session {
				return proto.Session{Status: proto.StatusDone, TurnError: "Claude Code can't help with this. Start a new session to continue."}
			},
			want: true,
		},
		{
			name: "fallback_unavailable_code",
			session: func() proto.Session {
				c := fallbackSession(false)
				c.TurnError, c.TurnErrorCode = "model not found", proto.TurnErrorModelFallbackUnavailable
				return c
			},
			code: proto.TurnErrorModelFallbackUnavailable,
			want: true,
		},
		{
			name: "fallback_followed_by_503_non_safety_error_answered",
			session: func() proto.Session {
				c := fallbackSession(true)
				c.TurnError = "API Error: 503 Service Unavailable"
				return c
			},
			want: false,
		},
		{
			name: "fallback_followed_by_503_non_safety_error_unanswered",
			session: func() proto.Session {
				c := fallbackSession(false)
				c.TurnError = "API Error: 503 Service Unavailable"
				return c
			},
			want: false,
		},
		{
			name: "fallback_followed_by_quota_error",
			session: func() proto.Session {
				c := fallbackSession(true)
				c.TurnError, c.TurnErrorKind = "You've hit your usage limit", proto.TurnErrorUsageLimit
				return c
			},
			want: false,
		},
		{
			name: "legacy_node_fallback_without_answered_field",
			session: func() proto.Session {
				c := fallbackSession(true)
				raw, _ := json.Marshal(c.ModelFallback)
				var legacy map[string]any
				_ = json.Unmarshal(raw, &legacy)
				delete(legacy, "fallback_answered")
				raw, _ = json.Marshal(legacy)
				var back proto.ModelRefusal
				if err := json.Unmarshal(raw, &back); err != nil {
					panic(err)
				}
				c.ModelFallback = &back
				c.TurnError = "API Error: 503 overloaded"
				return c
			},
			want: false,
		},
		{
			name: "codex_cyber_policy_turn_error",
			session: func() proto.Session {
				return proto.Session{Status: proto.StatusDone, TurnError: "This request has been flagged for possible cybersecurity risk."}
			},
			want: true,
		},
		{
			name: "codex_bio_policy_turn_error",
			session: func() proto.Session {
				return proto.Session{Status: proto.StatusDone, TurnError: "This content was flagged for possible biological risk."}
			},
			want: true,
		},
		{
			name: "codex_invalid_prompt_safety_turn_error",
			session: func() proto.Session {
				return proto.Session{Status: proto.StatusDone, TurnError: "Invalid prompt: we've limited access to this content for safety reasons."}
			},
			want: true,
		},
		{
			name: "claude_safeguards_sometimes_flag_turn_error",
			session: func() proto.Session {
				return proto.Session{Status: proto.StatusDone, TurnError: "Sample Model can't respond to your last message with this content. Safeguards sometimes flag harmless images."}
			},
			want: true,
		},
		{
			name: "ordinary_reply_quoting_refusal_wording_without_turn_error",
			session: func() proto.Session {
				return proto.Session{
					Status:   proto.StatusDone,
					State:    proto.StateIdle,
					LastText: "The error text is: This request has been flagged for possible cybersecurity risk. Safeguards sometimes flag harmless images.",
				}
			},
			want: false,
		},
		{
			name: "ordinary_transient_503",
			session: func() proto.Session {
				return proto.Session{Status: proto.StatusDone, TurnError: "API Error: 503 Service Unavailable"}
			},
			want: false,
		},
		{
			name: "ordinary_rate_limit_429",
			session: func() proto.Session {
				return proto.Session{Status: proto.StatusDone, TurnError: "API Error: 429 too many requests"}
			},
			want: false,
		},
		{
			name: "ordinary_model_not_found_without_refusal_fallback",
			session: func() proto.Session {
				return proto.Session{Status: proto.StatusDone, TurnError: "API Error: 404 model_not_found"}
			},
			want: false,
		},
		{
			name: "ordinary_idle_session",
			session: func() proto.Session {
				return proto.Session{Status: proto.StatusIdle, LastText: "Done."}
			},
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := BlocksAutoRetry(tc.session(), tc.code); got != tc.want {
				t.Fatalf("BlocksAutoRetry = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestText(t *testing.T) {
	for _, sample := range []string{
		"The model's safeguards flagged this request.",
		"Claude Code can't help with this. Start a new session to continue.",
		"safety classifier refused",
		"safety_classifier",
		"provider safety refusal",
		"content_filter",
		"This request has been flagged for possible cybersecurity risk.",
		"This content was flagged for possible biological risk.",
		"Invalid prompt: we've limited access to this content for safety reasons.",
		"Sample Model can't respond to your last message with this content. Safeguards sometimes flag harmless images.",
		`{"stop_reason":"refusal"}`,
		`{"stop_reason": "refusal"}`,
	} {
		if !Text(sample) {
			t.Errorf("Text(%q) = false, want true", sample)
		}
	}
	for _, sample := range []string{
		"",
		"API Error: 503 Service Unavailable",
		"API Error: 429 too many requests",
		"API Error: 404 model_not_found",
		"Done.",
		"can't help with this",
	} {
		if Text(sample) {
			t.Errorf("Text(%q) = true, want false", sample)
		}
	}
}
