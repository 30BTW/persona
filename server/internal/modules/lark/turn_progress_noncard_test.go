package lark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"pgregory.net/rapid"
)

func setupProgressNonCardHarness(t testing.TB, runID string, onUpdate func(msgID string) error) (*fakeHub, *Service, *channel.Run, *time.Time, *int) {
	t.Helper()
	f, _ := feishuHub("ou_a", time.Unix(100, 0))
	f.answerApp(AppFeishu, FeishuCardCreate, func(json.RawMessage) (any, error) {
		return nil, feishuAPIError(99991672)
	})
	postSeq := 0
	f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) {
		postSeq++
		return map[string]any{"message_id": fmt.Sprintf("om_prog_%d", postSeq)}, nil
	})
	f.answerApp(AppFeishu, FeishuUpdateCard, func(raw json.RawMessage) (any, error) {
		var p struct {
			MessageID string `json:"message_id"`
		}
		_ = json.Unmarshal(raw, &p)
		if err := onUpdate(p.MessageID); err != nil {
			return nil, err
		}
		return map[string]any{}, nil
	})
	s := newTestService(t, f)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	s.chans.now = func() time.Time { return now }

	r := &channel.Run{
		ID:        runID,
		Channel:   channel.Feishu,
		Label:     "Persona",
		MachineID: "m1",
		SessionID: "s1",
		ReplyTo:   "om_user_1",
		Ext:       map[string]string{"cot_off": "1"},
	}
	s.chans.mu.Lock()
	s.chans.live[r.ID] = newLive()
	s.chans.st.Runs = []*channel.Run{r}
	s.chans.mu.Unlock()
	return f, s, r, &now, &postSeq
}

func TestProgressNotCardTransientRecoversAndResetsCount(t *testing.T) {
	notCardErr := errors.New("feishu update card: 230001 This message is NOT a card")
	failNotCard := false
	f, s, r, _, _ := setupProgressNonCardHarness(t, "run_notcard_transient", func(string) error {
		if failNotCard {
			return notCardErr
		}
		return nil
	})

	ctx := context.Background()
	sink := s.sink()
	steps := []string{"Inspect"}

	// Tick 1: posts initial progress card om_prog_1.
	sink.progress(ctx, r, 1*time.Second, steps, "step 1")
	if r.Ext["card"] != "om_prog_1" {
		t.Fatalf("tick 1 card = %q, want om_prog_1", r.Ext["card"])
	}

	// Tick 2: transient NotCard forgets om_prog_1 and permits one replacement.
	failNotCard = true
	sink.progress(ctx, r, 2*time.Second, steps, "step 2")
	prog := sink.s.live(r.ID)
	if r.Ext["card"] != "" {
		t.Fatalf("tick 2 card = %q, want empty", r.Ext["card"])
	}
	if prog.notCardReplacements != 1 || prog.progressNonCard {
		t.Fatalf("after first NotCard: replacements=%d progressNonCard=%v, want 1/false", prog.notCardReplacements, prog.progressNonCard)
	}

	// Tick 3: posts replacement progress card om_prog_2.
	sink.progress(ctx, r, 3*time.Second, steps, "step 3")
	if r.Ext["card"] != "om_prog_2" {
		t.Fatalf("tick 3 card = %q, want om_prog_2", r.Ext["card"])
	}

	// Tick 4: successful PATCH resets notCardReplacements back to 0.
	failNotCard = false
	sink.progress(ctx, r, 4*time.Second, steps, "step 4")
	if prog.notCardReplacements != 0 || prog.progressNonCard {
		t.Fatalf("after OK PATCH: replacements=%d progressNonCard=%v, want 0/false", prog.notCardReplacements, prog.progressNonCard)
	}

	// Tick 5-6: another isolated transient NotCard can still recover via 1 replacement.
	failNotCard = true
	sink.progress(ctx, r, 5*time.Second, steps, "step 5")
	if prog.notCardReplacements != 1 || prog.progressNonCard {
		t.Fatalf("after second isolated NotCard: replacements=%d progressNonCard=%v, want 1/false", prog.notCardReplacements, prog.progressNonCard)
	}
	sink.progress(ctx, r, 6*time.Second, steps, "step 6")
	if r.Ext["card"] != "om_prog_3" {
		t.Fatalf("tick 6 card = %q, want om_prog_3", r.Ext["card"])
	}
	if got := len(f.appParams(AppFeishu, FeishuPost)); got != 3 {
		t.Fatalf("FeishuPost count = %d, want 3", got)
	}
}

func TestProgressNotCardPersistentCapsReplacementAndAnswerDeliversCleanly(t *testing.T) {
	notCardErr := errors.New("feishu update card: 230001 Only interactive messages can be updated")
	f, s, r, _, _ := setupProgressNonCardHarness(t, "run_notcard_persistent", func(string) error {
		return notCardErr
	})

	ctx := context.Background()
	sink := s.sink()
	steps := []string{"Inspect"}

	// Tick 1: initial card om_prog_1.
	sink.progress(ctx, r, 1*time.Second, steps, "step 1")
	if r.Ext["card"] != "om_prog_1" {
		t.Fatalf("tick 1 card = %q, want om_prog_1", r.Ext["card"])
	}

	// Tick 2: first NotCard clears card and allows 1 replacement.
	sink.progress(ctx, r, 2*time.Second, steps, "step 2")
	prog := sink.s.live(r.ID)
	if r.Ext["card"] != "" || prog.notCardReplacements != 1 || prog.progressNonCard {
		t.Fatalf("tick 2 state: card=%q replacements=%d nonCard=%v", r.Ext["card"], prog.notCardReplacements, prog.progressNonCard)
	}

	// Tick 3: posts the single allowed replacement card om_prog_2.
	sink.progress(ctx, r, 3*time.Second, steps, "step 3")
	if r.Ext["card"] != "om_prog_2" {
		t.Fatalf("tick 3 card = %q, want om_prog_2", r.Ext["card"])
	}

	// Tick 4: second consecutive NotCard clears card and suppresses further progress cards.
	sink.progress(ctx, r, 4*time.Second, steps, "step 4")
	if r.Ext["card"] != "" {
		t.Fatalf("tick 4 card = %q, want empty so answer() does not PATCH a non-card", r.Ext["card"])
	}
	if !prog.progressNonCard {
		t.Fatal("tick 4 progressNonCard = false, want true")
	}

	postsBeforeSuppress := len(f.appParams(AppFeishu, FeishuPost))
	updatesBeforeSuppress := len(f.appParams(AppFeishu, FeishuUpdateCard))
	if postsBeforeSuppress != 2 {
		t.Fatalf("posts before suppression = %d, want 2 (initial + 1 replacement)", postsBeforeSuppress)
	}
	if updatesBeforeSuppress != 2 {
		t.Fatalf("updates before suppression = %d, want 2", updatesBeforeSuppress)
	}

	// Ticks 5..10: suppressed; zero additional posts or PATCHes.
	for i := 5; i <= 10; i++ {
		sink.progress(ctx, r, time.Duration(i)*time.Second, steps, fmt.Sprintf("step %d", i))
	}
	if got := len(f.appParams(AppFeishu, FeishuPost)); got != postsBeforeSuppress {
		t.Fatalf("FeishuPost calls during suppression = %d, want %d", got, postsBeforeSuppress)
	}
	if got := len(f.appParams(AppFeishu, FeishuUpdateCard)); got != updatesBeforeSuppress {
		t.Fatalf("FeishuUpdateCard calls during suppression = %d, want %d", got, updatesBeforeSuppress)
	}

	// Final answer() delivers cleanly as a new reply without trying to PATCH a non-card.
	var delivery assistantwire.FeishuAnswerDelivery
	if err := sink.answer(ctx, r, "Final answer body", "", 11*time.Second, true, false, channel.EndDone, false, &delivery); err != nil {
		t.Fatalf("answer returned error: %v", err)
	}
	if !delivery.Complete {
		t.Fatal("delivery.Complete = false, want true")
	}
	if got := len(f.appParams(AppFeishu, FeishuUpdateCard)); got != updatesBeforeSuppress {
		t.Fatalf("answer attempted FeishuUpdateCard on cleared non-card: got %d, want %d", got, updatesBeforeSuppress)
	}
	if got := len(f.appParams(AppFeishu, FeishuPost)); got != postsBeforeSuppress+1 {
		t.Fatalf("FeishuPost after answer = %d, want %d", got, postsBeforeSuppress+1)
	}
}

func TestProgressMessageGoneAndUneditable230031RemainUnbounded(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"message_gone_230011", errors.New("feishu update card: 230011 The message was withdrawn")},
		{"uneditable_230031", feishuAPIError(230031)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, s, r, _, _ := setupProgressNonCardHarness(t, "run_unbounded_"+tc.name, func(string) error {
				return tc.err
			})
			ctx := context.Background()
			sink := s.sink()
			steps := []string{"Inspect"}

			const rounds = 5
			for i := 0; i < rounds; i++ {
				// Post card.
				sink.progress(ctx, r, time.Duration(2*i+1)*time.Second, steps, fmt.Sprintf("post %d", i))
				wantCard := fmt.Sprintf("om_prog_%d", i+1)
				if r.Ext["card"] != wantCard {
					t.Fatalf("round %d post card = %q, want %q", i, r.Ext["card"], wantCard)
				}
				// PATCH fails -> forgets card without engaging progressNonCard.
				sink.progress(ctx, r, time.Duration(2*i+2)*time.Second, steps, fmt.Sprintf("patch %d", i))
				prog := sink.s.live(r.ID)
				if r.Ext["card"] != "" {
					t.Fatalf("round %d card = %q, want empty", i, r.Ext["card"])
				}
				if prog.progressNonCard || prog.notCardReplacements != 0 {
					t.Fatalf("round %d polluted NotCard state: nonCard=%v replacements=%d", i, prog.progressNonCard, prog.notCardReplacements)
				}
			}
			if got := len(f.appParams(AppFeishu, FeishuPost)); got != rounds {
				t.Fatalf("FeishuPost count = %d, want %d", got, rounds)
			}
		})
	}
}

func TestProgressNextTurnResetsNotCardSuppression(t *testing.T) {
	notCardErr := errors.New("feishu update card: 230001 This message is NOT a card")
	failNotCard := true
	f, s, r, _, _ := setupProgressNonCardHarness(t, "run_notcard_nextturn", func(string) error {
		if failNotCard {
			return notCardErr
		}
		return nil
	})
	ctx := context.Background()
	sink := s.sink()
	steps := []string{"Inspect"}

	// Drive turn 1 into persistent NotCard suppression: post 1 -> NotCard -> post 2 -> NotCard.
	sink.progress(ctx, r, 1*time.Second, steps, "t1-1")
	sink.progress(ctx, r, 2*time.Second, steps, "t1-2")
	sink.progress(ctx, r, 3*time.Second, steps, "t1-3")
	sink.progress(ctx, r, 4*time.Second, steps, "t1-4")
	prog := sink.s.live(r.ID)
	if !prog.progressNonCard || prog.notCardReplacements != 1 {
		t.Fatalf("turn 1 end state: nonCard=%v replacements=%d, want true/1", prog.progressNonCard, prog.notCardReplacements)
	}

	// Held run advances to next turn.
	prog.NextTurn()
	if prog.progressNonCard || prog.notCardReplacements != 0 {
		t.Fatalf("after NextTurn: nonCard=%v replacements=%d, want false/0", prog.progressNonCard, prog.notCardReplacements)
	}

	// Turn 2 can post and update progress cards normally again.
	failNotCard = false
	sink.progress(ctx, r, 1*time.Second, steps, "t2-1")
	if r.Ext["card"] != "om_prog_3" {
		t.Fatalf("turn 2 post card = %q, want om_prog_3", r.Ext["card"])
	}
	sink.progress(ctx, r, 2*time.Second, steps, "t2-2")
	if got := len(f.appParams(AppFeishu, FeishuPost)); got != 3 {
		t.Fatalf("FeishuPost count = %d, want 3", got)
	}
	if got := len(f.appParams(AppFeishu, FeishuUpdateCard)); got != 3 {
		t.Fatalf("FeishuUpdateCard count = %d, want 3", got)
	}
}

type progressNotCardEvent int

const (
	evProgressOK progressNotCardEvent = iota
	evProgressNotCard
	evProgressRateLimited
	evProgressMessageGone
	evProgressCode230031
	evProgressNextTurn
)

func TestRapidProgressNotCardBound(t *testing.T) {
	notCardErr := errors.New("feishu update card: 230001 This message is NOT a card")
	rateLimitErr := errors.New("feishu update card: 230020 operation too frequent")
	goneErr := errors.New("feishu update card: 230011 The message was withdrawn")
	uneditableErr := feishuAPIError(230031)

	rapid.Check(t, func(rt *rapid.T) {
		events := rapid.SliceOfN(
			rapid.SampledFrom([]progressNotCardEvent{
				evProgressOK,
				evProgressNotCard,
				evProgressRateLimited,
				evProgressMessageGone,
				evProgressCode230031,
				evProgressNextTurn,
			}),
			1, 40,
		).Draw(rt, "events")

		var nextErr error
		f, s, r, now, _ := setupProgressNonCardHarness(t, "run_rapid_notcard", func(string) error {
			return nextErr
		})
		ctx := context.Background()
		sink := s.sink()
		steps := []string{"Inspect"}

		tick := 0
		hasCard := false
		suppressed := false
		notCardCapUsed := 0
		notCardPostsSinceReset := 0
		lastForgetWasNotCard := false

		for i, ev := range events {
			if ev == evProgressNextTurn {
				s.chans.mu.Lock()
				delete(r.Ext, "card")
				delete(r.Ext, "card_id")
				s.chans.mu.Unlock()
				if prog := sink.s.live(r.ID); prog != nil {
					prog.NextTurn()
					if prog.progressNonCard || prog.notCardReplacements != 0 {
						rt.Fatalf("step %d: NextTurn failed to reset state: nonCard=%v replacements=%d", i, prog.progressNonCard, prog.notCardReplacements)
					}
				}
				hasCard = false
				suppressed = false
				notCardCapUsed = 0
				notCardPostsSinceReset = 0
				lastForgetWasNotCard = false
				continue
			}

			if !hasCard {
				postsBefore := len(f.appParams(AppFeishu, FeishuPost))
				updatesBefore := len(f.appParams(AppFeishu, FeishuUpdateCard))
				tick++
				sink.progress(ctx, r, time.Duration(tick)*time.Second, steps, fmt.Sprintf("post-%d", tick))
				postsAfter := len(f.appParams(AppFeishu, FeishuPost))
				updatesAfter := len(f.appParams(AppFeishu, FeishuUpdateCard))

				if suppressed {
					if postsAfter != postsBefore || updatesAfter != updatesBefore {
						rt.Fatalf("step %d: suppressed turn emitted post (%d->%d) or update (%d->%d)", i, postsBefore, postsAfter, updatesBefore, updatesAfter)
					}
					if r.Ext["card"] != "" {
						rt.Fatalf("step %d: suppressed turn unexpectedly set card=%q", i, r.Ext["card"])
					}
					continue
				}
				if postsAfter != postsBefore+1 || r.Ext["card"] == "" {
					rt.Fatalf("step %d: expected progress post, posts=%d->%d card=%q", i, postsBefore, postsAfter, r.Ext["card"])
				}
				hasCard = true
				if lastForgetWasNotCard {
					notCardPostsSinceReset++
					lastForgetWasNotCard = false
					if notCardPostsSinceReset > 1 {
						rt.Fatalf("step %d: consecutive NotCard replacements = %d, want <= 1", i, notCardPostsSinceReset)
					}
				}
			}

			switch ev {
			case evProgressOK:
				nextErr = nil
			case evProgressNotCard:
				nextErr = notCardErr
			case evProgressRateLimited:
				nextErr = rateLimitErr
			case evProgressMessageGone:
				nextErr = goneErr
			case evProgressCode230031:
				nextErr = uneditableErr
			}

			updatesBefore := len(f.appParams(AppFeishu, FeishuUpdateCard))
			tick++
			sink.progress(ctx, r, time.Duration(tick)*time.Second, steps, fmt.Sprintf("upd-%d", tick))
			updatesAfter := len(f.appParams(AppFeishu, FeishuUpdateCard))
			if updatesAfter != updatesBefore+1 {
				rt.Fatalf("step %d (ev=%d): expected 1 FeishuUpdateCard call, got %d->%d", i, ev, updatesBefore, updatesAfter)
			}

			prog := sink.s.live(r.ID)
			switch ev {
			case evProgressOK:
				if prog.notCardReplacements != 0 || prog.progressNonCard {
					rt.Fatalf("step %d: OK did not reset NotCard counter: replacements=%d nonCard=%v", i, prog.notCardReplacements, prog.progressNonCard)
				}
				notCardCapUsed = 0
				notCardPostsSinceReset = 0
				lastForgetWasNotCard = false
			case evProgressRateLimited:
				if r.Ext["card"] == "" {
					rt.Fatalf("step %d: RateLimited cleared card", i)
				}
				// Verify quiet window suppresses an immediate tick without altering NotCard state.
				postsQuiet := len(f.appParams(AppFeishu, FeishuPost))
				updatesQuiet := len(f.appParams(AppFeishu, FeishuUpdateCard))
				tick++
				sink.progress(ctx, r, time.Duration(tick)*time.Second, steps, fmt.Sprintf("quiet-%d", tick))
				if len(f.appParams(AppFeishu, FeishuPost)) != postsQuiet || len(f.appParams(AppFeishu, FeishuUpdateCard)) != updatesQuiet {
					rt.Fatalf("step %d: quiet window did not suppress tick", i)
				}
				*now = prog.quietUntil.Add(time.Second)
			case evProgressMessageGone, evProgressCode230031:
				if r.Ext["card"] != "" {
					rt.Fatalf("step %d: ev=%d did not forget card", i, ev)
				}
				if prog.progressNonCard {
					rt.Fatalf("step %d: ev=%d unexpectedly set progressNonCard", i, ev)
				}
				hasCard = false
				lastForgetWasNotCard = false
			case evProgressNotCard:
				if r.Ext["card"] != "" {
					rt.Fatalf("step %d: NotCard did not forget card", i)
				}
				hasCard = false
				if notCardCapUsed < 1 {
					notCardCapUsed++
					lastForgetWasNotCard = true
					if prog.notCardReplacements != 1 || prog.progressNonCard {
						rt.Fatalf("step %d: first NotCard state replacements=%d nonCard=%v, want 1/false", i, prog.notCardReplacements, prog.progressNonCard)
					}
				} else {
					suppressed = true
					lastForgetWasNotCard = false
					if !prog.progressNonCard {
						rt.Fatalf("step %d: second NotCard did not set progressNonCard", i)
					}
				}
			}
		}
	})
}
