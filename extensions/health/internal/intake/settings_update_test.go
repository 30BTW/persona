package intake

import (
	"errors"
	"testing"
	"time"
)

func TestUpdateSettingsWakesOnlyAfterChangingSettings(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	env := newTestEnv(t, now, time.UTC)
	ctx := t.Context()
	update := func(settings *Settings) error {
		settings.Water.Remind = true
		settings.Water.Interval = 5
		return nil
	}
	if changed, err := env.intake.UpdateSettings(ctx, update); err != nil || !changed {
		t.Fatalf("patch changed=%v, err=%v", changed, err)
	}
	select {
	case <-env.intake.wake:
	default:
		t.Fatal("saving changed settings did not wake the scheduler")
	}
	if changed, err := env.intake.UpdateSettings(ctx, update); err != nil || changed {
		t.Fatalf("repeated patch changed=%v, err=%v", changed, err)
	}
	if changed, err := env.intake.UpdateSettings(ctx, func(settings *Settings) error {
		settings.Water.Start = settings.Water.End
		return nil
	}); !errors.Is(err, ErrInvalidSettings) || changed {
		t.Fatalf("invalid patch changed=%v, err=%v", changed, err)
	}
	select {
	case <-env.intake.wake:
		t.Fatal("unchanged or invalid settings woke the scheduler")
	default:
	}
	settings, err := env.intake.Settings(ctx)
	want := DefaultSettings()
	want.Water.Remind = true
	want.Water.Interval = 5
	if err != nil || settings != want {
		t.Fatalf("stored settings: %+v, %v", settings, err)
	}
}

func TestRecordStoreDisablingReminderClearsPendingOnSave(t *testing.T) {
	store, hub := newRecordTestHubBackend(t)
	ctx := t.Context()
	settings := DefaultSettings()
	settings.Water.Remind = true
	if err := store.SaveSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	hub.putRawRecord(recordCollectionState, recordStateReminder, []byte(`{`))
	next := settings
	next.Water.Remind = false
	if err := store.SaveSettings(ctx, next); err == nil {
		t.Fatal("saved settings with an unreadable pending reminder")
	}
	if current, err := store.LoadSettings(ctx); err != nil || current != settings {
		t.Fatalf("failed save changed settings: %+v, %v", current, err)
	}
	hub.putRawRecord(recordCollectionState, recordStateReminder, []byte(`{"pending":{"OccurrenceID":"due"},"reason":"held"}`))
	if err := store.SaveSettings(ctx, next); err != nil {
		t.Fatal(err)
	}
	if current, err := store.LoadSettings(ctx); err != nil || current != next {
		t.Fatalf("saved settings: %+v, %v", current, err)
	}
	if reminder, err := store.LoadReminder(ctx); err != nil || reminder.Pending != nil || reminder.Reason != ReasonHeld {
		t.Fatalf("saved reminder: %+v, %v", reminder, err)
	}
}
