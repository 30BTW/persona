package settings

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

type replyWakeProfile struct{ Mode string }

func TestSetAgentReplyWakeDefault(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		raw     string
		current string
		want    string
		wantErr string
		saves   int
	}{
		{name: "invalid value", raw: `"bogus"`, current: "immediate", wantErr: "immediate, deferred or none"},
		{name: "number", raw: `123`, current: "immediate", wantErr: "immediate, deferred or none"},
		{name: "empty string", raw: `""`, current: "immediate", wantErr: "immediate, deferred or none"},
		{name: "unchanged", raw: `"none"`, current: "none", saves: 0},
		{name: "change", raw: `"deferred"`, current: "immediate", want: "deferred", saves: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saves := 0
			prepared, err := SetAgentReplyWakeDefault[replyWakeProfile](ctx, json.RawMessage(tc.raw), tc.current,
				func() bool { return true },
				func(_ context.Context, assign func(*replyWakeProfile) error) error {
					saves++
					return assign(&replyWakeProfile{Mode: tc.current})
				},
				func(context.Context) {},
				func(v replyWakeProfile) any { return v.Mode },
				func(v *replyWakeProfile, value string) error { v.Mode = value; return nil })
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.saves == 0 {
				if prepared.summary != "assistant.agent_reply_wake_default is unchanged" || prepared.apply != nil || prepared.reversible != nil {
					t.Fatalf("unchanged returned %+v", prepared)
				}
				return
			}
			if prepared.cardText == nil || prepared.reversible == nil {
				t.Fatal("missing card or reversible image")
			}
			if got, err := prepared.apply(ctx); err != nil || got != prepared.summary {
				t.Fatalf("apply = %q, %v; summary %q", got, err, prepared.summary)
			}
			if saves != tc.saves {
				t.Fatalf("save calls=%d, want %d", saves, tc.saves)
			}
		})
	}

	t.Run("save failure surfaces", func(t *testing.T) {
		prepared, err := SetAgentReplyWakeDefault[replyWakeProfile](ctx, json.RawMessage(`"none"`), "immediate",
			func() bool { return true },
			func(context.Context, func(*replyWakeProfile) error) error { return errors.New("db down") },
			func(context.Context) {},
			func(v replyWakeProfile) any { return v.Mode },
			func(v *replyWakeProfile, value string) error { v.Mode = value; return nil })
		if err != nil {
			t.Fatal(err)
		}
		if _, err := prepared.apply(ctx); err == nil || err.Error() != "db down" {
			t.Fatalf("apply err = %v", err)
		}
	})
}
