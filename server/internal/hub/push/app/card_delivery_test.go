package app_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/push/app"
)

type deliveryFixture struct {
	manager, key string
	rows         []assistantwire.CardAttempt
}

func (s *deliveryFixture) AppendCardDelivery(_ context.Context, manager, key string, a assistantwire.CardAttempt) error {
	s.manager, s.key = manager, key
	s.rows = append(s.rows, a)
	return nil
}

func (s *deliveryFixture) AddCardDeliveries(_ context.Context, manager string, cards []assistantwire.CardMetadata) error {
	if manager != s.manager {
		return errors.New("private-sentinel")
	}
	for i := range cards {
		if cards[i].Occurrence() == s.key {
			cards[i].Attempts = append(cards[i].Attempts, s.rows...)
		}
	}
	return nil
}

func TestCardDeliveryRetryAndMetadata(t *testing.T) {
	f := &deliveryFixture{}
	now := time.Unix(0, 1).UTC()
	key := (assistantwire.CardMetadata{ID: "card", CreatedAt: now}).Occurrence()
	writer := app.NewCardWriter(f, app.WriteGate{}, t.Logf)
	log := writer.Log("owner", key)
	statuses := []int{503, 0, 200}
	tries, changed := app.Retry([]time.Duration{1, 2, 3}, time.Second, now, func() time.Time { return now }, func(d time.Duration) { now = now.Add(d) }, func() bool { return true }, func() bool {
		status := statuses[0]
		statuses = statuses[1:]
		log.Response("apns", status)
		return status != 200
	})
	log.Response("relay", 410)
	log.Response("web_push", 201)
	ws := log.Sockets()
	ws.Queued(false)
	ws.Queued(true)
	ws.Buffered()
	ws.Save()
	if err := writer.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if tries != 3 || changed || len(f.rows) < 3 || f.rows[0].ErrorCode != "http_503" || f.rows[1].Status != "unknown" || f.rows[2].Status != "accepted" {
		t.Fatalf("lost retries: %+v", f.rows)
	}
	if len(f.rows) != 8 || f.rows[3].ErrorCode != "http_410" || f.rows[4].Status != "accepted" || f.rows[6].ErrorCode != "queue_full" {
		t.Fatalf("transport results: %+v", f.rows)
	}
	for _, a := range f.rows {
		if a.At.IsZero() || a.Channel == "" {
			t.Fatalf("missing metadata: %+v", a)
		}
	}
	body := []byte(`{"interactions":[{"id":"card","created_at":"1970-01-01T00:00:00.000000001Z","kind":"permission","status":"pending","summary":"private-sentinel","prompt":"private-sentinel","tool_input":{"password":"private-sentinel"},"questions":[{"body":"private-sentinel"}],"resolution":{"values":{"field":"private-sentinel"}},"fields":[{"secret":true}],"attempts":[{"channel":"hub","status":"dispatched","token":"private-sentinel","reason":"private-sentinel"}]}],"credentials":"private-sentinel"}`)
	rec := httptest.NewRecorder()
	app.WriteCardMetadata(t.Context(), rec, f, "owner", assistantwire.HTTPResponse{Status: http.StatusOK, Body: body})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "http_410") || !strings.Contains(rec.Body.String(), "dispatched") {
		t.Fatal("missing dispatch or delivery history")
	}
	for _, forbidden := range []string{"private-sentinel", "credentials", "resolution", "password", "fields", "secret", "values", "tool_input", "prompt", "questions", "summary", "token", "reason", "body"} {
		if strings.Contains(rec.Body.String(), forbidden) {
			t.Errorf("returned forbidden data: %s", forbidden)
		}
	}
	for _, status := range []int{200, 500} {
		rec = httptest.NewRecorder()
		app.WriteCardMetadata(t.Context(), rec, f, "other", assistantwire.HTTPResponse{Status: status, Body: body})
		if rec.Code < 400 || rec.Body.Len() != 0 {
			t.Fatal("manager error or another owner's attempts returned")
		}
	}
}

func TestCardDeliveryRetryBudget(t *testing.T) {
	now := time.Unix(0, 0)
	for _, tc := range []struct {
		budget  time.Duration
		changed bool
	}{{time.Second, false}, {0, true}} {
		tries, changed := app.Retry([]time.Duration{2 * time.Second}, tc.budget, now, func() time.Time { return now }, func(time.Duration) {}, func() bool { return false }, func() bool { return true })
		if tries != 1 || changed != tc.changed {
			t.Fatal("retried beyond budget or after registration changed")
		}
	}
}
