package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCoverageUpdatesStatusAtEveryReadBoundary(t *testing.T) {
	for _, tc := range []struct {
		code  int
		state string
	}{
		{401, "not_signed_in"}, {403, "not_signed_in"}, {429, "rate_limited"}, {404, "error"}, {502, "error"},
	} {
		for _, step := range []int{1, 2, 3, 4, 5, 6, 7} {
			t.Run(fmt.Sprintf("%d-at-%d", tc.code, step), func(t *testing.T) {
				data := coverageData([]map[string]any{}, []map[string]any{})
				a, calls := coverageFixture(t, func(seq int, id, cursor string, details bool) any {
					if seq == step {
						return tc.code
					}
					return data(seq, id, cursor, details)
				})
				a.lastOK = time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
				last := a.lastOK
				if result, err := callCoverageForTest(t.Context(), a, ""); err == nil || result != "" {
					t.Fatal("did not stop on failure")
				}
				status := a.status()
				if status["state"] != tc.state || status["last_sync"] != last || calls.Load() != int32(step) {
					t.Fatal(status, calls.Load())
				}
				if strings.Contains(fmt.Sprint(status), "private") || strings.Contains(fmt.Sprint(status), testToken) {
					t.Fatal("provider content in status")
				}
			})
		}
	}
}

func TestCoverageRefreshesLastSyncOnlyAfterBothAlbums(t *testing.T) {
	var ready atomic.Bool
	data := coverageData([]map[string]any{}, []map[string]any{})
	var clientApp *app
	a, calls := coverageFixture(t, func(seq int, id, cursor string, meta bool) any {
		if !ready.Load() {
			return 429
		}
		if clientApp.status()["state"] != "rate_limited" {
			t.Error("a partial read cleared the previous failure")
		}
		return data(seq, id, cursor, meta)
	})
	clientApp = a
	if text, err := callCoverageForTest(t.Context(), a, ""); err == nil || text != "" {
		t.Fatal("expected rate limit")
	}
	ready.Store(true)
	if status := a.status(); status["state"] != "rate_limited" || status["last_sync"] != nil {
		t.Fatal(status)
	}
	if result, err := callCoverageForTest(t.Context(), a, ""); err != nil || result == "" {
		t.Fatal(err)
	}
	if status := a.status(); status["state"] != "ok" || status["last_sync"] == nil || status["error"] != nil || calls.Load() != 8 {
		t.Fatal(status, calls.Load())
	}
}

func TestCoverageInvalidOrInterruptedRequestCannotReplaceConnectionStatus(t *testing.T) {
	a, calls := coverageFixture(t, coverageData([]map[string]any{}, []map[string]any{}))
	a.lastErr = errToken
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if out, err := callCoverageForTest(ctx, a, ""); out != "" || !errors.Is(err, context.Canceled) {
		t.Fatal(out, err)
	}
	if _, err := callCoverageForTest(t.Context(), a, `,"time_zone":"Invalid/Location"`); err == nil {
		t.Fatal("accepted invalid time zone")
	}
	if calls.Load() != 0 || a.status()["state"] != "not_signed_in" {
		t.Fatal(a.status())
	}
}

func TestCoverageRotatedCredentialsKeepNewerStatus(t *testing.T) {
	data := coverageData([]map[string]any{}, []map[string]any{})
	var active *app
	a, _ := coverageFixture(t, func(step int, id, cursor string, details bool) any {
		if step == 4 {
			active.install(newClient("", ""), nil, nil)
			return 403
		}
		return data(step, id, cursor, details)
	})
	active = a
	if result, err := callCoverageForTest(t.Context(), a, ""); result != "" || err == nil {
		t.Fatal("published old result")
	}
	if got := a.status(); got["state"] != "not_configured" || got["error"] != nil || got["last_sync"] != nil {
		t.Fatal(got)
	}
}
