package screen

import (
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// Codex 0.167+ active-turn compact layouts put the model/path status row and
// "tab to queue message" (with or without warnings or agent hints) directly
// below the composer without a blank separator. These footer rows must not be
// misread as typed draft text, while genuine user drafts above them stay intact (#2133).
func TestReadCodexActiveTurnQueueFooter(t *testing.T) {
	footers := []struct {
		name   string
		footer string
	}{
		{
			name: "two_row_tab_to_queue",
			footer: "  GPT-6.1-Sol xhigh · ~/work/repo · main\n" +
				"  tab to queue message\n",
		},
		{
			name: "two_row_tab_to_queue_with_context_and_warning",
			footer: "  GPT-6.1-Sol xhigh · /work/repo · Fix composer\n" +
				"  tab to queue message · 92% context left                     ⚠ 1 warning · f2 to view\n",
		},
		{
			name: "two_row_agents_and_tab_to_queue",
			footer: "  GPT-6.1-Sol max · ~/work/repo\n" +
				"  ← for agents · tab to queue message\n",
		},
		{
			name: "wrapped_status_above_tab_to_queue",
			footer: "  GPT-6.1-Sol max Fast · /home/me/work/example-project · Read the integration\n" +
				"  plan · Main [default]\n" +
				"  tab to queue message\n",
		},
		{
			name:   "single_row_status_with_tab_to_queue",
			footer: "  GPT-6.1-Sol xhigh · ~/work/repo · tab to queue message\n",
		},
		{
			name: "two_row_enter_to_steer_and_tab_to_queue",
			footer: "  GPT-6.1-Sol xhigh · C:\\Users\\me\\repo\n" +
				"  enter to steer · tab to queue message\n",
		},
		{
			name:   "blank_line_separated_tab_to_queue",
			footer: "\n  tab to queue message\n",
		},
	}

	for _, f := range footers {
		for _, tc := range []struct {
			name     string
			composer string
			want     string
		}{
			{"empty_placeholder", "› Ask Codex to do anything\n", ""},
			{"empty_bare", "›\n", ""},
			{"empty_dim", "› \x1b[2mAsk Codex to do anything\x1b[0m\n", ""},
			{"typed", "› check the build\n", "check the build"},
			{"multiline", "› check the build\n  and keep my changes\n", "check the build\nand keep my changes"},
			{"pasted_chip_with_suffix", "› [Pasted Content 412 chars] #2\n", "[Pasted Content 412 chars] #2"},
			{"pasted_reply", "› <send_user_message_question_reply>\n  Red\n  </send_user_message_question_reply>\n", "<send_user_message_question_reply>\nRed\n</send_user_message_question_reply>"},
		} {
			t.Run(f.name+"/"+tc.name, func(t *testing.T) {
				s := ReadCodex("• Working (12s • esc to interrupt)\n\n" + tc.composer + f.footer)
				if s.View != CodexComposer || s.Draft != tc.want || !s.Working || !s.TabToQueue {
					t.Fatalf("view=%q draft=%q working=%v tabToQueue=%v, want view=%q draft=%q working=true tabToQueue=true",
						s.View, s.Draft, s.Working, s.TabToQueue, CodexComposer, tc.want)
				}
			})
		}
	}

	// Real drafts containing footer-like text must remain protected.
	protected := []struct {
		name           string
		screen         string
		want           string
		wantTabToQueue bool
	}{
		{
			name: "footer_like_inside_multiline_draft",
			screen: "› keep this text\n" +
				"  GPT-6.1-Sol xhigh · /work/repo\n" +
				"  tab to queue message\n" +
				"  and this final line\n" +
				"  GPT-6.1-Sol xhigh · ~/work/repo\n" +
				"  tab to queue message\n",
			want:           "keep this text\nGPT-6.1-Sol xhigh · /work/repo\ntab to queue message\nand this final line",
			wantTabToQueue: true,
		},
		{
			name: "tab_to_queue_without_status_row_stays_draft",
			screen: "› keep this text\n" +
				"  plan · Main [default]\n" +
				"  tab to queue message\n",
			want:           "keep this text\nplan · Main [default]\ntab to queue message",
			wantTabToQueue: false,
		},
		{
			name: "idle_footer_never_sets_tab_to_queue_from_draft_text",
			screen: "› note: press tab to queue message later\n" +
				"  GPT-6.1-Sol xhigh · C:\\Users\\me\\repo\n" +
				"  ? for shortcuts\n",
			want:           "note: press tab to queue message later",
			wantTabToQueue: false,
		},
	}
	for _, tc := range protected {
		t.Run(tc.name, func(t *testing.T) {
			s := ReadCodex("• Working (12s • esc to interrupt)\n\n" + tc.screen)
			if s.View != CodexComposer || s.Draft != tc.want || s.TabToQueue != tc.wantTabToQueue {
				t.Fatalf("view=%q draft=%q tabToQueue=%v, want view=%q draft=%q tabToQueue=%v",
					s.View, s.Draft, s.TabToQueue, CodexComposer, tc.want, tc.wantTabToQueue)
			}
			if !strings.Contains(s.Draft, "keep this text") && !strings.Contains(s.Draft, "note:") {
				t.Fatalf("lost draft text: %q", s.Draft)
			}
		})
	}
}

func TestReadCodexTabToQueueProperty(t *testing.T) {
	rule := strings.Repeat("─", 60) + "\n"
	rapid.Check(t, func(t *rapid.T) {
		draft := rapid.StringMatching(`[a-zA-Z0-9\p{Han}][a-zA-Z0-9\p{Han} ,.:;()]{0,40}`).Draw(t, "draft")
		draft = strings.TrimSpace(draft)
		if draft == "" || draft == CodexPlaceholder || draft == "Ask a follow-up question" {
			draft = "user draft text"
		}
		active := rapid.Bool().Draw(t, "active")
		ruled := rapid.Bool().Draw(t, "ruled")
		winPath := rapid.Bool().Draw(t, "winPath")
		includeHintInDraft := rapid.Bool().Draw(t, "includeHintInDraft")

		if includeHintInDraft {
			draft += " tab to queue message"
		}
		status := "  GPT-6.1-Sol xhigh · /work/repo\n"
		if winPath {
			status = "  GPT-6.1-Sol xhigh · C:\\Users\\me\\repo\n"
		}
		footerHint := "  ? for shortcuts\n"
		if active {
			footerHint = rapid.SampledFrom([]string{
				"  tab to queue message\n",
				"  ← for agents · tab to queue message\n",
				"  enter to steer · tab to queue message\n",
				"  tab to queue message · 92% context left\n",
			}).Draw(t, "activeHint")
		}

		var body string
		if ruled {
			body = rule + "› " + draft + "\n" + rule + status + footerHint
		} else {
			body = "› " + draft + "\n" + status + footerHint
		}
		s := ReadCodex(body)
		if s.View != CodexComposer {
			t.Fatalf("View = %q, want %q for screen:\n%s", s.View, CodexComposer, body)
		}
		if s.Draft != draft {
			t.Fatalf("Draft = %q, want %q for screen:\n%s", s.Draft, draft, body)
		}
		if s.TabToQueue != active {
			t.Fatalf("TabToQueue = %v, want %v for screen:\n%s", s.TabToQueue, active, body)
		}
		if active && !s.Working {
			t.Fatalf("Working = false with active tab-to-queue footer:\n%s", body)
		}
	})
}
