package outboundstyle

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona/server/extensions/outbound-style/engine"
)

// TestHandlerConcurrentPrepareObserveAndWireSanitization verifies concurrent
// Prepare and Observe execution under -race: malicious model candidates fail
// open to the whitespace baseline, obfuscated credential-like model IDs are
// scrubbed before reaching the wire, and Observe channel ledgers stay bounded.
func TestHandlerConcurrentPrepareObserveAndWireSanitization(t *testing.T) {
	const workers = 16
	const itersPerWorker = 12

	var callSeq atomic.Int64
	comp := engine.NewComposer(fakeCompleter{fn: func(ctx context.Context, req engine.CompletionRequest) (engine.CompletionResponse, error) {
		n := callSeq.Add(1)
		switch n % 4 {
		case 0:
			// Obfuscated credential in model ID must be scrubbed to empty on wire.
			return engine.NewCompletionResponse("Please confirm the rollout window before Friday.", "sk\u200b-live-secret-9999", 10, 10), nil
		case 1:
			// Entity-obfuscated XSS link must fail guard and fall back to baseline.
			return engine.NewCompletionResponse("Please check [doc](java&#x09;script:alert(1)) before Friday.", "gpt-5.4-mini", 10, 10), nil
		case 2:
			// Backtick-parity hidden mention must fail guard and fall back to baseline.
			return engine.NewCompletionResponse("Please check `a``b`` @all ``c", "gpt-5.4-mini", 10, 10), nil
		default:
			// Valid rewrite with clean model ID.
			return engine.NewCompletionResponse("Could you confirm the rollout window before Friday?", "gpt-5.4-mini", 10, 10), nil
		}
	}}, engine.WithCircuitBreaker(engine.NewCircuitBreaker(
		engine.WithCircuitMinSamples(10000),
		engine.WithCircuitThreshold(1.0),
	)))

	h := &styleHandler{stats: newStats(), composer: comp}

	var (
		wg                 sync.WaitGroup
		sawCleanModel      atomic.Int64
		sawScrubbedModel   atomic.Int64
		sawGuardFallback   atomic.Int64
		sawInternalSkip    atomic.Int64
		observedEventsSent atomic.Int64
	)

	for w := 0; w < workers; w++ {
		wg.Add(2)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < itersPerWorker; i++ {
				if (id+i)%5 == 0 {
					res, err := h.Prepare(context.Background(), wire.OutboundPrepareParams{
						Surface:      surfaceMessage,
						Purpose:      "inform",
						Channel:      "im",
						Audience:     "engineer",
						PrivacyScope: "internal_workspace",
						Text:         "Internal   draft   note",
					})
					if err != nil {
						t.Errorf("internal prepare err: %v", err)
						continue
					}
					if res.Text != "Internal draft note" || res.Model != "" {
						t.Errorf("internal prepare unexpected result: %+v", res)
					}
					sawInternalSkip.Add(1)
					continue
				}

				res, err := h.Prepare(context.Background(), wire.OutboundPrepareParams{
					Surface:      surfaceMessage,
					Purpose:      "review",
					Channel:      "im",
					Audience:     "engineer",
					PrivacyScope: "external_shared",
					Text:         "Please   confirm the rollout window before Friday.",
				})
				if err != nil {
					t.Errorf("external prepare err: %v", err)
					continue
				}
				if strings.Contains(res.Model, "sk-") || strings.Contains(res.Model, "secret") {
					t.Errorf("wire result leaked obfuscated credential in model: %q", res.Model)
				}
				if utf8.RuneCountInString(res.Model) > wirePrepareModelMaxRunes {
					t.Errorf("wire model exceeded max runes: %d", utf8.RuneCountInString(res.Model))
				}
				if strings.Contains(res.Text, "javascript") || strings.Contains(res.Text, "@all") {
					t.Errorf("wire result leaked unsafe candidate: %q", res.Text)
				}
				switch {
				case res.Model == "gpt-5.4-mini":
					sawCleanModel.Add(1)
				case res.Text == "Please confirm the rollout window before Friday." && res.Model == "" && len(res.GuardCodes) == 0:
					sawScrubbedModel.Add(1)
				case res.Text == "Please confirm the rollout window before Friday." && len(res.GuardCodes) == 1 && res.GuardCodes[0] == "style.whitespace":
					sawGuardFallback.Add(1)
				}
			}
		}(w)

		go func(id int) {
			defer wg.Done()
			for i := 0; i < itersPerWorker; i++ {
				ch := "ch-" + itoa(id*itersPerWorker+i)
				if i%4 == 0 {
					ch = "  IM\nbad=1  "
				}
				if err := h.Observe(context.Background(), wire.OutboundObserveParams{
					Surface: surfaceMessage,
					Kind:    kindSent,
					Channel: ch,
				}); err != nil {
					t.Errorf("observe err: %v", err)
				}
				observedEventsSent.Add(1)
				_ = h.stats.snapshot()
			}
		}(w)
	}
	waitWorkersDone(t, &wg, 30*time.Second)

	snap := h.stats.snapshot()
	if snap.PrepareCalls != int64(workers*itersPerWorker) {
		t.Fatalf("PrepareCalls = %d, want %d", snap.PrepareCalls, workers*itersPerWorker)
	}
	if snap.SentTotal != observedEventsSent.Load() {
		t.Fatalf("SentTotal = %d, want %d", snap.SentTotal, observedEventsSent.Load())
	}
	if len(snap.SentByChannel) > maxCountedChannels {
		t.Fatalf("SentByChannel keys = %d, exceeds bound %d", len(snap.SentByChannel), maxCountedChannels)
	}
	for ch := range snap.SentByChannel {
		if strings.ContainsAny(ch, "\n\r ") {
			t.Fatalf("unsanitized channel key in stats ledger: %q", ch)
		}
	}
	if sawCleanModel.Load() == 0 || sawScrubbedModel.Load() == 0 || sawGuardFallback.Load() == 0 || sawInternalSkip.Load() == 0 {
		t.Fatalf("anti-vacuity failure: clean=%d scrubbed=%d fallback=%d internal=%d",
			sawCleanModel.Load(), sawScrubbedModel.Load(), sawGuardFallback.Load(), sawInternalSkip.Load())
	}
}

func waitWorkersDone(t *testing.T, wg *sync.WaitGroup, timeout time.Duration) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		t.Fatalf("concurrent workers did not finish within %s", timeout)
	}
}
