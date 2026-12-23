package models

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/dispatchmatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The overlap check asks the model once about one question: the same proposal, candidates and model within
// dispatchAnswerFor. Whatever changes asks again, and an answer that is none is not kept (#39847).
func TestJudgeDispatchAsksOnceForOneQuestion(t *testing.T) {
	const (
		proposed = "Paint the garden fence\nBoth sides, before the rain"
		fits     = `{"candidate":1,"proposed_evidence":"garden fence","existing_evidence":"garden fence"}`
		none     = `{"candidate":0}`
	)
	candidate := func(id, subject string) dispatchmatch.SimilarityCandidate {
		return dispatchmatch.NewSimilarityCandidate(id, subject, "")
	}
	shed, fence := candidate("shed", "Clear out the shed"), candidate("fence", "Repaint the garden fence")
	type setup struct {
		ask   func(proposed string, candidates ...dispatchmatch.SimilarityCandidate) (string, bool, error)
		say   func(status int, reply string)
		calls func() int
		c     *Component
		h     *serviceHost
	}
	start := func(t *testing.T) setup {
		var mu sync.Mutex
		status, reply, calls := http.StatusOK, none, 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			mu.Lock()
			defer mu.Unlock()
			calls++
			w.WriteHeader(status)
			text, _ := json.Marshal(reply)
			fmt.Fprintf(w, `{"model":"relay-model","stop_reason":"end_turn","content":[{"type":"text","text":%s}]}`, text)
		}))
		t.Cleanup(srv.Close)
		h := newFakeHub().withMachine()
		h.ownModels = true
		h.hello.Models.AI = ai.Config{BaseURL: srv.URL, APIKey: "k", Model: "relay-model"}
		c := newServiceOn(t, h, newMemStoreL3())
		budget := func(bool, string) time.Duration { return 10 * time.Second }
		return setup{c: c, h: h, calls: func() int { mu.Lock(); defer mu.Unlock(); return calls },
			say: func(s int, r string) { mu.Lock(); defer mu.Unlock(); status, reply = s, r },
			ask: func(p string, cs ...dispatchmatch.SimilarityCandidate) (string, bool, error) {
				return c.JudgeDispatch(context.Background(), p, cs, false, 10*time.Second, budget, 1024)
			}}
	}
	want := func(t *testing.T, s setup, calls int, id string, matched bool, got string, gotMatched bool, err error) {
		t.Helper()
		if err != nil || got != id || gotMatched != matched || s.calls() != calls {
			t.Errorf("answer %q %v (err %v) after %d call(s), want %q %v after %d", got, gotMatched, err, s.calls(), id, matched, calls)
		}
	}

	t.Run("nothing changed", func(t *testing.T) {
		s := start(t)
		for range 3 {
			id, ok, err := s.ask(proposed, shed)
			want(t, s, 1, "", false, id, ok, err)
		}
		s.say(http.StatusOK, fits)
		for range 2 {
			id, ok, err := s.ask(proposed, fence)
			want(t, s, 2, "fence", true, id, ok, err)
		}
	})
	t.Run("a task made in between", func(t *testing.T) { // two starts at once: the second must see the first's task
		s := start(t)
		id, ok, err := s.ask(proposed, shed)
		want(t, s, 1, "", false, id, ok, err)
		s.say(http.StatusOK, fits)
		id, ok, err = s.ask(proposed, fence, shed)
		want(t, s, 2, "fence", true, id, ok, err)
	})
	t.Run("another task with the same words", func(t *testing.T) {
		s := start(t)
		s.say(http.StatusOK, fits)
		id, ok, err := s.ask(proposed, fence)
		want(t, s, 1, "fence", true, id, ok, err)
		id, ok, err = s.ask(proposed, candidate("fence-2", "Repaint the garden fence"))
		want(t, s, 2, "fence-2", true, id, ok, err)
	})
	t.Run("each input", func(t *testing.T) {
		s := start(t)
		_, _, _ = s.ask(proposed, shed, fence)
		for i, change := range []func() (string, bool, error){
			func() (string, bool, error) { return s.ask(proposed+".", shed, fence) },
			func() (string, bool, error) { return s.ask(proposed, fence, shed) },
			func() (string, bool, error) { return s.ask(proposed, shed) },
			func() (string, bool, error) { return s.ask(proposed, shed, candidate("fence", "Repaint the fence")) },
			func() (string, bool, error) {
				return s.ask(proposed, shed, dispatchmatch.NewSimilarityCandidate("fence", "Repaint the garden fence", "north side"))
			},
		} {
			id, ok, err := change()
			want(t, s, i+2, "", false, id, ok, err)
		}
	})
	t.Run("another model", func(t *testing.T) {
		s := start(t)
		_, _, _ = s.ask(proposed, shed)
		s.h.hello.Models.AI.Model = "relay-model-2"
		id, ok, err := s.ask(proposed, shed)
		want(t, s, 2, "", false, id, ok, err)
	})
	t.Run("later", func(t *testing.T) {
		s := start(t)
		_, _, _ = s.ask(proposed, shed)
		for q, a := range s.c.dispatch.kept {
			a.at = a.at.Add(-dispatchAnswerFor)
			s.c.dispatch.kept[q] = a
		}
		id, ok, err := s.ask(proposed, shed)
		want(t, s, 2, "", false, id, ok, err)
		if len(s.c.dispatch.kept) != 1 {
			t.Errorf("%d answers kept, want the new one only", len(s.c.dispatch.kept))
		}
	})
	t.Run("a fallback's answer", func(t *testing.T) { // the configured model is asked itself once it is back
		s := start(t)
		var mu sync.Mutex
		asked := 0
		backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			asked++
			_, _ = io.WriteString(w, `{"model":"backup-m","stop_reason":"end_turn","content":[{"type":"text","text":"{\"candidate\":0}"}]}`)
		}))
		defer backup.Close()
		sealed, err := s.c.SealKey("k")
		if err != nil {
			t.Fatal(err)
		}
		putLaunchers(t, s.c, StoredLauncher{KeySealed: sealed, ManagedLauncher: proto.ManagedLauncher{Name: "backup", Kind: "api", BaseURL: backup.URL, Model: "backup-m"}})
		if err := s.h.Store().PutSetting(t.Context(), PurposeFallbacksKey, map[string][]assistantwire.PurposeFallbackBinding{
			judgePurpose: {{Provider: "launcher.backup", Model: "backup-m"}},
		}); err != nil {
			t.Fatal(err)
		}
		s.say(http.StatusTooManyRequests, none)
		if _, _, err := s.ask(proposed, shed); err == nil {
			t.Fatal("the held model answered")
		}
		before := s.calls()
		for n := 1; n <= 2; n++ {
			id, ok, err := s.ask(proposed, shed)
			want(t, s, before, "", false, id, ok, err)
			mu.Lock()
			if asked != n {
				t.Errorf("the fallback was asked %d time(s), want %d", asked, n)
			}
			mu.Unlock()
		}
		if len(s.c.dispatch.kept) != 0 {
			t.Errorf("%d answers kept, want none", len(s.c.dispatch.kept))
		}
	})
	// On a chain of models the call may be answered by any of them, so it is always asked.
	for _, chain := range []string{"a fallback provider", "the user's own candidates"} {
		t.Run(chain, func(t *testing.T) {
			s := start(t)
			sealed, err := s.c.SealKey("k")
			if err != nil {
				t.Fatal(err)
			}
			api := func(name string) StoredLauncher {
				return StoredLauncher{KeySealed: sealed, ManagedLauncher: proto.ManagedLauncher{Name: name, Kind: "api", BaseURL: s.h.hello.Models.AI.BaseURL, Model: "relay-model"}}
			}
			launchers := []StoredLauncher{api("one"), api("two")}
			binding := assistantwire.ModelBinding{Provider: "launcher.one", Model: "relay-model"}
			if chain == "a fallback provider" {
				launchers = append(launchers, StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "both", Kind: proto.KindFallback, Fallbacks: []proto.FallbackTarget{
					{Provider: "launcher.one", Model: "relay-model"}, {Provider: "launcher.two", Model: "relay-model"}}}})
				binding = assistantwire.ModelBinding{Provider: "launcher.both", Model: "relay-model"}
			}
			putLaunchers(t, s.c, launchers...)
			record := ModelRecord{Revision: 1, Binding: binding}
			if chain == "the user's own candidates" {
				record.Candidates = &CandidateSetting{Mode: CandidatesCustom, Custom: []assistantwire.ModelBinding{{Provider: "launcher.two", Model: "relay-model"}}}
			}
			if err := s.h.Store().PutSetting(t.Context(), ModelRecordKey("inbox.triage"), record); err != nil {
				t.Fatal(err)
			}
			if got, own, err := s.c.resolveModelRecord(t.Context(), judgePurpose, nil); err != nil || got.Provider != binding.Provider || (own.Candidates == nil) != (record.Candidates == nil) {
				t.Fatalf("the check runs on %+v with candidates %v (err %v)", got, own.Candidates, err)
			}
			for n := 1; n <= 2; n++ {
				id, ok, err := s.ask(proposed, shed)
				want(t, s, n, "", false, id, ok, err)
			}
			if len(s.c.dispatch.kept) != 0 {
				t.Errorf("%d answers kept, want none", len(s.c.dispatch.kept))
			}
		})
	}
	for name, bad := range map[string]struct {
		status int
		reply  string
	}{
		"a refused request":       {http.StatusBadRequest, ""},
		"no JSON":                 {http.StatusOK, "I would say none."},
		"no candidate named":      {http.StatusOK, `{"note":"unsure"}`},
		"a candidate not offered": {http.StatusOK, `{"candidate":7,"proposed_evidence":"garden fence","existing_evidence":"garden fence"}`},
		"quotes that do not hold": {http.StatusOK, `{"candidate":1,"proposed_evidence":"garden fence","existing_evidence":"the greenhouse"}`},
	} {
		t.Run(name, func(t *testing.T) {
			s := start(t)
			s.say(bad.status, bad.reply)
			if _, ok, _ := s.ask(proposed, fence); ok || len(s.c.dispatch.kept) != 0 {
				t.Fatalf("matched %v, %d kept: want neither", ok, len(s.c.dispatch.kept))
			}
			before := s.calls()
			s.say(http.StatusOK, fits)
			id, ok, err := s.ask(proposed, fence)
			want(t, s, before+1, "fence", true, id, ok, err)
		})
	}
}
