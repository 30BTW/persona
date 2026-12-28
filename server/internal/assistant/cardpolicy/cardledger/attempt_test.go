package cardledger

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

type attemptLog map[string][]assistantwire.CardAttempt

func (l attemptLog) AppendInteractionAttempt(ctx context.Context, key string, a assistantwire.CardAttempt) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	l[key] = append(l[key], a)
	return nil
}

func TestCardAttemptHistory(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	log := attemptLog{}
	for i, tc := range []struct {
		res          assistantwire.NotifyResult
		err          error
		status, code string
	}{
		{assistantwire.NotifyResult{}, context.DeadlineExceeded, "unknown", "timeout"},
		{assistantwire.NotifyResult{Queued: true}, nil, "queued", ""},
		{assistantwire.NotifyResult{Unknown: true}, nil, "unknown", "unconfirmed"},
		{assistantwire.NotifyResult{OK: true}, nil, "unknown", "unconfirmed"},
		{assistantwire.NotifyResult{Held: true, Reason: "secret_batch"}, nil, "held", "secret_batch"},
		{assistantwire.NotifyResult{Held: true, Reason: "private-sentinel"}, nil, "held", "policy"},
		{assistantwire.NotifyResult{Devices: devices(0), Reason: "filtered"}, nil, "dropped", "filtered"},
		{assistantwire.NotifyResult{Kept: 2}, nil, "buffered", ""},
		{assistantwire.NotifyResult{}, errors.New("private-sentinel"), "failed", "dispatch_failed"},
		{assistantwire.NotifyResult{Devices: devices(2), Kept: 1}, nil, "dispatched", ""},
	} {
		if err := Attempt(ctx, log, "first", "hub", tc.res, tc.err); err != nil {
			t.Fatal(err)
		}
		if len(log["first"]) != i+1 {
			t.Fatal("lost earlier attempts")
		}
		a := log["first"][i]
		if a.Status != tc.status || a.ErrorCode != tc.code || a.Channel != "hub" || a.At.IsZero() || a.Kept != tc.res.Kept {
			t.Errorf("attempt %d = %+v", i, a)
		}
	}
	if err := Attempt(ctx, log, "second", "outbox", assistantwire.NotifyResult{Devices: devices(1)}, nil); err != nil {
		t.Fatal(err)
	}
	if len(log["second"]) != 1 || log["second"][0].Devices != 1 || log["first"][0].ErrorCode != "timeout" {
		t.Fatal("mixed cards or replaced history")
	}
	raw, err := json.Marshal(log)
	if err != nil || strings.Contains(string(raw), "private-sentinel") {
		t.Fatal("raw error or reason persisted")
	}
}
