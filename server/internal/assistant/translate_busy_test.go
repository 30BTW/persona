package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// translateBusyAnswer is a relay's answer for an account at its concurrency limit: the connection is held as busy.
const translateBusyAnswer = `{"error":{"type":"service_unavailable","code":"account_concurrency_full","message":"account concurrency is full"}}`

// busyTranslateModel is a translation model whose first busy answers are busy, then reply; sent counts the requests.
func busyTranslateModel(t *testing.T, h *inboxHub, busy int32, reply string) (sent *atomic.Int32) {
	t.Helper()
	sent = &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sent.Add(1) <= busy {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(translateBusyAnswer))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]any{"type": "text", "text": reply}}})
	}))
	t.Cleanup(srv.Close)
	h.in.mu.Lock()
	h.in.models[models.PurposeTranslate] = modelAt(t, srv.URL)
	h.in.mu.Unlock()
	return sent
}

// A busy answer holds the translation model's connection for a few seconds (ai/limit.go). Someone who clicked
// Translate then got 502 internal with the pause's raw words, which every client shows as its generic "try again
// later" (#20110). A translation someone waits for now sits out a short pause and is sent once more, on each route.
func TestTranslateWaitsOutAShortBusyPause(t *testing.T) {
	ai.SetBusyPauseForTest(t, 50*time.Millisecond)
	for _, c := range []struct{ path, body, reply, field, want string }{
		{"/api/v1/translate/message", translateReplyRequest, `{"texts":["你好"]}`, "text", "你好"},
		{"/api/v1/translate", `{"texts":["Hello"],"target":"zh-Hans"}`, `{"texts":["你好"]}`, "texts", "[你好]"},
		{"/api/v1/translate/mail", `{"account_id":"a","uid":7,"target":"zh-Hans"}`, `{"subject":"设计评审能改期吗？","text":"你好"}`, "subject", "设计评审能改期吗？"},
	} {
		h, _, _, _ := translateHub(t)
		sent := busyTranslateModel(t, h, 1, c.reply)
		status, body := serveJSON(t, h.Service, "POST", c.path, "en", c.body)
		got := body[c.field]
		if list, ok := got.([]any); ok && len(list) == 1 {
			got = "[" + list[0].(string) + "]"
		}
		if status != http.StatusOK || got != c.want || sent.Load() != 2 {
			t.Fatalf("%s: %d %v after %d request(s); want the translation once the pause is over", c.path, status, body, sent.Load())
		}
	}
}

// Still busy after the pause, or a pause too long to sit out: 429 model_busy with Retry-After, the pause left, and a
// sentence in the reader's language, not 502. A pause too long to sit out is not waited for at all.
func TestTranslateSaysTheModelIsBusy(t *testing.T) {
	for _, c := range []struct {
		name       string
		pause      time.Duration
		sent       int32
		retryAfter [2]int // the least and most seconds Retry-After may say
		words      string
	}{
		{"still busy after a short pause", 50 * time.Millisecond, 2, [2]int{1, 1}, i18n.T(i18n.Ja, "inbox-errors.translation_busy")},
		{"a pause of seconds", 30 * time.Second, 1, [2]int{25, 30}, i18n.T(i18n.Ja, "inbox-errors.translation_busy")},
		{"a pause of minutes", 2 * time.Minute, 1, [2]int{116, 120},
			i18n.T(i18n.Ja, "inbox-errors.translation_busy_minutes", i18n.Args{"minutes": 2})},
	} {
		t.Run(c.name, func(t *testing.T) {
			ai.SetBusyPauseForTest(t, c.pause)
			h, _, _, _ := translateHub(t)
			var logs logBuffer
			h.Service.logf = logs.logf
			sent := busyTranslateModel(t, h, 1<<20, "")
			res, err := serveHTTP(context.Background(), h.Service, assistantwire.HTTPRequest{Method: "POST", Path: "/api/v1/translate/message",
				Header: map[string][]string{"Accept-Language": {"ja"}}, Body: []byte(translateReplyRequest)}, h.Service.lang)
			if err != nil {
				t.Fatal(err)
			}
			var body map[string]any
			_ = json.Unmarshal(res.Body, &body)
			if res.Status != http.StatusTooManyRequests || body["code"] != codeModelBusy || body["error"] != c.words {
				t.Fatalf("%d %v; want 429 model_busy in Japanese", res.Status, body)
			}
			retry, _ := strconv.Atoi(http.Header(res.Header).Get("Retry-After"))
			if retry < c.retryAfter[0] || retry > c.retryAfter[1] {
				t.Errorf("Retry-After %q, want %d–%d seconds", http.Header(res.Header).Get("Retry-After"), c.retryAfter[0], c.retryAfter[1])
			}
			if sent.Load() != c.sent {
				t.Errorf("%d request(s) sent, want %d", sent.Load(), c.sent)
			}
			if got := logs.String(); !strings.Contains(got, "translate: message: model_busy: ") || strings.Contains(got, "Hello there") {
				t.Errorf("the log does not say why, or holds the text:\n%s", got)
			}
		})
	}
}

// The wait never outlasts the request: a deadline before the pause ends, or a request already given up, answers at
// once with the busy pause; a used-up quota is never waited for.
func TestTranslateWaitEndsWithTheRequest(t *testing.T) {
	s := newServiceOn(t, newFakeHub().withMachine(), &memStore{})
	busy := &ai.PausedError{Pause: ai.Pause{Reason: ai.ReasonBusy, Until: time.Now().Add(5 * time.Second)}}
	quota := &ai.PausedError{Pause: ai.Pause{Reason: ai.ReasonQuota, Until: time.Now().Add(5 * time.Second)}}
	deadline, cancelDeadline := context.WithTimeout(context.Background(), time.Second)
	defer cancelDeadline()
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	for _, c := range []struct {
		name string
		ctx  context.Context
		err  error
	}{
		{"a deadline before the pause ends", deadline, busy},
		{"a request already given up", gone, busy},
		{"a used-up quota", context.Background(), quota},
	} {
		runs := 0
		_, err := translateWaitingOut(c.ctx, s, "message", func() (string, error) {
			runs++
			return "", c.err
		})
		if runs != 1 || !errors.Is(err, c.err) {
			t.Errorf("%s: %d run(s), %v; want one run and its pause", c.name, runs, err)
		}
	}
}
