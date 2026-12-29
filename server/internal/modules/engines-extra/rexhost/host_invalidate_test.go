package rexhost

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/extensions/engines-extra/rexcli"
	"github.com/nwverse/persona/server/internal/host"
	"pgregory.net/rapid"
)

func TestRexHostCloseAndRenameInvalidateCachedViewAndRemembered(t *testing.T) {
	ctx := context.Background()

	t.Run("Close invalidates cached view immediately", func(t *testing.T) {
		f := sampleRex()
		h := New(f.client())
		if _, err := h.Snapshot(ctx); err != nil {
			t.Fatal(err)
		}

		f.mu.Lock()
		f.views["session:s1"] = `{"revision":2,"session_id":"session:s1","label":"workspace-1","active_window_id":"window:w1","windows":[
			{"window_id":"window:w1","label":"Window 1","focused_block_id":"block:b2","layers":[
				{"layer_id":"layer:l1","kind":"tiled","blocks":[
					{"block_id":"block:b2","label":"shell","creator_name":"com.superlogical.terminal","flavor":"com.superlogical.terminal.shell"}
				]}
			]}
		]}`
		f.mu.Unlock()

		if err := h.Close(ctx, host.PaneRef{Kind: host.Rex, ID: "block:b1"}, "session:s1", "window:w1"); err != nil {
			t.Fatal(err)
		}
		agents, err := h.Agents(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range agents {
			if a.PaneID == "rex:block:b1" {
				t.Fatalf("Agents right after Close returned closed pane %+v", a)
			}
		}
	})

	t.Run("CloseSlot invalidates cached view immediately", func(t *testing.T) {
		f := sampleRex()
		h := New(f.client())
		if _, err := h.Snapshot(ctx); err != nil {
			t.Fatal(err)
		}

		f.mu.Lock()
		f.views["session:s1"] = `{"revision":2,"session_id":"session:s1","label":"workspace-1","active_window_id":"window:w2","windows":[
			{"window_id":"window:w2","label":"Window 2","focused_block_id":"block:b3","layers":[
				{"layer_id":"layer:l2","kind":"tiled","blocks":[
					{"block_id":"block:b3","label":"codex","creator_name":"com.superlogical.terminal","flavor":"com.superlogical.terminal.shell"}
				]}
			]}
		]}`
		f.mu.Unlock()

		if err := h.CloseSlot(ctx, "window:w1"); err != nil {
			t.Fatal(err)
		}
		agents, err := h.Agents(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range agents {
			if a.PaneID == "rex:block:b1" {
				t.Fatalf("Agents right after CloseSlot returned pane from closed window: %+v", a)
			}
		}
	})

	t.Run("Close drops remembered mappings for block and destroyed empty session", func(t *testing.T) {
		f := sampleRex()
		h := New(f.client())
		h.remember("session:empty", "window:last", "block:last")
		f.mu.Lock()
		f.views["session:empty"] = `{"revision":2,"session_id":"session:empty","label":"empty","windows":[]}`
		f.mu.Unlock()

		if err := h.Close(ctx, host.PaneRef{Kind: host.Rex, ID: "block:last"}, "session:empty", "window:last"); err != nil {
			t.Fatal(err)
		}
		h.mu.Lock()
		_, hasBlock := h.remembered["block:last"]
		_, hasWin := h.remembered["window:last"]
		h.mu.Unlock()
		if hasBlock || hasWin {
			t.Fatalf("Close left stale remembered entries after destroying session: block=%v window=%v", hasBlock, hasWin)
		}
	})

	t.Run("inflight look started before Close does not cache stale pre-close view", func(t *testing.T) {
		f := sampleRex()
		inLook := make(chan struct{})
		releaseLook := make(chan struct{})
		var gated atomic.Bool
		client := rexcli.NewWith(func() string { return "rex" }, func(ctx context.Context, bin string, stdin []byte, args ...string) ([]byte, error) {
			if slices.Contains(args, "session.view") && gated.CompareAndSwap(false, true) {
				close(inLook)
				<-releaseLook
			}
			return f.run(ctx, bin, stdin, args...)
		})
		h := New(client)

		snapDone := make(chan error, 1)
		go func() {
			_, err := h.Snapshot(ctx)
			snapDone <- err
		}()
		<-inLook

		if err := h.Close(ctx, host.PaneRef{Kind: host.Rex, ID: "block:b1"}, "session:s1", "window:w1"); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		f.views["session:s1"] = `{"revision":2,"session_id":"session:s1","label":"workspace-1","active_window_id":"window:w1","windows":[
			{"window_id":"window:w1","label":"Window 1","focused_block_id":"block:b2","layers":[
				{"layer_id":"layer:l1","kind":"tiled","blocks":[
					{"block_id":"block:b2","label":"shell","creator_name":"com.superlogical.terminal","flavor":"com.superlogical.terminal.shell"}
				]}
			]}
		]}`
		f.mu.Unlock()

		close(releaseLook)
		if err := <-snapDone; err != nil {
			t.Fatal(err)
		}

		agents, err := h.Agents(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range agents {
			if a.PaneID == "rex:block:b1" {
				t.Fatalf("stale inflight look poisoned cache with closed pane %+v", a)
			}
		}
	})

	t.Run("RenameSpace and RenameSlot invalidate cached view", func(t *testing.T) {
		f := sampleRex()
		h := New(f.client())
		if _, err := h.Snapshot(ctx); err != nil {
			t.Fatal(err)
		}
		if err := h.RenameSpace(ctx, "session:s1", "renamed"); err != nil {
			t.Fatal(err)
		}
		h.mu.Lock()
		viewAt := h.viewAt
		h.mu.Unlock()
		if !viewAt.IsZero() {
			t.Fatalf("RenameSpace left cached viewAt non-zero: %v", viewAt)
		}

		if _, err := h.Snapshot(ctx); err != nil {
			t.Fatal(err)
		}
		if err := h.RenameSlot(ctx, "window:w1", "tab-renamed"); err != nil {
			t.Fatal(err)
		}
		h.mu.Lock()
		viewAt = h.viewAt
		h.mu.Unlock()
		if !viewAt.IsZero() {
			t.Fatalf("RenameSlot left cached viewAt non-zero: %v", viewAt)
		}
	})
}

func TestRapidRexHostRememberInvalidateInvariant(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		h := New(nil)
		model := map[string]string{}
		steps := rapid.IntRange(1, 25).Draw(rt, "steps")
		prevGen := h.gen
		for range steps {
			sid := rapid.SampledFrom([]string{"s1", "s2", "s3"}).Draw(rt, "sid")
			wid := rapid.SampledFrom([]string{"w1", "w2", "w3"}).Draw(rt, "wid")
			bid := rapid.SampledFrom([]string{"b1", "b2", "b3"}).Draw(rt, "bid")
			if rapid.Bool().Draw(rt, "remember") {
				h.remember(sid, wid, bid)
				model[wid] = sid
				model[bid] = sid
			} else {
				destroy := rapid.SampledFrom([]string{"", sid}).Draw(rt, "destroy")
				h.invalidate(destroy, bid)
				delete(model, bid)
				if destroy != "" {
					for k, v := range model {
						if v == destroy {
							delete(model, k)
						}
					}
				}
			}
			if h.gen <= prevGen {
				rt.Fatalf("gen did not strictly advance: prev=%d cur=%d", prevGen, h.gen)
			}
			prevGen = h.gen
			if !h.viewAt.IsZero() {
				rt.Fatalf("viewAt not cleared after mutation")
			}
			for k, want := range model {
				if got := h.remembered[k]; got != want {
					rt.Fatalf("remembered[%q] = %q, want %q", k, got, want)
				}
			}
			for k, got := range h.remembered {
				if want, ok := model[k]; !ok || got != want {
					rt.Fatalf("unexpected remembered[%q] = %q (model=%v)", k, got, model)
				}
			}
		}
	})
}
