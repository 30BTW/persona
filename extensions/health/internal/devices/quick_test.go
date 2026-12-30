package devices

import (
	"context"
	"errors"
	"testing"
)

func TestQuickTellBindsGenerationSeparatelyFromStableRecordRef(t *testing.T) {
	env := newTestEnv(t, nil)
	ctx := context.Background()
	generation := "storage-key@1766476800000000"
	caller, err := env.devices.QuickCaller(generation, "watch")
	if err != nil {
		t.Fatal(err)
	}
	if caller.InstallationID() != generation {
		t.Fatalf("quick caller installation = %q, want %q", caller.InstallationID(), generation)
	}
	req := TellRequest{ClientID: "operation-tell-generation-0001", Text: "remember my knee pain"}
	received, err := env.devices.TellInbox().ReceiveQuick(ctx, caller, "watch-a", req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.devices.TellInbox().QuickReceipt(ctx, caller, "watch-a", req.ClientID); err != nil {
		t.Fatalf("receipt: %v", err)
	}

	if _, err := env.devices.QuickCaller("storage-key@1766476800000001", "watch"); !errors.Is(err, ErrSpaceMismatch) {
		t.Fatalf("different quick generation error = %v, want ErrSpaceMismatch", err)
	}
	forged, err := BindCaller("storage-key@1766476800000001", HealthSpaceID, "", SourceWatch)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.devices.TellInbox().ReceiveQuick(ctx, forged, "watch-a", req); !errors.Is(err, ErrSpaceMismatch) {
		t.Fatalf("unbound caller error = %v, want ErrSpaceMismatch", err)
	}
	ordinary := testCaller(t)
	if err := env.devices.checkCaller(ordinary); err != nil {
		t.Fatalf("stable record installation should remain valid for ordinary callers: %v", err)
	}
	if received.Tell.InstallationID != generation {
		t.Fatalf("tell installation = %q, want the authenticated quick generation", received.Tell.InstallationID)
	}
}

func TestQuickTellIsReceivedOnlyAndOwnedByDevice(t *testing.T) {
	env := newTestEnv(t, nil)
	caller := testCaller(t)
	ctx := context.Background()
	req := TellRequest{ClientID: "operation-tell-0001", Text: "remember my knee pain"}

	received, err := env.devices.TellInbox().ReceiveQuick(ctx, caller, "watch-a", req)
	if err != nil {
		t.Fatal(err)
	}
	if received.Tell.State != TellReceived || received.Duplicate {
		t.Fatalf("tell receipt state=%s duplicate=%v", received.Tell.State, received.Duplicate)
	}
	replay, err := env.devices.TellInbox().ReceiveQuick(ctx, caller, "watch-a", req)
	if err != nil || !replay.Duplicate || replay.Tell.ID != received.Tell.ID {
		t.Fatalf("replay=%+v err=%v", replay, err)
	}
	conflicting := req
	conflicting.Text = "different text"
	if _, err := env.devices.TellInbox().ReceiveQuick(ctx, caller, "watch-a", conflicting); !errors.Is(err, ErrConflict) {
		t.Fatalf("different text error=%v, want conflict", err)
	}
	if _, err := env.devices.TellInbox().QuickReceipt(ctx, caller, "watch-b", req.ClientID); !errors.Is(err, ErrUnverifiedCaller) {
		t.Fatalf("other device receipt error=%v", err)
	}
	got, err := env.devices.TellInbox().QuickReceipt(ctx, caller, "watch-a", req.ClientID)
	if err != nil || got.State != TellReceived {
		t.Fatalf("own receipt=%+v err=%v", got, err)
	}
}

func TestReceiveQuickCrossDeviceDoesNotLeakOrProbe(t *testing.T) {
	run := func(t *testing.T, store Store) {
		ctx := context.Background()
		dev, err := New(Options{Store: store, InstallationID: "install-1"})
		if err != nil {
			t.Fatal(err)
		}
		caller, err := dev.QuickCaller("install-1", "watch")
		if err != nil {
			t.Fatal(err)
		}

		secretReq := TellRequest{ClientID: "op-tell-privacy-0001", Text: "took evening dose"}
		received, err := dev.TellInbox().ReceiveQuick(ctx, caller, "watch-a", secretReq)
		if err != nil {
			t.Fatal(err)
		}

		if leaked, err := dev.TellInbox().ReceiveQuick(ctx, caller, "phone-b", secretReq); !errors.Is(err, ErrUnverifiedCaller) {
			t.Fatalf("cross-device exact match = (%+v, %v), want ErrUnverifiedCaller", leaked, err)
		}

		wrongReq := TellRequest{ClientID: secretReq.ClientID, Text: "different guess"}
		if leaked, err := dev.TellInbox().ReceiveQuick(ctx, caller, "phone-b", wrongReq); !errors.Is(err, ErrUnverifiedCaller) {
			t.Fatalf("cross-device mismatch = (%+v, %v), want ErrUnverifiedCaller", leaked, err)
		}

		replay, err := dev.TellInbox().ReceiveQuick(ctx, caller, "watch-a", secretReq)
		if err != nil || !replay.Duplicate || replay.Tell.ID != received.Tell.ID {
			t.Fatalf("same-device replay = (%+v, %v)", replay, err)
		}
	}

	t.Run("memory_store", func(t *testing.T) {
		run(t, NewMemoryStore())
	})
	t.Run("record_store", func(t *testing.T) {
		run(t, newDevicesRecordStore(t))
	})
}

func TestQuickReceiptRejectsEmptyDeviceIDAndNonQuickTells(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	dev, err := New(Options{Store: store, InstallationID: "install-1"})
	if err != nil {
		t.Fatal(err)
	}
	caller, err := BindCaller("install-1", HealthSpaceID, "conv-1", SourceShortcut)
	if err != nil {
		t.Fatal(err)
	}
	req := TellRequest{ClientID: "legacy-shortcut-0001", Text: "non-quick private note"}
	if _, err := dev.TellInbox().ReceiveCompatManager(ctx, req); err != nil {
		t.Fatal(err)
	}

	if got, err := dev.TellInbox().QuickReceipt(ctx, caller, "", req.ClientID); !errors.Is(err, ErrUnverifiedCaller) {
		t.Fatalf("QuickReceipt empty deviceID = (%+v, %v), want ErrUnverifiedCaller", got, err)
	}
	if got, err := dev.TellInbox().QuickReceipt(ctx, caller, "watch-b", req.ClientID); !errors.Is(err, ErrUnverifiedCaller) {
		t.Fatalf("QuickReceipt on non-quick tell = (%+v, %v), want ErrUnverifiedCaller", got, err)
	}
	if got, err := dev.TellInbox().ReceiveQuick(ctx, caller, "watch-b", req); !errors.Is(err, ErrUnverifiedCaller) {
		t.Fatalf("ReceiveQuick on non-quick tell = (%+v, %v), want ErrUnverifiedCaller", got, err)
	}
}

func TestDevicesStrictJSONRejectsLoneSurrogates(t *testing.T) {
	for _, raw := range []string{
		`{"client_id":"client-12345678","text":"pain \uD800 level"}`,
		`{"client_id":"client-12345678","text":"\uDC00"}`,
		`{"client_id":"client-12345678","text":"\uD800\u0041"}`,
		`{"\uD800":"client-12345678","text":"ok"}`,
	} {
		if _, err := ParseTellRequest([]byte(raw)); err == nil {
			t.Fatalf("ParseTellRequest accepted lone surrogate %s", raw)
		}
	}
	if req, err := ParseTellRequest([]byte(`{"client_id":"client-12345678","text":"water \uD83D\uDCA7"}`)); err != nil {
		t.Fatalf("ParseTellRequest rejected valid surrogate pair: %v (req=%+v)", err, req)
	}
}
