package store

import (
	"fmt"
	"testing"
	"time"
)

func TestUpsertBotWhitespaceIDPreservesSecretsAndRules(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kr, err := NewKeyRing("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKeyRing(kr); err != nil {
		t.Fatal(err)
	}

	exp := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	_, err = st.UpsertBot(BotConfig{
		ID:        "ops-bot",
		Name:      "Ops Bot",
		AppID:     "cli_ops",
		AppSecret: "sec_must_survive",
		Rules: []TriggerRule{
			{ID: "r1", ChatID: "*", Mode: ModeTriage, Enabled: true},
		},
		Meeting: MeetingConfig{
			CalendarUserToken:      "u_must_survive",
			CalendarRefreshToken:   "rt_must_survive",
			CalendarTokenExpiresAt: exp,
		},
	})
	if err != nil {
		t.Fatalf("initial UpsertBot failed: %v", err)
	}

	// Updating with surrounding whitespace in ID must NOT wipe secrets or rules.
	updated, err := st.UpsertBot(BotConfig{
		ID:   "  ops-bot  ",
		Name: "Ops Bot Renamed",
	})
	if err != nil {
		t.Fatalf("whitespace UpsertBot failed: %v", err)
	}
	if updated.AppSecret != "sec_must_survive" {
		t.Fatalf("AppSecret wiped on whitespace ID upsert: got %q", updated.AppSecret)
	}
	if updated.Meeting.CalendarUserToken != "u_must_survive" || updated.Meeting.CalendarRefreshToken != "rt_must_survive" {
		t.Fatalf("Calendar tokens wiped on whitespace ID upsert: %+v", updated.Meeting)
	}
	if len(updated.Rules) != 1 || updated.Rules[0].ID != "r1" {
		t.Fatalf("Rules wiped on whitespace ID upsert: %+v", updated.Rules)
	}

	// Returned slices must be defensive clones (mutating them must not corrupt stored state).
	fetched, ok := st.GetBot("  ops-bot  ")
	if !ok {
		t.Fatal("expected GetBot with trimmed whitespace to find ops-bot")
	}
	fetched.Rules[0].ID = "mutated"
	reFetched, _ := st.GetBot("ops-bot")
	if reFetched.Rules[0].ID != "r1" {
		t.Fatalf("mutating caller slice corrupted store: %+v", reFetched.Rules)
	}
}

func TestClaimConfirmAndPermitBotIsolationAndDeleteCleanup(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertBot(BotConfig{ID: "bot-a", Name: "Bot A"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertBot(BotConfig{ID: "bot-b", Name: "Bot B"}); err != nil {
		t.Fatal(err)
	}

	cfA, err := st.SaveConfirm(PendingConfirm{BotID: "bot-a", ChatID: "oc_1", Draft: "draft-a"})
	if err != nil {
		t.Fatal(err)
	}
	pmA, err := st.SavePendingPermit(PendingPermit{BotID: "bot-a", ChatID: "oc_1", SenderOpenID: "ou_u1", Text: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddShadowBrief(ShadowBrief{BotID: "bot-a", ChatID: "oc_1", SourceMessageID: "om_1", Analysis: "brief-a"}); err != nil {
		t.Fatal(err)
	}
	if err := st.AddShadowBrief(ShadowBrief{BotID: "bot-b", ChatID: "oc_1", SourceMessageID: "om_2", Analysis: "brief-b"}); err != nil {
		t.Fatal(err)
	}

	// Cross-bot claim must fail without mutating state.
	if _, ok, err := st.ClaimConfirmForBot("bot-b", cfA.ID, "sent"); err != nil || ok {
		t.Fatalf("expected bot-b ClaimConfirmForBot to fail, got ok=%v err=%v", ok, err)
	}
	if _, ok, err := st.ClaimPendingPermitForBot("bot-b", pmA.ID, "allowed"); err != nil || ok {
		t.Fatalf("expected bot-b ClaimPendingPermitForBot to fail, got ok=%v err=%v", ok, err)
	}

	// Owning bot can still claim cleanly.
	if claimed, ok, err := st.ClaimConfirmForBot("bot-a", cfA.ID, "sent"); err != nil || !ok || claimed.ID != cfA.ID {
		t.Fatalf("expected bot-a ClaimConfirmForBot to succeed, got (%+v, %v, %v)", claimed, ok, err)
	}

	// DeleteBot removes bot-a's confirms, permits, and shadow briefs while preserving bot-b's.
	cfA2, _ := st.SaveConfirm(PendingConfirm{BotID: "bot-a", ChatID: "oc_1", Draft: "draft-a2"})
	if deleted, err := st.DeleteBot("bot-a"); err != nil || !deleted {
		t.Fatalf("DeleteBot failed: deleted=%v err=%v", deleted, err)
	}
	if _, ok, _ := st.ClaimConfirm(cfA2.ID, "sent"); ok {
		t.Fatal("expected deleted bot's pending confirm to be removed")
	}
	if _, ok, _ := st.ClaimPendingPermit(pmA.ID, "allowed"); ok {
		t.Fatal("expected deleted bot's pending permit to be removed")
	}
	if got := st.RecallShadowBriefs("bot-a", "oc_1", "", "om_1", "", time.Now()); len(got) != 0 {
		t.Fatalf("expected deleted bot's shadow briefs to be removed, got %+v", got)
	}
	if got := st.RecallShadowBriefs("bot-b", "oc_1", "", "om_2", "", time.Now()); len(got) != 1 {
		t.Fatalf("expected bot-b shadow brief to survive bot-a deletion, got %+v", got)
	}

	// Confirm and permit maps stay strictly bounded at maxPendingCardEntries.
	for i := 0; i < maxPendingCardEntries+25; i++ {
		if _, err := st.SaveConfirm(PendingConfirm{ID: fmt.Sprintf("cf_%04d", i), BotID: "bot-b", ChatID: "oc_1", Draft: "d"}); err != nil {
			t.Fatal(err)
		}
	}
	st.mu.RLock()
	confirmCount := len(st.data.PendingConfirms)
	st.mu.RUnlock()
	if confirmCount > maxPendingCardEntries {
		t.Fatalf("PendingConfirms grew to %d (> %d)", confirmCount, maxPendingCardEntries)
	}
}

func TestTriggerRuleRejectsOutOfRangeCooldown(t *testing.T) {
	for _, cd := range []int{-1, 86401} {
		r := TriggerRule{ID: "r1", ChatID: "*", Mode: ModeTriage, CooldownSec: cd}
		if err := r.Validate(); err == nil {
			t.Fatalf("expected validation error for CooldownSec=%d", cd)
		}
	}
}
