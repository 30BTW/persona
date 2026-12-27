package imessage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/imessage/reader"
)

func listCall(t *testing.T, state string) func(context.Context, string, any, any) error {
	t.Helper()
	return func(_ context.Context, method string, _ any, out any) error {
		if method != "connector.list" {
			t.Fatalf("unexpected method %q", method)
		}
		raw, err := json.Marshal(map[string]any{
			"connectors": []map[string]any{{"id": ID, "status": state}},
		})
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, out)
	}
}

func TestCheckCanceledContextDoesNotPoisonHealthyStatus(t *testing.T) {
	c := NewRemote("mac-1", "Mac", func(ctx context.Context, method string, _ any, out any) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return listCall(t, string(reader.StateOK))(ctx, method, nil, out)
	})
	c.Check(context.Background())
	if got := c.Status(context.Background()).State; got != wire.ConnectorStateOk {
		t.Fatalf("initial state = %q, want ok", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.Check(ctx)
	if got := c.Status(context.Background()).State; got != wire.ConnectorStateOk {
		t.Fatalf("canceled check overwrote healthy status with %q", got)
	}
}

func TestStaleCheckResultDoesNotOverwriteNewerStatus(t *testing.T) {
	var calls atomic.Int32
	enteredFirst := make(chan struct{})
	releaseFirst := make(chan struct{})
	var once sync.Once

	c := NewRemote("mac-1", "Mac", func(ctx context.Context, method string, _ any, out any) error {
		if method != "connector.list" {
			t.Fatalf("unexpected method %q", method)
		}
		if calls.Add(1) == 1 {
			once.Do(func() { close(enteredFirst) })
			select {
			case <-releaseFirst:
			case <-ctx.Done():
				return ctx.Err()
			}
			return &ext.Error{Code: "offline", Message: "offline"}
		}
		raw, _ := json.Marshal(map[string]any{
			"connectors": []map[string]any{{"id": ID, "status": "ok"}},
		})
		return json.Unmarshal(raw, out)
	})

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		c.Check(context.Background())
	}()
	<-enteredFirst

	// A newer check completes successfully while the first is still in flight.
	c.Check(context.Background())
	if got := c.Status(context.Background()).State; got != wire.ConnectorStateOk {
		t.Fatalf("newer check status = %q, want ok", got)
	}

	close(releaseFirst)
	wg.Wait()
	if got := c.Status(context.Background()).State; got != wire.ConnectorStateOk {
		t.Fatalf("stale failed check overwrote newer ok status with %q", got)
	}
}

func TestCheckKeepsStatusOnCodedNotHanded(t *testing.T) {
	t.Run("ext error code", func(t *testing.T) {
		var calls atomic.Int32
		c := NewRemote("mac-1", "Mac", func(ctx context.Context, method string, _ any, out any) error {
			if calls.Add(1) == 1 {
				return listCall(t, string(reader.StateOK))(ctx, method, nil, out)
			}
			return &ext.Error{Code: "not_handed", Message: "sharing off"}
		})
		c.Check(context.Background())
		if got := c.Status(context.Background()).State; got != wire.ConnectorStateOk {
			t.Fatalf("initial state = %q, want ok", got)
		}
		c.Check(context.Background())
		if got := c.Status(context.Background()).State; got != wire.ConnectorStateOk {
			t.Fatalf("coded not_handed overwrote healthy status with %q", got)
		}
	})

	t.Run("wrapped ext error code", func(t *testing.T) {
		var calls atomic.Int32
		c := NewRemote("mac-1", "Mac", func(ctx context.Context, method string, _ any, out any) error {
			if calls.Add(1) == 1 {
				return listCall(t, string(reader.StateOK))(ctx, method, nil, out)
			}
			return fmt.Errorf("hub call: %w", &ext.Error{Code: "not_handed", Message: "sharing off"})
		})
		c.Check(context.Background())
		c.Check(context.Background())
		if got := c.Status(context.Background()).State; got != wire.ConnectorStateOk {
			t.Fatalf("wrapped coded not_handed overwrote healthy status with %q", got)
		}
	})

	t.Run("sentinel still early exits", func(t *testing.T) {
		var calls atomic.Int32
		c := NewRemote("mac-1", "Mac", func(ctx context.Context, method string, _ any, out any) error {
			if calls.Add(1) == 1 {
				return listCall(t, string(reader.StateOK))(ctx, method, nil, out)
			}
			return ErrNotHanded
		})
		c.Check(context.Background())
		c.Check(context.Background())
		if got := c.Status(context.Background()).State; got != wire.ConnectorStateOk {
			t.Fatalf("sentinel not_handed overwrote healthy status with %q", got)
		}
	})
}

func TestCheckRejectsInvalidReaderState(t *testing.T) {
	c := NewRemote("mac-1", "Mac", listCall(t, "unrecognized-state"))
	c.Check(context.Background())
	if got := c.Status(context.Background()).State; got == "unrecognized-state" {
		t.Fatalf("invalid reader state stored verbatim: %q", got)
	}
	if got := c.Status(context.Background()).State; got != wire.ConnectorStateError {
		t.Fatalf("state = %q, want error", got)
	}
}

func TestCollectNeverReturnsNilSlice(t *testing.T) {
	c := NewRemote("mac-1", "Mac", listCall(t, "ok"))
	things, err := c.Collect(context.Background())
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if things == nil {
		t.Fatal("Collect returned nil; host wire result must use []")
	}
}

func TestNotHandedRevokesGenerationAndClearsMemory(t *testing.T) {
	c := NewRemote("mac-1", "Mac", func(context.Context, string, any, any) error {
		return &ext.Error{Code: "not_handed", Message: "sharing off"}
	})
	c.things = []wire.ConnectorInboxThing{{Thread: "imessage-000000000001"}}
	before := c.revocations.Load()

	err := c.readForPersona(context.Background(), "connector.changes", map[string]any{}, &reader.ChangesPage{})
	if !errors.Is(err, ErrNotHanded) {
		t.Fatalf("err = %v, want ErrNotHanded", err)
	}
	if got := c.revocations.Load(); got != before+1 {
		t.Fatalf("revocation generation = %d, want %d", got, before+1)
	}
	if len(c.things) != 0 {
		t.Fatalf("inbox memory not cleared on not_handed: %+v", c.things)
	}
}

func TestStaleNotHandedDoesNotClearMemoryAfterResume(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	c := NewRemote("mac-1", "Mac", func(ctx context.Context, _ string, _ any, _ any) error {
		once.Do(func() { close(entered) })
		select {
		case <-release:
		case <-ctx.Done():
			return ctx.Err()
		}
		return &ext.Error{Code: "not_handed", Message: "sharing off"}
	})

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = c.readForPersona(context.Background(), "connector.changes", map[string]any{}, &reader.ChangesPage{})
	}()
	<-entered

	// Sharing toggles off and back on while the read is in flight; the host may have repopulated data.
	c.SetAI(false)
	c.SetAI(true)
	c.things = []wire.ConnectorInboxThing{{Thread: "imessage-000000000002"}}

	close(release)
	wg.Wait()
	if len(c.things) != 1 || c.things[0].Thread != "imessage-000000000002" {
		t.Fatalf("stale not_handed cleared post-resume memory: %+v", c.things)
	}
}

func TestSafeSMSOpenURL(t *testing.T) {
	c := NewRemote("mac-1", "Mac", listCall(t, "ok"))
	normal := reader.Chat{Group: false, Members: []reader.Person{{Handle: "+15550100100"}}}
	if got := c.thing(context.Background(), normal).OpenURL; got != "sms:+15550100100" {
		t.Fatalf("normal handle url = %q", got)
	}
	for _, bad := range []string{
		"", "+1555?evil", "1555#fragment", "1555&body=x", "a/b", "a\\b",
		"1555;rm", "has space", "line\nbreak", "x‮y", "‪888",
	} {
		chat := reader.Chat{Group: false, Members: []reader.Person{{Handle: bad}}}
		if got := c.thing(context.Background(), chat).OpenURL; got != "" {
			t.Fatalf("unsafe handle %q produced url %q", bad, got)
		}
	}
}
