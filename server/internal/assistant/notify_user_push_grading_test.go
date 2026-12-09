//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/pushgrade"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// When push grading or an attention mode held a notify_user notice, the tool answer tells the model honestly that the
// user was not alerted and the notice will neither be re-pushed nor automatically added to the briefing.
func TestNotifyUserHeldNoticeTellsModelHonestly(t *testing.T) {
	for _, tc := range []struct {
		locale         string
		mustContain    []string
		mustNotContain []string
	}{
		{
			locale:         "zh-Hans",
			mustContain:    []string{"拦下", "不会补发", "也不会自动进简报"},
			mustNotContain: []string{"已转成简报", "会出现在「等你处理」和简报里"},
		},
		{
			locale:         "en",
			mustContain:    []string{"Held by push grading or attention mode", "not be re-pushed", "not automatically included in the briefing"},
			mustNotContain: []string{"Moved to the briefing", "appears in “Needs you” and the briefing"},
		},
		{
			locale:         "ja",
			mustContain:    []string{"保留されました", "再送信", "ブリーフィングへの自動掲載もされません"},
			mustNotContain: []string{"ブリーフィングに回しました", "ブリーフィングに表示され"},
		},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			f := newFakeHub().withMachine()
			f.ownModels = true
			f.hello.Locale = tc.locale
			f.notifyResult = NotifyResult{OK: true, Held: true, Reason: "ln_p1_held"}
			s := newTestService(t, f)

			out, err := runTool(s, "routine-conv", "notify_user", map[string]any{
				"title": "Scheduled run finished", "body": "The nightly report is ready.",
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tc.mustContain {
				if !strings.Contains(out, want) {
					t.Errorf("locale %s: answer = %q, want substring %q", tc.locale, out, want)
				}
			}
			for _, banned := range tc.mustNotContain {
				if strings.Contains(out, banned) {
					t.Errorf("locale %s: answer = %q still contains misleading copy %q", tc.locale, out, banned)
				}
			}
			// The tool leaves the level empty for the hub; the hub (in real ln mode) levels a non-main conversation's notice
			// P1 and records the intercept that produced this held answer.
			if len(f.pushes) != 1 || f.pushes[0].Level != "" {
				t.Fatalf("pushed = %+v, want the one notify_user push with its level left empty", f.pushes)
			}
		})
	}
}

// A push that actually went out answers as before, with no briefing wording.
func TestNotifyUserDeliveredAnswersSent(t *testing.T) {
	f := newFakeHub().withMachine()
	f.ownModels = true
	s := newTestService(t, f)

	out, err := runTool(s, "main-conv", "notify_user", map[string]any{
		"title": "Done", "body": "PR merged", "push_level": "P0",
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := i18n.T(s.lang(t.Context()), "assistant-notify.dispatched_notice"); out != want {
		t.Fatalf("answer = %q, want dispatched answer %q", out, want)
	}
	if len(f.pushes) != 1 || f.pushes[0].Level != assistantwire.LevelP0 {
		t.Fatalf("pushed = %+v, want the one explicit P0 push", f.pushes)
	}
}

// With no push_level named the tool must pass an empty level, not normalize it to P1: in ln mode the hub then levels
// it by conversation (the main conversation's ordinary notices still interrupt), and with ln mode off the hub derives
// P1 itself. Prefilling P1 here would make the hub's main-conversation rule unreachable (#7732).
func TestNotifyUserKeepsAnEmptyLevelForTheHub(t *testing.T) {
	f := newFakeHub().withMachine()
	f.ownModels = true
	s := newTestService(t, f)

	if _, err := runTool(s, "main-conv", "notify_user", map[string]any{
		"title": "Ready", "body": "The report is ready.",
	}); err != nil {
		t.Fatal(err)
	}
	if len(f.pushes) != 1 || f.pushes[0].Level != "" {
		t.Fatalf("pushed = %+v, want one notification whose level is left empty for the hub", f.pushes)
	}
}

// A notice the hub suppressed never interrupted the owner, so its turn stays background; one that went out promotes.
func TestNotifyUserPromotesOnlyWhenTheNoticeWentOut(t *testing.T) {
	for name, tc := range map[string]struct {
		res  NotifyResult
		want bool
	}{"held": {NotifyResult{OK: true, Held: true, Reason: "ln_p1_held"}, false},
		"muted":     {NotifyResult{OK: true, Reason: pushgrade.ReasonMuted}, false},
		"delivered": {NotifyResult{OK: true}, true}} {
		t.Run(name, func(t *testing.T) {
			f := newFakeHub().withMachine()
			f.ownModels, f.notifyResult = true, tc.res
			s := newTestService(t, f)
			if err := s.holdPushes(t.Context(), "main-conv"); err != nil {
				t.Fatal(err)
			}
			if _, err := runTool(s, "main-conv", "notify_user", map[string]any{"title": "Ready", "body": "Ready."}); err != nil {
				t.Fatal(err)
			}
			s.supervise.mu.Lock()
			defer s.supervise.mu.Unlock()
			if err := s.loadSupervisionHoldsLocked(t.Context()); err != nil || s.supervise.holds["main-conv"].Visible != tc.want {
				t.Fatalf("promoted = %v (err %v), want %v", s.supervise.holds["main-conv"].Visible, err, tc.want)
			}
		})
	}
}
