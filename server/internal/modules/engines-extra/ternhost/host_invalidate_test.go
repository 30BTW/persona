package ternhost

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/extensions/engines-extra/terncli"
	"github.com/nwverse/persona/server/internal/host"
	"pgregory.net/rapid"
)

func TestTernHostCloseAndRenameInvalidateCachedViewAndRemembered(t *testing.T) {
	ctx := context.Background()

	t.Run("Close with empty space invalidates cached view and drops remembered mapping", func(t *testing.T) {
		f := &fakeTern{
			inspect: map[string]string{"": ternLayout[""], "w2": ternLayout["w2"]},
			procs:   ternProcs,
		}
		h := New(f.client())
		if _, err := h.Snapshot(ctx); err != nil {
			t.Fatal(err)
		}
		h.remember("", "11")
		if _, err := h.Snapshot(ctx); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		f.inspect[""] = `{"sessions":[{"id":4,"name":"Default","shown":true,"tabs":[
			{"id":20,"name":"api","number":2,"blocks":[
				{"id":21,"program":"/bin/zsh","cwd":"/home/me/api","title":"zsh","live":true,"browser":null}]}]}],
			"clients":[{"kind":"window","window":""},{"kind":"window","window":"w2"}]}`
		f.mu.Unlock()

		if err := h.Close(ctx, host.PaneRef{Kind: host.Tern, ID: "11"}, "", ""); err != nil {
			t.Fatal(err)
		}
		agents, err := h.Agents(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range agents {
			if a.PaneID == "tern:11" {
				t.Fatalf("Agents right after Close returned closed pane %+v", a)
			}
		}
	})

	t.Run("Close killing empty unshown session invalidates cached view and drops remembered entries", func(t *testing.T) {
		f := &fakeTern{
			inspect: map[string]string{
				"": `{"sessions":[{"id":7,"name":"ephemeral","shown":false,"tabs":[]}],"clients":[]}`,
			},
			procs: ternProcs,
		}
		h := New(f.client())
		h.remember("", "7", "8", "9")

		if err := h.Close(ctx, host.PaneRef{Kind: host.Tern, ID: "9"}, "7", ""); err != nil {
			t.Fatal(err)
		}
		h.mu.Lock()
		viewAt := h.viewAt
		_, hasPane := h.remembered["9"]
		_, hasSpace := h.remembered["7"]
		h.mu.Unlock()
		if !viewAt.IsZero() {
			t.Fatalf("Close after KillSession left stale cached viewAt=%v", viewAt)
		}
		if hasPane || hasSpace {
			t.Fatalf("Close left stale remembered entries: pane=%v space=%v", hasPane, hasSpace)
		}
	})

	t.Run("inflight look started before Close does not cache stale pre-close view", func(t *testing.T) {
		f := &fakeTern{
			inspect: map[string]string{"": ternLayout[""], "w2": ternLayout["w2"]},
			procs:   ternProcs,
		}
		inLook := make(chan struct{})
		releaseLook := make(chan struct{})
		var gated atomic.Bool
		client := terncli.NewWith(func() string { return "tern" }, func(ctx context.Context, bin string, args ...string) ([]byte, error) {
			out, err := f.run(ctx, bin, args...)
			// Block after reading the stale pre-close layout so Close completes before look publishes.
			if args[0] == "inspect" && gated.CompareAndSwap(false, true) {
				close(inLook)
				<-releaseLook
			}
			return out, err
		})
		h := New(client)
		h.remember("", "11")

		snapDone := make(chan error, 1)
		go func() {
			_, err := h.Snapshot(ctx)
			snapDone <- err
		}()
		<-inLook

		if err := h.Close(ctx, host.PaneRef{Kind: host.Tern, ID: "11"}, "", ""); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		f.inspect[""] = `{"sessions":[{"id":4,"name":"Default","shown":true,"tabs":[
			{"id":20,"name":"api","number":2,"blocks":[
				{"id":21,"program":"/bin/zsh","cwd":"/home/me/api","title":"zsh","live":true,"browser":null}]}]}],
			"clients":[{"kind":"window","window":""},{"kind":"window","window":"w2"}]}`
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
			if a.PaneID == "tern:11" {
				t.Fatalf("stale inflight look poisoned cache with closed pane %+v", a)
			}
		}
	})

	t.Run("RenameSpace and RenameSlot invalidate cached view", func(t *testing.T) {
		f := &fakeTern{
			inspect: map[string]string{"": ternLayout[""], "w2": ternLayout["w2"]},
			procs:   ternProcs,
		}
		h := New(f.client())
		if _, err := h.Snapshot(ctx); err != nil {
			t.Fatal(err)
		}
		if err := h.RenameSpace(ctx, "4", "renamed"); err != nil {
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
		if err := h.RenameSlot(ctx, "10", "tab-renamed"); err != nil {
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

func TestRapidTernHostRememberInvalidateInvariant(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		h := New(nil)
		model := map[string]string{}
		steps := rapid.IntRange(1, 25).Draw(rt, "steps")
		prevGen := h.gen
		for range steps {
			win := rapid.SampledFrom([]string{"", "w2", "w3"}).Draw(rt, "win")
			id := rapid.SampledFrom([]string{"4", "10", "11", "31"}).Draw(rt, "id")
			if rapid.Bool().Draw(rt, "remember") {
				h.remember(win, id)
				model[id] = win
			} else {
				h.invalidate(id)
				delete(model, id)
			}
			if h.gen <= prevGen {
				rt.Fatalf("gen did not strictly advance: prev=%d cur=%d", prevGen, h.gen)
			}
			prevGen = h.gen
			if !h.viewAt.IsZero() {
				rt.Fatalf("viewAt not cleared after mutation")
			}
			for k, want := range model {
				if got, ok := h.remembered[k]; !ok || got != want {
					rt.Fatalf("remembered[%q] = (%q, %v), want (%q, true)", k, got, ok, want)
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
