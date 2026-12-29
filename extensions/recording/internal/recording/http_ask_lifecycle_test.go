package recordingext

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/sessionport"
)

type fakePrivateAskDocs struct {
	*fakeStateDocs
}

func (f *fakePrivateAskDocs) ReplacePrivateAsk(_ context.Context, _ string, ask docwriter.PrivateAsk, maxItems int) (docwriter.Live, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.live.PrivateAsks[:0]
	for _, a := range f.live.PrivateAsks {
		if !strings.EqualFold(a.ID, ask.ID) {
			out = append(out, a)
		}
	}
	f.live.PrivateAsks = append(out, ask)
	f.live.PrivateAsksRev++
	return cloneLiveWithPrivateAsks(f.live), nil
}

func (f *fakePrivateAskDocs) UpdatePrivateAsk(_ context.Context, _ string, id string, fn func(*docwriter.PrivateAsk) error) (docwriter.Live, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.live.PrivateAsks {
		if !strings.EqualFold(f.live.PrivateAsks[i].ID, id) {
			continue
		}
		if f.live.PrivateAsks[i].State != "pending" {
			return docwriter.Live{}, docwriter.ErrLiveStale
		}
		if err := fn(&f.live.PrivateAsks[i]); err != nil {
			return docwriter.Live{}, err
		}
		f.live.PrivateAsksRev++
		return cloneLiveWithPrivateAsks(f.live), nil
	}
	return docwriter.Live{}, docwriter.ErrLiveStale
}

func (f *fakePrivateAskDocs) ReadLiveDoc(_ context.Context, _ string) (docwriter.Live, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.liveCalls++
	return cloneLiveWithPrivateAsks(f.live), nil
}

func cloneLiveWithPrivateAsks(l docwriter.Live) docwriter.Live {
	out := cloneLive(l)
	out.PrivateAsks = append([]docwriter.PrivateAsk(nil), l.PrivateAsks...)
	return out
}

func TestAskFailurePublishesLiveEvent(t *testing.T) {
	client, srv := startAnswerSessionServer(t)
	gate := make(chan struct{})
	srv.mu.Lock()
	srv.gate = gate
	// Invalid JSON forces answerAskFromMaterial to fail with model_error.
	srv.reply = "not-json"
	srv.mu.Unlock()

	docs := &fakeStateDocs{
		meta:           &docwriter.Meta{ID: docwriter.RecordID(httpContractID), Kind: "meeting", StartedAt: time.Now().Add(-time.Minute)},
		attendanceRole: "participant",
	}
	events := make(chan liveAPIEvent, 16)
	app := newAskTestApp(docs, client)
	app.apiBroadcast = func(_ context.Context, event string, payload any) error {
		if event == "meeting_live" {
			if ev, ok := payload.(liveAPIEvent); ok {
				events <- ev
			}
		}
		return nil
	}

	askID := "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	rec := postAsk(t, app, `{"id":"`+askID+`","question":"Will this notify on failure?","at":4}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d body=%s, want 202", rec.Code, rec.Body.String())
	}

	// Wait for the initial pending ask broadcast (rev 1).
	timer := time.NewTimer(2 * time.Second)
	var firstRev int64
	for firstRev < 1 {
		select {
		case ev := <-events:
			if r := ev.Revs["asks"]; r > firstRev {
				firstRev = r
			}
		case <-timer.C:
			close(gate)
			t.Fatal("timed out waiting for initial asks live event")
		}
	}
	timer.Stop()

	// Release model failure and wait for the ask to persist as failed.
	close(gate)
	waitFailed := time.NewTimer(2 * time.Second)
	tick := time.NewTicker(5 * time.Millisecond)
	var failedRev int64
	for {
		docs.mu.Lock()
		for _, a := range docs.live.Asks {
			if a.ID == askID && a.State == "failed" {
				failedRev = docs.live.AsksRev
			}
		}
		docs.mu.Unlock()
		if failedRev > firstRev {
			break
		}
		select {
		case <-tick.C:
		case <-waitFailed.C:
			tick.Stop()
			t.Fatal("ask did not transition to failed")
		}
	}
	tick.Stop()
	waitFailed.Stop()

	// Clients watching meeting_live must receive the new asks revision for the failed ask.
	broadcastWait := time.NewTimer(2500 * time.Millisecond)
	defer broadcastWait.Stop()
	for {
		select {
		case ev := <-events:
			if ev.Revs["asks"] >= failedRev {
				return
			}
		case <-broadcastWait.C:
			t.Fatalf("no meeting_live asks event emitted for failed ask (want rev >= %d, firstRev=%d)", failedRev, firstRev)
		}
	}
}

func TestAskSameSecondRetryFencedAgainstStaleSettlement(t *testing.T) {
	t.Run("meeting ask retry advances AskedAt strictly past prior attempt", func(t *testing.T) {
		client, srv := startAnswerSessionServer(t)
		gate := make(chan struct{})
		srv.mu.Lock()
		srv.gate = gate
		srv.mu.Unlock()
		defer close(gate)

		askID := "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
		// Place prior attempt in the current second (or slightly ahead, simulating same-second retry / clock step).
		priorAskedAt := time.Now().UTC().Truncate(time.Second).Add(2 * time.Second)
		docs := &fakeStateDocs{
			meta:           &docwriter.Meta{ID: docwriter.RecordID(httpContractID), Kind: "meeting", StartedAt: time.Now().Add(-time.Minute)},
			attendanceRole: "participant",
			live: docwriter.Live{Asks: []docwriter.LiveAsk{{
				ID: askID, QuestionSent: "retry me", QuestionSource: "typed", State: "failed", Error: "interrupted",
				Sources: []docwriter.AskSource{}, AskedAt: priorAskedAt,
			}}},
		}
		app := newAskTestApp(docs, client)
		api := &recordingAPI{app: app}
		state, err := app.recordingState(context.Background(), httpContractID)
		if err != nil {
			t.Fatal(err)
		}
		retryAsk, _, err := api.askStart(context.Background(), httpContractID, state, askBody{ID: askID, Question: "retry me"}, "")
		if err != nil {
			t.Fatalf("askStart retry: %v", err)
		}
		if !retryAsk.AskedAt.After(priorAskedAt) {
			t.Fatalf("retry AskedAt = %v, want strictly after prior %v", retryAsk.AskedAt, priorAskedAt)
		}

		// Simulate a concurrent settleStaleAsks that snapshotted priorAskedAt before retry started.
		_, casErr := app.updateAsk(context.Background(), httpContractID, askID, func(cur *docwriter.LiveAsk) error {
			if !cur.AskedAt.Equal(priorAskedAt) {
				return docwriter.ErrLiveStale
			}
			cur.State, cur.Error = "failed", "interrupted"
			return nil
		})
		if casErr == nil {
			t.Fatal("stale settlement from prior attempt clobbered active same-second retry")
		}
	})

	t.Run("direct private ask retry advances AskedAt strictly past prior attempt", func(t *testing.T) {
		askID := "ffffffff-ffff-4fff-8fff-ffffffffffff"
		priorAskedAt := time.Now().UTC().Truncate(time.Second).Add(2 * time.Second)
		baseDocs := &fakeStateDocs{
			meta:           &docwriter.Meta{ID: docwriter.RecordID(httpContractID), Kind: "meeting", StartedAt: time.Now().Add(-time.Minute)},
			attendanceRole: "participant",
			live: docwriter.Live{PrivateAsks: []docwriter.PrivateAsk{{
				ID: askID, Question: "private retry", Mode: privateAskModeDirect,
				State: "failed", Error: "interrupted", AskedAt: priorAskedAt,
			}}},
		}
		docs := &fakePrivateAskDocs{fakeStateDocs: baseDocs}
		app := newAskTestApp(baseDocs, nil)
		app.docs = docs
		app.privateAskHold = 10 * time.Millisecond
		app.policySnapshot = func(context.Context, string) (sessionport.PolicySnapshot, error) {
			return sessionport.PolicySnapshot{
				PrivateAskSupported: true,
				PrivateAskEnabled:   sessionport.OptionalBoolOf(true),
				PrivateAskMode:      privateAskModeDirect,
			}, nil
		}

		handler := newRecordingAPI(app)
		body := `{"id":"` + askID + `","text":"private retry","accept_direct":true}`
		req := httptest.NewRequest(http.MethodPost, recordingAPIPrefix+"/"+httpContractID+"/just-me", strings.NewReader(body))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK && rec.Code != http.StatusAccepted {
			t.Fatalf("status = %d body=%s, want 200 or 202", rec.Code, rec.Body.String())
		}
		var resp struct {
			PrivateAsk docwriter.PrivateAsk `json:"private_ask"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if !resp.PrivateAsk.AskedAt.After(priorAskedAt) {
			t.Fatalf("private ask retry AskedAt = %v, want strictly after prior %v", resp.PrivateAsk.AskedAt, priorAskedAt)
		}

		// Stale settlement from prior attempt must be rejected by AskedAt CAS even if still pending.
		docs.mu.Lock()
		for i := range docs.live.PrivateAsks {
			if docs.live.PrivateAsks[i].ID == askID {
				docs.live.PrivateAsks[i].State = "pending"
			}
		}
		docs.mu.Unlock()
		_, casErr := app.updatePrivateAsk(context.Background(), httpContractID, askID, func(cur *docwriter.PrivateAsk) error {
			if !cur.AskedAt.Equal(priorAskedAt) {
				return docwriter.ErrLiveStale
			}
			cur.State, cur.Error = "failed", "interrupted"
			return nil
		})
		if casErr == nil {
			t.Fatal("stale private ask settlement clobbered active same-second retry")
		}
	})
}

func TestRapidAskRetryAskedAtStrictlyMonotonic(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		baseOffset := rapid.Int64Range(-10, 10).Draw(rt, "baseOffsetSec")
		prior := time.Now().UTC().Truncate(time.Second).Add(time.Duration(baseOffset) * time.Second)
		retries := rapid.IntRange(1, 8).Draw(rt, "retries")

		askID := "12345678-1234-4123-8123-123456789abc"
		docs := &fakeStateDocs{
			meta:           &docwriter.Meta{ID: docwriter.RecordID(httpContractID), Kind: "meeting", StartedAt: time.Now().Add(-time.Minute)},
			attendanceRole: "participant",
			live: docwriter.Live{Asks: []docwriter.LiveAsk{{
				ID: askID, QuestionSent: "prop retry", QuestionSource: "typed", State: "failed", Error: "model_unavailable",
				Sources: []docwriter.AskSource{}, AskedAt: prior,
			}}},
		}
		app := newAskTestApp(docs, nil)
		api := &recordingAPI{app: app}
		state, err := app.recordingState(context.Background(), httpContractID)
		if err != nil {
			rt.Fatalf("recordingState: %v", err)
		}

		seen := map[int64]bool{prior.UnixNano(): true}
		cur := prior
		for range retries {
			retryAsk, done, err := api.askStart(context.Background(), httpContractID, state, askBody{ID: askID, Question: "prop retry"}, "")
			if err != nil {
				rt.Fatalf("askStart retry: %v", err)
			}
			if done != nil {
				<-done
			}
			if !retryAsk.AskedAt.After(cur) {
				rt.Fatalf("retry AskedAt %v not strictly after previous %v", retryAsk.AskedAt, cur)
			}
			if seen[retryAsk.AskedAt.UnixNano()] {
				rt.Fatalf("retry reused AskedAt %v", retryAsk.AskedAt)
			}
			seen[retryAsk.AskedAt.UnixNano()] = true
			cur = retryAsk.AskedAt
		}
	})
}
