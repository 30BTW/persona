package devices

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// TestFailedTellStateTranslated ensures a terminal failed tell never renders
// the raw "tell.state.failed" key in the list or detail view.
func TestFailedTellStateTranslated(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		if translations[lang]["tell.state.failed"] == "" {
			t.Fatalf("tell.state.failed missing for %s", lang)
		}
		if got := tr(lang, "tell.state.failed"); got == "tell.state.failed" {
			t.Fatalf("fallback returned the raw key for %s", lang)
		}
	}
}

// Words that may have arrived are not called undelivered, which would have the owner say them again. Every other
// failure keeps its row and its reason.
func TestUnconfirmedTellDetail(t *testing.T) {
	env := newTestEnv(t, nil)
	for reason, unconfirmed := range map[string]bool{tellFailureUnknown: true, tellFailureAttempts: false, tellFailureExpired: false} {
		tell := seedTell(t, env, "client-"+reason, TellReceived)
		if _, err := env.store.MarkTellFailed(t.Context(), tell.ID, reason, testNow); err != nil {
			t.Fatal(err)
		}
		for lang, want := range map[string]string{"en": "Not confirmed as delivered", "zh-Hans": "未确认是否送达", "ja": "配信を確認できません"} {
			var view wire.View
			env.devices.renderTellDetail(t.Context(), &view, tell.ID, lang, time.UTC)
			if !unconfirmed {
				want = tr(lang, "tell.not_delivered")
			}
			delivered := ""
			for _, item := range view.Sections[0].Items {
				if item.Key == "tell-detail-delivered" {
					delivered = item.Value
				}
			}
			if delivered != want || strings.Contains(viewText(&view), reason) == unconfirmed {
				t.Errorf("%s in %s: delivered %q, want %q; page %s", reason, lang, delivered, want, viewText(&view))
			}
		}
	}
}
