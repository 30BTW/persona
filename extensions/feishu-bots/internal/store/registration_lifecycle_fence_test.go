package store

import (
	"errors"
	"testing"
	"time"
)

func TestRegistrationLateApplyRejectedAfterBotDeletedAndRecreated(t *testing.T) {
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
	if _, err := st.UpsertBot(BotConfig{ID: "fence-bot", Name: "Original"}); err != nil {
		t.Fatal(err)
	}
	emptyBase := ""
	saved, err := st.SaveRegistration(PendingRegistration{
		BotID:       "fence-bot",
		Region:      "feishu",
		Status:      RegStatusPending,
		AppID:       "cli_late_registration",
		AppSecret:   "sec_late_registration",
		OwnerOpenID: "ou_late_owner",
		BaseAppID:   &emptyBase,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DeleteBot("fence-bot"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertBot(BotConfig{ID: "fence-bot", Name: "Recreated"}); err != nil {
		t.Fatal(err)
	}

	_, err = st.ApplyRegistrationCredentials(
		saved.BotID,
		saved.BaseAppID,
		saved.AppID,
		saved.AppSecret,
		saved.OwnerOpenID,
		saved.Region,
		saved.EnableMeeting,
	)
	if !errors.Is(err, ErrRegistrationStale) {
		t.Fatalf("expected stale registration apply to be rejected, got %v", err)
	}
	got, exists := st.GetBot("fence-bot")
	if !exists {
		t.Fatal("recreated bot missing")
	}
	if got.AppID != "" || got.AppSecret != "" {
		t.Fatalf("late registration credentials applied to recreated bot: app_id=%q secret=%q", got.AppID, got.AppSecret)
	}
}

func TestRegistrationEmptyLifecycleIDRejectedAgainstCurrentLifecycle(t *testing.T) {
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
	if _, err := st.UpsertBot(BotConfig{ID: "lifecycle-fence-bot", Name: "Lifecycle Bot"}); err != nil {
		t.Fatal(err)
	}
	createdAt := time.Unix(1_700_000_100, 0).UTC()
	emptyBase := ""
	legacy, err := st.SaveRegistration(PendingRegistration{
		BotID:       "lifecycle-fence-bot",
		Region:      "feishu",
		Status:      RegStatusPending,
		AppID:       "cli_legacy",
		AppSecret:   "sec_legacy",
		OwnerOpenID: "ou_legacy",
		BaseAppID:   &emptyBase,
		CreatedAt:   createdAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	legacy.LastError = "legacy update"
	if _, err := st.SaveRegistrationIfCurrent(legacy); err != nil {
		t.Fatalf("legacy empty lifecycle update failed: %v", err)
	}

	current, err := st.SaveRegistration(PendingRegistration{
		BotID:       "lifecycle-fence-bot",
		Region:      "feishu",
		Status:      RegStatusPending,
		AppID:       "cli_current",
		AppSecret:   "sec_current",
		OwnerOpenID: "ou_current",
		BaseAppID:   &emptyBase,
		LifecycleID: "rg_current",
		CreatedAt:   createdAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	legacy.LastError = "stale legacy overwrite"
	if _, err := st.SaveRegistrationIfCurrent(legacy); !errors.Is(err, ErrRegistrationStale) {
		t.Fatalf("empty lifecycle stale save = %v, want ErrRegistrationStale", err)
	}
	if _, err := st.ApplyRegistrationCredentialsFor(legacy, legacy.Region); !errors.Is(err, ErrRegistrationStale) {
		t.Fatalf("empty lifecycle stale apply = %v, want ErrRegistrationStale", err)
	}
	got, ok := st.GetRegistration("lifecycle-fence-bot")
	if !ok || got.LifecycleID != current.LifecycleID || got.AppID != current.AppID {
		t.Fatalf("stale legacy registration overwrote current lifecycle: %+v", got)
	}
}

func TestRegistrationConditionalSavesFenceDeletionAndReplacement(t *testing.T) {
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
	bot, err := st.UpsertBot(BotConfig{ID: "fence-save-bot", Name: "Original"})
	if err != nil {
		t.Fatal(err)
	}
	saved, err := st.SaveRegistration(PendingRegistration{
		BotID:     "fence-save-bot",
		Region:    "feishu",
		Status:    RegStatusPending,
		AppID:     "cli_first",
		AppSecret: "sec_first",
		CreatedAt: time.Now().UTC(),
		BaseAppID: nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveRegistrationForBot(PendingRegistration{
		BotID:  "fence-save-bot",
		Status: RegStatusPending,
	}, bot.UpdatedAt.Add(-time.Nanosecond)); !errors.Is(err, ErrRegistrationStale) {
		t.Fatalf("expected changed bot snapshot to reject registration save, got %v", err)
	}

	saved.LastError = "transient"
	if _, err := st.SaveRegistrationIfCurrent(saved); err != nil {
		t.Fatalf("current registration save failed: %v", err)
	}

	replacement := saved
	replacement.CreatedAt = saved.CreatedAt.Add(time.Second)
	if _, err := st.SaveRegistration(replacement); err != nil {
		t.Fatal(err)
	}
	saved.LastError = "stale poll"
	if _, err := st.SaveRegistrationIfCurrent(saved); !errors.Is(err, ErrRegistrationStale) {
		t.Fatalf("expected replaced registration to reject stale save, got %v", err)
	}

	if _, err := st.DeleteBot("fence-save-bot"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveRegistrationIfCurrent(replacement); !errors.Is(err, ErrRegistrationStale) {
		t.Fatalf("expected deleted registration to reject stale save, got %v", err)
	}
	if _, exists := st.GetRegistration("fence-save-bot"); exists {
		t.Fatal("stale conditional save resurrected deleted registration")
	}
}
