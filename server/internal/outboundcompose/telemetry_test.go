package outboundcompose

import (
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/visiblewrite"
)

func TestEnumsAndLengthStratumBoundaries(t *testing.T) {
	// Closed enum JSON round-trip and invalid rejection.
	for _, m := range AllModes() {
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatalf("marshal mode %s: %v", m, err)
		}
		var back Mode
		if err := json.Unmarshal(raw, &back); err != nil || back != m {
			t.Fatalf("unmarshal mode %s: back=%v err=%v", m, back, err)
		}
	}
	var badMode Mode
	if err := json.Unmarshal([]byte(`"advisory"`), &badMode); err == nil {
		t.Fatal("expected unknown Mode to fail unmarshal")
	}

	// LengthStratum boundaries: < 80 short, 80..240 medium, > 240 long.
	if got := ClassifyLengthStratum(strings.Repeat("a", 79)); got != StratumShort {
		t.Fatalf("79 runes = %s, want short", got)
	}
	if got := ClassifyLengthStratum(strings.Repeat("a", 80)); got != StratumMedium {
		t.Fatalf("80 runes = %s, want medium", got)
	}
	if got := ClassifyLengthStratum(strings.Repeat("中", 240)); got != StratumMedium {
		t.Fatalf("240 runes = %s, want medium", got)
	}
	if got := ClassifyLengthStratum(strings.Repeat("中", 241)); got != StratumLong {
		t.Fatalf("241 runes = %s, want long", got)
	}
}

func TestSanitizeModelID(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"gpt-5.4-mini", "gpt-5.4-mini"},
		{"claude-haiku-4-5", "claude-haiku-4-5"},
		{"providers/model:v2", "providers/model:v2"},
		{"https://api.example.com/v1/models", ""},
		{"sk-secret-key-1234", ""},
		{"model?api_key=abc", ""},
		{"model with spaces", ""},
		{"user@internal.host/model", ""},
		{"AIzaSySecretKeyToken", ""},
		{"AKIAIOSFODNN7EXAMPLE", ""},
		{"ghp_secretToken12345", ""},
		{"a/b/c/model", ""},
	}
	for _, tc := range cases {
		if got := SanitizeModelID(tc.in); got != tc.want {
			t.Errorf("SanitizeModelID(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestComposeOutcomeTelemetryZeroPII(t *testing.T) {
	secretDraft := "Hi @alice_secret please inspect SECRET_PROJ_PROSE_991 at https://private.example.org/doc/88412"
	secretSnippet := "INTERNAL_SNIPPET_TOKEN_772 explaining sensitive migration"
	rawActionID := "act_raw_sensitive_identifier_4455"
	rawAccount := "im:secret-tenant-account-8899"

	sink := &recordingSink{}
	comp := NewComposer(
		stubCompleter{
			fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse("Hi ⟦r1⟧ please inspect SECRET_PROJ_PROSE_991 at ⟦r2⟧", "https://leak.example.com/model", 10, 10), nil
			},
		},
		WithTelemetrySink(sink),
		WithClock(func() time.Time { return time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC) }),
	)

	env := visiblewrite.NewEnvelope(
		visiblewrite.NewToolPolicy("message_send", visiblewrite.AudienceHumanExternal),
		secretDraft,
		visiblewrite.WithChannel(visiblewrite.ChannelIM),
		visiblewrite.WithOrigin(visiblewrite.OriginMain),
		visiblewrite.WithPrivacyScope(visiblewrite.PrivacyExternalShared),
		visiblewrite.WithTarget(visiblewrite.NewPayloadTarget(
			visiblewrite.ChannelIM,
			"chat-raw-9988",
			visiblewrite.WithTargetAccountScope(rawAccount),
		)),
		visiblewrite.WithActionID(rawActionID),
		visiblewrite.WithRevision(1),
		visiblewrite.WithMentions([]visiblewrite.MentionRef{
			visiblewrite.NewMentionRef("ou_raw_user_77", "Alice Secret", "@alice_secret"),
		}),
		visiblewrite.WithLinks([]string{"https://private.example.org/doc/88412"}),
	)
	pack := BuildContextPack(
		secretDraft,
		visiblewrite.PrivacyExternalShared,
		rawAccount,
		[]ContextSnippet{
			NewContextSnippet(SourceProjectMemory, secretSnippet, visiblewrite.PrivacyExternalShared, rawAccount, visiblewrite.ProvenanceAgent),
		},
		nil,
		nil,
	)

	res := comp.Compose(context.Background(), env, pack, WithComposeMode(ModeShadow))
	if len(sink.outcomes) != 1 {
		t.Fatalf("expected 1 telemetry outcome, got %d", len(sink.outcomes))
	}
	out := res.Outcome()
	rawJSON, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal outcome: %v", err)
	}
	logLine := out.FormatLogFields()

	for _, payload := range []string{string(rawJSON), logLine} {
		for _, forbidden := range []string{
			"SECRET_PROJ_PROSE_991",
			"INTERNAL_SNIPPET_TOKEN_772",
			"alice_secret",
			"Alice Secret",
			"private.example.org",
			"leak.example.com",
			rawActionID,
			rawAccount,
			"chat-raw-9988",
			"ou_raw_user_77",
			"https://",
			"@alice",
		} {
			if strings.Contains(payload, forbidden) {
				t.Errorf("telemetry leaked %q in %s", forbidden, payload)
			}
		}
	}
	if len(out.ActionHash()) != 16 || len(out.AccountScopeHash()) != 16 || len(out.TargetScopeHash()) != 16 {
		t.Fatalf("expected 16-hex anonymous hashes, got action=%q acct=%q scope=%q",
			out.ActionHash(), out.AccountScopeHash(), out.TargetScopeHash())
	}

	// WithEventID accepts canonical opaque tokens and drops non-opaque / raw strings.
	const validEventID = "obe_0123456789abcdef0123456789abcdef"
	withID := comp.Compose(context.Background(), env, pack, WithComposeMode(ModeShadow), WithEventID("OBE_INVALID"))
	if withID.Outcome().EventID() != "" {
		t.Fatalf("invalid event_id leaked into ComposeOutcome: %q", withID.Outcome().EventID())
	}
	withValid := comp.Compose(context.Background(), env, pack, WithComposeMode(ModeShadow), WithEventID("obe_0123456789ABCDEF0123456789ABCDEF"))
	if withValid.Outcome().EventID() != validEventID {
		t.Fatalf("event_id = %q, want %q", withValid.Outcome().EventID(), validEventID)
	}
	if b, err := json.Marshal(withValid.Outcome()); err != nil || !strings.Contains(string(b), `"event_id":"`+validEventID+`"`) {
		t.Fatalf("marshaled ComposeOutcome missing event_id: %s err=%v", string(b), err)
	}
	if !strings.Contains(withValid.Outcome().FormatLogFields(), "event_id="+validEventID) {
		t.Fatalf("FormatLogFields missing event_id: %s", withValid.Outcome().FormatLogFields())
	}
}

func TestComposerDedupDoesNotLeakEventID(t *testing.T) {
	const (
		eid1 = "obe_11111111111111111111111111111111"
		eid2 = "obe_22222222222222222222222222222222"
	)
	draft := "Please review the rollout checklist tomorrow."
	makeEnv := func(actionID string) visiblewrite.Envelope {
		return visiblewrite.NewEnvelope(
			visiblewrite.NewToolPolicy("message_send", visiblewrite.AudienceHumanExternal),
			draft,
			visiblewrite.WithChannel(visiblewrite.ChannelIM),
			visiblewrite.WithOrigin(visiblewrite.OriginMain),
			visiblewrite.WithPrivacyScope(visiblewrite.PrivacyInternalWorkspace),
			visiblewrite.WithTarget(visiblewrite.NewPayloadTarget(visiblewrite.ChannelIM, "chat-1", visiblewrite.WithTargetAccountScope("acct-1"))),
			visiblewrite.WithActionID(actionID),
			visiblewrite.WithRevision(1),
		)
	}
	pack := BuildContextPack(draft, visiblewrite.PrivacyInternalWorkspace, "acct-1", nil, nil, nil)

	t.Run("cache hit clears or replaces event_id", func(t *testing.T) {
		c := NewComposer(stubCompleter{
			fn: func(context.Context, CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse("Please review the rollout checklist tomorrow morning.", "m1", 10, 10), nil
			},
		})
		env := makeEnv("act-dedup-cache")
		first := c.Compose(context.Background(), env, pack, WithComposeMode(ModeEnforce), WithEventID(eid1))
		if first.Outcome().EventID() != eid1 {
			t.Fatalf("first event_id = %q, want %q", first.Outcome().EventID(), eid1)
		}
		emptyHit := c.Compose(context.Background(), env, pack, WithComposeMode(ModeEnforce))
		if emptyHit.Outcome().Kind() != OutcomeDeduplicated || emptyHit.Outcome().EventID() != "" {
			t.Fatalf("empty cache hit = kind=%s event_id=%q, want deduplicated and empty", emptyHit.Outcome().Kind(), emptyHit.Outcome().EventID())
		}
		secondHit := c.Compose(context.Background(), env, pack, WithComposeMode(ModeEnforce), WithEventID(eid2))
		if secondHit.Outcome().Kind() != OutcomeDeduplicated || secondHit.Outcome().EventID() != eid2 {
			t.Fatalf("second cache hit = kind=%s event_id=%q, want deduplicated and %q", secondHit.Outcome().Kind(), secondHit.Outcome().EventID(), eid2)
		}
		invalidHit := c.Compose(context.Background(), env, pack, WithComposeMode(ModeEnforce), WithEventID("not-opaque"))
		if invalidHit.Outcome().Kind() != OutcomeDeduplicated || invalidHit.Outcome().EventID() != "" {
			t.Fatalf("invalid cache hit = kind=%s event_id=%q, want deduplicated and empty", invalidHit.Outcome().Kind(), invalidHit.Outcome().EventID())
		}
	})

	t.Run("in-flight waiter clears or replaces event_id", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		c := NewComposer(stubCompleter{
			fn: func(context.Context, CompletionRequest) (CompletionResponse, error) {
				close(started)
				<-release
				return NewCompletionResponse("Please review the rollout checklist tomorrow morning.", "m1", 10, 10), nil
			},
		})
		env := makeEnv("act-dedup-inflight")
		var leaderRes, emptyWaitRes, otherWaitRes ComposeResult
		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			leaderRes = c.Compose(context.Background(), env, pack, WithComposeMode(ModeEnforce), WithEventID(eid1))
		}()
		<-started
		go func() {
			defer wg.Done()
			emptyWaitRes = c.Compose(context.Background(), env, pack, WithComposeMode(ModeEnforce))
		}()
		go func() {
			defer wg.Done()
			otherWaitRes = c.Compose(context.Background(), env, pack, WithComposeMode(ModeEnforce), WithEventID(eid2))
		}()
		wantKey := DedupKey("acct-1", visiblewrite.PrivacyInternalWorkspace, "act-dedup-inflight", 1, PolicyVersionV1, "", ModeEnforce, env.Policy().Format(), visiblewrite.RegisterEngineer, visiblewrite.PrepareEnvelope(env).DraftPayloadHash())
		for {
			c.dedupMu.Lock()
			call := c.inFlight[wantKey]
			ready := call != nil && call.waiters >= 2
			c.dedupMu.Unlock()
			if ready {
				break
			}
			runtime.Gosched()
		}
		close(release)
		wg.Wait()

		if leaderRes.Outcome().EventID() != eid1 {
			t.Fatalf("leader event_id = %q, want %q", leaderRes.Outcome().EventID(), eid1)
		}
		if emptyWaitRes.Outcome().Kind() != OutcomeDeduplicated || emptyWaitRes.Outcome().EventID() != "" {
			t.Fatalf("empty waiter = kind=%s event_id=%q, want deduplicated and empty", emptyWaitRes.Outcome().Kind(), emptyWaitRes.Outcome().EventID())
		}
		if otherWaitRes.Outcome().Kind() != OutcomeDeduplicated || otherWaitRes.Outcome().EventID() != eid2 {
			t.Fatalf("other waiter = kind=%s event_id=%q, want deduplicated and %q", otherWaitRes.Outcome().Kind(), otherWaitRes.Outcome().EventID(), eid2)
		}
	})
}
