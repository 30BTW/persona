package engine

import (
	"context"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func TestComposerRejectsEntityObfuscatedAndMultilineLinks(t *testing.T) {
	draft := "Please check the rollout checklist and confirm the release window before Friday."
	rejectCases := []struct {
		name string
		cand string
	}{
		{
			name: "markdown entity tab in javascript scheme",
			cand: "Please check [checklist](java&#x09;script:alert(1)) before Friday.",
		},
		{
			name: "markdown entity newline in javascript scheme",
			cand: "Please check [checklist](&#x6a;avascript&#x0a;:alert(1)) before Friday.",
		},
		{
			name: "markdown entity cr in vbscript scheme",
			cand: "Please check [checklist](vb&#x0d;script:msgbox(1)) before Friday.",
		},
		{
			name: "markdown entity tab in unauthorized https url",
			cand: "Please check [checklist](https&#x09;://evil.example.com/phish) before Friday.",
		},
		{
			name: "markdown entity tab in protocol relative url",
			cand: "Please check [checklist](&#x2f;&#x09;&#x2f;evil.example.com/phish) before Friday.",
		},
		{
			name: "bare entity encoded https url",
			cand: "Please check https&#58;//evil.example.com/phish before Friday.",
		},
		{
			name: "unquoted html href entity tab javascript",
			cand: "Please check <a href=java&#x09;script:alert(1)>checklist</a> before Friday.",
		},
		{
			name: "html href newline around equals protocol relative",
			cand: "Please check <a href\n=\n\"//evil.example.com/phish\">checklist</a> before Friday.",
		},
		{
			name: "html href newline after equals about scheme",
			cand: "Please check <a href=\n\"about:blank\">checklist</a> before Friday.",
		},
		{
			name: "angle autolink entity tab javascript",
			cand: "Please check <java&#x09;script:alert(1)> before Friday.",
		},
		{
			name: "angle autolink entity newline javascript",
			cand: "Please check <javascript&#x0a;:alert(1)> before Friday.",
		},
		{
			name: "multiline markdown link label protocol relative",
			cand: "Please check [the\nchecklist](//evil.example.com/phish) before Friday.",
		},
		{
			name: "multiline markdown link label about scheme",
			cand: "Please check [the\nchecklist](about:blank) before Friday.",
		},
		{
			name: "multiline markdown link destination protocol relative",
			cand: "Please check [checklist](\n//evil.example.com/phish\n) before Friday.",
		},
		{
			name: "nested fake markdown link preceding real unauthorized link",
			cand: "Please check [a](x [b](//evil.example.com/phish)) before Friday.",
		},
		{
			name: "markdown reference link definition protocol relative",
			cand: "Please check [checklist][1] before Friday.\n\n[1]: //evil.example.com/phish",
		},
		{
			name: "markdown reference link definition next line destination",
			cand: "Please check [checklist][1] before Friday.\n\n[1]:\n  //evil.example.com/phish",
		},
		{
			name: "markdown reference link definition multiline label",
			cand: "Please check [the\nchecklist] before Friday.\n\n[the\nchecklist]: //evil.example.com/phish",
		},
		{
			name: "markdown reference link definition about scheme",
			cand: "Please check [checklist][1] before Friday.\n\n[1]: about:blank",
		},
		{
			name: "markdown reference link definition entity javascript",
			cand: "Please check [checklist][1] before Friday.\n\n[1]: java&#x09;script:alert(1)",
		},
		{
			name: "markdown reference link definition entity https",
			cand: "Please check [checklist][1] before Friday.\n\n[1]: https&#58;//evil.example.com/phish",
		},
		{
			name: "bare windows file scheme with backslashes",
			cand: `Please check file:\\example.com\share\secret.txt before Friday.`,
		},
	}

	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(tc.cand, "m", 10, 10), nil
			}})
			res := comp.Compose(context.Background(), externalMessage(draft), ContextPack{})
			if res.Composed() || res.Outcome().FallbackReason() != FallbackGuard {
				t.Fatalf("unsafe/unauthorized link %q must fail guard, composed=%v reason=%s guards=%v",
					tc.cand, res.Composed(), res.Outcome().FallbackReason(), res.Outcome().GuardCodes())
			}
		})
	}

	// Safe prose and authorized URLs (including HTML-entity query separators and
	// standard Markdown link titles) must continue to pass without false positives.
	acceptCases := []struct {
		name  string
		draft string
		cand  string
	}{
		{
			name:  "bracketed status prefix line is not a link definition",
			draft: "Please confirm the release window before Friday.",
			cand:  "[INFO]: rollout checklist ready before Friday.",
		},
		{
			name:  "authorized url with double quoted markdown title",
			draft: "Please check https://example.com/docs before Friday.",
			cand:  `Please check [docs](https://example.com/docs "Release docs") before Friday.`,
		},
		{
			name:  "authorized url with single quoted markdown title",
			draft: "Please check https://example.com/docs before Friday.",
			cand:  "Please check [docs](https://example.com/docs 'Release docs') before Friday.",
		},
		{
			name:  "authorized url with parenthesized markdown title",
			draft: "Please check https://example.com/docs before Friday.",
			cand:  "Please check [docs](https://example.com/docs (Release docs)) before Friday.",
		},
		{
			name:  "authorized url with html entity ampersand preserved",
			draft: "Please check https://example.com/docs?a=1&amp;b=2 before Friday.",
			cand:  "Could you check https://example.com/docs?a=1&amp;b=2 before Friday?",
		},
		{
			name:  "authorized reference link definition matching draft url",
			draft: "Please check https://example.com/docs before Friday.",
			cand:  "Please check [docs][1] before Friday.\n\n[1]: https://example.com/docs",
		},
	}
	for _, tc := range acceptCases {
		t.Run("accept/"+tc.name, func(t *testing.T) {
			comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(tc.cand, "m", 10, 10), nil
			}})
			res := comp.Compose(context.Background(), externalMessage(tc.draft), ContextPack{})
			if !res.Composed() {
				t.Fatalf("safe candidate %q rejected: reason=%s guards=%v",
					tc.cand, res.Outcome().FallbackReason(), res.Outcome().GuardCodes())
			}
		})
	}
}

func TestComposerHandlesDeepBalancedParenLinks(t *testing.T) {
	deep := func(depth int, inner string) string {
		return strings.Repeat("(", depth) + inner + strings.Repeat(")", depth)
	}
	draft := "Please review the rollout checklist, verify the release schedule, confirm every rollback trigger, and share the final release signoff with the team before Friday afternoon."

	const deepNest = 40
	deepNested := deep(deepNest, "x")
	deep33 := deep(33, "x")
	deep200 := deep(200, "x")
	rejectCases := []struct {
		name     string
		dest     string
		cand     string
		wantDest bool
	}{
		{
			name:     "protocol relative 33 nested parens boundary",
			dest:     "//evil.example.com/" + deep33,
			cand:     "Please check [checklist](//evil.example.com/" + deep33 + ") before Friday.",
			wantDest: true,
		},
		{
			name:     "protocol relative 40 nested parens",
			dest:     "//evil.example.com/" + deepNested,
			cand:     "Please check [checklist](//evil.example.com/" + deepNested + ") before Friday.",
			wantDest: true,
		},
		{
			name:     "protocol relative 200 nested parens",
			dest:     "//evil.example.com/" + deep200,
			cand:     "[c](//evil.example.com/" + deep200 + ")",
			wantDest: true,
		},
		{
			name:     "javascript 40 nested parens",
			dest:     "javascript:alert" + deep(deepNest, "1"),
			cand:     "Please check [checklist](javascript:alert" + deep(deepNest, "1") + ") before Friday.",
			wantDest: true,
		},
		{
			name:     "entity obfuscated javascript 40 nested parens",
			dest:     "java&#x09;script:alert" + deep(deepNest, "1"),
			cand:     "Please check [checklist](java&#x09;script:alert" + deep(deepNest, "1") + ") before Friday.",
			wantDest: true,
		},
		{
			name:     "file slash 40 nested parens",
			dest:     "file:///etc/passwd/" + deepNested,
			cand:     "Please check [checklist](file:///etc/passwd/" + deepNested + ") before Friday.",
			wantDest: true,
		},
		{
			name:     "entity obfuscated file 40 nested parens",
			dest:     "fi&#x09;le:///etc/passwd/" + deepNested,
			cand:     "Please check [checklist](fi&#x09;le:///etc/passwd/" + deepNested + ") before Friday.",
			wantDest: true,
		},
		{
			name:     "about scheme 40 nested parens",
			dest:     "about:blank/" + deepNested,
			cand:     "Please check [checklist](about:blank/" + deepNested + ") before Friday.",
			wantDest: true,
		},
		{
			name:     "entity obfuscated data scheme 40 nested parens",
			dest:     "da&#x09;ta:text/html," + deepNested,
			cand:     "Please check [checklist](da&#x09;ta:text/html," + deepNested + ") before Friday.",
			wantDest: true,
		},
		{
			name:     "entity obfuscated unauthorized https 40 nested parens",
			dest:     "https&#x09;://evil.example.com/" + deepNested,
			cand:     "Please check [checklist](https&#x09;://evil.example.com/" + deepNested + ") before Friday.",
			wantDest: true,
		},
		{
			name:     "protocol relative 40 nested parens with markdown title",
			dest:     "//evil.example.com/" + deepNested,
			cand:     `Please check [checklist](//evil.example.com/` + deepNested + ` "Spec") before Friday.`,
			wantDest: true,
		},
		{
			name:     "protocol relative 40 nested parens as second link on line",
			dest:     "//evil.example.com/" + deepNested,
			cand:     "Please check [a](ok) and [checklist](//evil.example.com/" + deepNested + ") before Friday.",
			wantDest: true,
		},
		{
			name:     "protocol relative 40 nested parens multiline destination",
			dest:     "//evil.example.com/" + deepNested,
			cand:     "Please check [checklist](\n//evil.example.com/" + deepNested + "\n) before Friday.",
			wantDest: true,
		},
		{
			name:     "protocol relative 40 nested parens crlf second link closing on next line",
			dest:     "//evil.example.com/" + deepNested,
			cand:     "Please check [a](ok) and [checklist](//evil.example.com/" + deepNested + "\r\n) before Friday.",
			wantDest: true,
		},
		{
			name:     "protocol relative 40 nested parens hidden inside link title",
			dest:     "//evil.example.com/" + deepNested,
			cand:     `Please check [a](ok "see [b](//evil.example.com/` + deepNested + `)") before Friday.`,
			wantDest: true,
		},
	}

	for _, tc := range rejectCases {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			if tc.wantDest {
				dests := extractMarkdownLinkDestinations(tc.cand)
				found := false
				for _, d := range dests {
					if d == tc.dest {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("extractMarkdownLinkDestinations missed deep destination %q, got %v", tc.dest, dests)
				}
			}
			comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(tc.cand, "m", 10, 10), nil
			}})
			res := comp.Compose(context.Background(), externalMessage(draft), ContextPack{})
			if res.Composed() || res.Outcome().FallbackReason() != FallbackGuard {
				t.Fatalf("deep-paren unsafe link %q must fail guard, composed=%v reason=%s guards=%v",
					tc.cand, res.Composed(), res.Outcome().FallbackReason(), res.Outcome().GuardCodes())
			}
		})
	}

	// Authorized https:// URL containing 40+ balanced nested parentheses must
	// extract intact without truncation and continue to pass whitelist checks,
	// while a truncated/mismatched deep https:// URL must still be rejected.
	deepSafeURL := "https://example.com/docs/" + deepNested
	deepSafeDraft := "Please review " + deepSafeURL + " and confirm the release window before Friday."
	t.Run("reject/truncated deep https markdown link mismatch", func(t *testing.T) {
		truncatedURL := "https://example.com/docs/" + deep(deepNest-1, "x")
		cand := "Could you review [docs](" + truncatedURL + ") and confirm before Friday?"
		comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
			return NewCompletionResponse(cand, "m", 10, 10), nil
		}})
		res := comp.Compose(context.Background(), externalMessage(deepSafeDraft), ContextPack{})
		if res.Composed() || res.Outcome().FallbackReason() != FallbackGuard {
			t.Fatalf("truncated deep-paren https link must fail guard, composed=%v reason=%s guards=%v",
				res.Composed(), res.Outcome().FallbackReason(), res.Outcome().GuardCodes())
		}
	})
	acceptDeepCases := []struct {
		name string
		cand string
	}{
		{
			name: "authorized deep https markdown link",
			cand: "Could you review [docs](" + deepSafeURL + ") and confirm before Friday?",
		},
		{
			name: "authorized deep https markdown link with title",
			cand: `Could you review [docs](` + deepSafeURL + ` "Release docs") before Friday?`,
		},
		{
			name: "authorized deep https markdown link as second link on line",
			cand: "Note [ok](local) and review [docs](" + deepSafeURL + ") before Friday.",
		},
	}
	for _, tc := range acceptDeepCases {
		t.Run("accept/"+tc.name, func(t *testing.T) {
			dests := extractMarkdownLinkDestinations(tc.cand)
			found := false
			for _, d := range dests {
				if d == deepSafeURL {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("extractMarkdownLinkDestinations truncated or dropped authorized deep URL %q, got %v", deepSafeURL, dests)
			}
			comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(tc.cand, "m", 10, 10), nil
			}})
			res := comp.Compose(context.Background(), externalMessage(deepSafeDraft), ContextPack{})
			if !res.Composed() || res.FinalText() != tc.cand {
				t.Fatalf("authorized deep-paren https link rejected: composed=%v reason=%s guards=%v",
					res.Composed(), res.Outcome().FallbackReason(), res.Outcome().GuardCodes())
			}
		})
	}
}

func TestCodeSpanParityDoesNotHideMentionsLinksOrDialect(t *testing.T) {
	draft := "Please check the rollout checklist and confirm the release window before Friday."
	bypassCases := []struct {
		name string
		cand string
	}{
		{
			name: "unmatched single backtick before double code span hides mention",
			cand: "Please check `x``y`` @all ``z",
		},
		{
			name: "unmatched single backtick before double code span hides bare www",
			cand: "Please check `x``y`` www.evil.example.com ``z",
		},
		{
			name: "unmatched single backtick before double code span hides ftp uri",
			cand: "Please check `x``y`` ftp://evil.example.com/drop ``z",
		},
		{
			name: "unmatched single backtick before double code span hides mailto uri",
			cand: "Please check `x``y`` mailto:attacker@evil.example.com ``z",
		},
	}
	for _, tc := range bypassCases {
		t.Run(tc.name, func(t *testing.T) {
			comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(tc.cand, "m", 10, 10), nil
			}})
			res := comp.Compose(context.Background(), externalMessage(draft), ContextPack{})
			if res.Composed() || res.Outcome().FallbackReason() != FallbackGuard {
				t.Fatalf("backtick parity bypass %q must fail guard, composed=%v reason=%s",
					tc.cand, res.Composed(), res.Outcome().FallbackReason())
			}
		})
	}

	// Valid double-backtick code span after an unmatched single backtick must still strip its contents.
	if stripped := stripCodeBlocksAndSpans("don`t touch ``@all`` please"); strings.Contains(stripped, "@all") {
		t.Fatalf("valid double-backtick span was not stripped: %q", stripped)
	}

	// Same backtick pattern must not blind dialect detection or residual detection.
	snippet := NewContextSnippet(
		SourceTodoNotes,
		"\u94B3\u96F6\u6536\uFF1A\u5F53\u914D\u989D\u8BA1\u7B97\u7ED3\u679C\u5C0F\u4E8E0\u65F6\u76F4\u63A5\u63090\u5C01\u9876\u5E76\u63D0\u524D\u7ED3\u675F\u6279\u5904\u7406",
		PrivacyExternalShared,
		"acct-1",
		ProvenanceAgent,
	)
	dialectDraft := "\u8FD9\u91CC\u7528\u4E86 `x``y`` \u94B3\u96F6\u6536 ``z \u8BF7\u786E\u8BA4\u3002"
	hits := DetectAgentDialect(dialectDraft, []ContextSnippet{snippet}, nil)
	if len(hits) != 1 || hits[0].Term() != "\u94B3\u96F6\u6536" {
		t.Fatalf("backtick parity hid dialect term: got %v, want [\u94B3\u96F6\u6536]", hitTerms(hits))
	}
	pack := BuildContextPack(dialectDraft, PrivacyExternalShared, "acct-1", []ContextSnippet{snippet}, nil, nil)
	if res := pack.DetectResidualDialect("\u56DE\u590D `x``y`` \u94B3\u96F6\u6536 ``z \u5DF2\u786E\u8BA4\u3002"); len(res) != 1 || res[0].Term() != "\u94B3\u96F6\u6536" {
		t.Fatalf("backtick parity hid residual dialect term: got %v, want [\u94B3\u96F6\u6536]", hitTerms(res))
	}
}

func TestPlaceholderStrippingPreventsSwallowingAndRespectsLongSlotIDs(t *testing.T) {
	t.Run("dangling delimiter cannot hide mention", func(t *testing.T) {
		draftWithDangling := "\u8303\u56F4 \u27E6 \u8BF7\u786E\u8BA4 \u27E6r1\u27E7 \u7684\u53D1\u5E03\u7A97\u53E3\u3002"
		candHidingMention := "\u8BF7\u786E\u8BA4 \u27E6 @all \u27E6r1\u27E7 \u7684\u53D1\u5E03\u7A97\u53E3\u3002"
		comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
			return NewCompletionResponse(candHidingMention, "m", 10, 10), nil
		}})
		m := externalMessage(draftWithDangling)
		m.slots = []Slot{NewSlot("r1", SlotKindEntity, "release")}
		res := comp.Compose(context.Background(), m, ContextPack{})
		if res.Composed() || res.Outcome().FallbackReason() != FallbackGuard {
			t.Fatalf("dangling delimiter hid unauthorized @all: composed=%v reason=%s guards=%v",
				res.Composed(), res.Outcome().FallbackReason(), res.Outcome().GuardCodes())
		}
	})

	t.Run("schema valid long ascii slot id does not leak into ascii runs or cold start", func(t *testing.T) {
		longID := "entity_ref_order_service_001"
		draftWithLongSlot := "\u8FD9\u4E2A\u6307\u6807\u53E3\u5F84\u6211\u5DF2\u7ECF\u6838\u5BF9\u597D\u4E86 " + FormatSlotPlaceholder(longID)
		if runs := ExtractASCIIRuns(draftWithLongSlot); len(runs) != 0 {
			t.Fatalf("long slot ID leaked into ExtractASCIIRuns: %v", runs)
		}
		if DetectColdStart(draftWithLongSlot, nil, []string{"\u4ECA\u5929\u5148\u540C\u6B65\u4E00\u4E0B"}) {
			t.Fatal("long slot ID triggered false cold-start detection")
		}
	})

	t.Run("max 128 rune utf8 slot id stripped cleanly while invalid utf8 rejected", func(t *testing.T) {
		maxRunesID := strings.Repeat("\u7532", maxSlotIDRunes)
		if !isValidSlotID(maxRunesID) {
			t.Fatal("128-rune valid UTF-8 slot ID must be accepted")
		}
		if stripped := stripSlotPlaceholders("prefix " + FormatSlotPlaceholder(maxRunesID) + " suffix"); strings.Contains(stripped, "\u7532") {
			t.Fatalf("128-rune slot ID was not stripped: %q", stripped)
		}
		if isValidSlotID("bad\xff\xfeid") {
			t.Fatal("invalid UTF-8 slot ID must be rejected")
		}
	})

	t.Run("schema valid long han slot id does not leak into dialect detection", func(t *testing.T) {
		hanSlotID := "\u5B9E\u4F53\u5F15\u7528\u7F16\u53F7\u7532\u4E59\u4E19"
		snippet := NewContextSnippet(
			SourceTodoNotes,
			"\u5F15\u7528\u7F16\u53F7\uFF1A\u5185\u90E8\u7F16\u53F7\u5B57\u6BB5\u7684\u7B80\u5199\u8BF4\u660E",
			PrivacyExternalShared,
			"acct-1",
			ProvenanceAgent,
		)
		if hits := DetectAgentDialect("\u8BF7\u67E5\u6536 "+FormatSlotPlaceholder(hanSlotID), []ContextSnippet{snippet}, nil); len(hits) != 0 {
			t.Fatalf("long Han slot ID leaked into dialect detection: %v", hitTerms(hits))
		}
	})
}

func TestSanitizeModelIDBlocksObfuscatedCredentials(t *testing.T) {
	obfuscatedSecrets := []string{
		"sk\u200b-live-secret-1234",
		"sk\x00-live-secret-1234",
		"sk$-secret-key-1234",
		"ghp\u200b_secretToken12345",
		"ghp!_secretToken12345",
		"gho\u200b_secretToken12345",
		"AI\u200bzaSySecretKeyToken",
		"AK\u200bIAIOSFODNN7EXAMPLE",
		"xoxb\u200b-12345-secret",
		"xoxp\u200b-12345-secret",
		"bea\u200brer-token-xyz",
		"ht\u200btp.example.com",
		"k\u200bey=secret123",
		"to\u200bken=secret123",
		strings.Repeat("a", 90) + "sk\u200b-secret",
	}
	for _, raw := range obfuscatedSecrets {
		if got := SanitizeModelID(raw); got != "" {
			t.Errorf("SanitizeModelID(%q) = %q, want empty string", raw, got)
		}
	}
	for _, valid := range []string{"gpt-5.4-mini", "claude-haiku-4-5", "providers/model:v2"} {
		if got := SanitizeModelID(valid); got != valid {
			t.Errorf("SanitizeModelID(%q) = %q, want %q", valid, got, valid)
		}
	}
}

func TestComposerWhitespaceActionIDDoesNotCollideDedup(t *testing.T) {
	var calls atomic.Int32
	comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
		n := calls.Add(1)
		if n == 1 {
			return NewCompletionResponse("First rewritten rollout note.", "m", 10, 10), nil
		}
		return NewCompletionResponse("Second rewritten rollout note.", "m", 10, 10), nil
	}})
	m1 := externalMessage("SyncWorker fixed retry boundary.")
	m1.actionID = "   "
	m1.accountScope = "acct-1"

	m2 := externalMessage("SyncWorker fixed retry boundary.")
	m2.actionID = "\t"
	m2.accountScope = "acct-1"

	r1 := comp.Compose(context.Background(), m1, ContextPack{})
	r2 := comp.Compose(context.Background(), m2, ContextPack{})
	if !r1.Composed() || !r2.Composed() || calls.Load() != 2 {
		t.Fatalf("whitespace-only actionIDs collided in dedup: calls=%d r1=%s r2=%s",
			calls.Load(), r1.Outcome().Kind(), r2.Outcome().Kind())
	}
}

func TestScannersLinearOnPathologicalInputs(t *testing.T) {
	// Verify degenerate repeated delimiters and markdown fragments finish cleanly
	// without panicking or exhibiting quadratic blowup.
	danglingOpens := strings.Repeat(SlotOpenDelim, 20000)
	tokens, openCount, closeCount := scanSlotDelimiters(danglingOpens)
	if len(tokens) != 0 || openCount != 20000 || closeCount != 0 {
		t.Fatalf("scanSlotDelimiters(20k opens) = tokens:%d open:%d close:%d", len(tokens), openCount, closeCount)
	}
	if stripped := stripSlotPlaceholders(danglingOpens); len(stripped) != len(danglingOpens) {
		t.Fatalf("stripSlotPlaceholders altered dangling opens: len=%d want %d", len(stripped), len(danglingOpens))
	}

	angles := strings.Repeat("<", 20000) + "<https://evil.example.com>"
	gotAngles := extractAngleAutolinks(angles)
	if len(gotAngles) != 1 || gotAngles[0] != "https://evil.example.com" {
		t.Fatalf("extractAngleAutolinks = %v, want [https://evil.example.com]", gotAngles)
	}

	nestedLinks := strings.Repeat("[a](", 10000) + ")"
	if got := extractMarkdownLinkDestinations(nestedLinks); len(got) != 0 {
		t.Fatalf("extractMarkdownLinkDestinations(nested empty) = %d items, want 0", len(got))
	}
	unclosedLinks := strings.Repeat("[a](x ", 10000) + "[b](//evil.example.com)"
	gotMD := extractMarkdownLinkDestinations(unclosedLinks)
	foundEvil := false
	for _, d := range gotMD {
		if d == "//evil.example.com" {
			foundEvil = true
		}
	}
	if !foundEvil {
		t.Fatalf("extractMarkdownLinkDestinations missed trailing link after repeated unclosed prefixes: got %d items", len(gotMD))
	}

	repeatedOpenParens := strings.Repeat("[a]((", 20000) + "[b](//evil.example.com)"
	gotRepeatedOpen := extractMarkdownLinkDestinations(repeatedOpenParens)
	foundEvil = false
	for _, d := range gotRepeatedOpen {
		if d == "//evil.example.com" {
			foundEvil = true
		}
	}
	if !foundEvil {
		t.Fatalf("extractMarkdownLinkDestinations missed trailing link after repeated ]((: got %d items", len(gotRepeatedOpen))
	}

	oscillatingParens := "[a]((" + strings.Repeat("](a)", 20000) + " [b](//evil.example.com)"
	gotOscillating := extractMarkdownLinkDestinations(oscillatingParens)
	foundEvil = false
	for _, d := range gotOscillating {
		if d == "//evil.example.com" {
			foundEvil = true
		}
	}
	if !foundEvil {
		t.Fatalf("extractMarkdownLinkDestinations missed trailing link after oscillating parens: got %d items", len(gotOscillating))
	}

	deepClosedNest := "[" + strings.Repeat("](a", 20000) + strings.Repeat(")", 20000)
	gotDeepClosed := extractMarkdownLinkDestinations(deepClosedNest)
	totalExtractedBytes := 0
	for _, d := range gotDeepClosed {
		totalExtractedBytes += len(d)
	}
	if len(gotDeepClosed) == 0 || totalExtractedBytes > len(deepClosedNest) {
		t.Fatalf("deep nested closed links violated linear output bound: items=%d bytes=%d inputLen=%d",
			len(gotDeepClosed), totalExtractedBytes, len(deepClosedNest))
	}
	if hasDangerousURLScheme(deepClosedNest) {
		t.Fatal("benign deeply nested closed input triggered false dangerous scheme")
	}
	if hasUnauthorizedNonHTTPLink("", deepClosedNest, nil) {
		t.Fatal("benign deeply nested closed input triggered false unauthorized link")
	}

	deep500Dest := "//evil.example.com/" + strings.Repeat("(", 500) + "a" + strings.Repeat(")", 500)
	gotDeep500 := extractMarkdownLinkDestinations("[x](" + deep500Dest + ")")
	if len(gotDeep500) != 1 || gotDeep500[0] != deep500Dest {
		t.Fatalf("500-depth balanced paren destination not preserved intact: got %d items", len(gotDeep500))
	}

	manyBackticks := strings.Repeat("`a``b", 5000) + " @all"
	if stripped := stripCodeBlocksAndSpans(manyBackticks); !strings.Contains(stripped, "@all") {
		t.Fatalf("stripCodeBlocksAndSpans dropped trailing mention on long backtick input")
	}

	manyImageOpenersWithInnerLinks := strings.Repeat("![", 20000) + strings.Repeat("[a](b)", 20000) + "](//evil.example.com)"
	gotImageOpeners := extractMarkdownLinkDestinations(manyImageOpenersWithInnerLinks)
	foundEvil = false
	for _, d := range gotImageOpeners {
		if d == "//evil.example.com" {
			foundEvil = true
		}
	}
	if !foundEvil {
		t.Fatalf("extractMarkdownLinkDestinations missed outer image target after repeated inner links: got %d items", len(gotImageOpeners))
	}
}

func TestComposerConcurrentCrossAccountIsolation(t *testing.T) {
	const (
		accounts = 4
		workers  = 16
	)
	secretByAcct := make([]string, accounts)
	packsByAcct := make([]ContextPack, accounts)
	for a := 0; a < accounts; a++ {
		acct := "acct-" + strconv.Itoa(a)
		secretByAcct[a] = "PRIV_SECRET_ACCT_" + strconv.Itoa(a)
		privSnip := NewContextSnippet(
			SourceTodoNotes,
			"\u94B3\u96F6\u6536\uFF1A"+secretByAcct[a]+" \u4EC5\u5185\u90E8\u53EF\u89C1",
			PrivacyInternalWorkspace,
			acct,
			ProvenanceAgent,
		)
		extSnip := NewContextSnippet(
			SourceProjectSummary,
			"\u516C\u5F00\u8303\u56F4\u8BF4\u660E_"+strconv.Itoa(a)+"\uFF1A\u5141\u8BB8\u5916\u53D1",
			PrivacyExternalShared,
			acct,
			ProvenanceAgent,
		)
		// Build a pack scoped to internal workspace of acct a so Compose must
		// rebind fail-closed when reused against external_shared or another account.
		packsByAcct[a] = BuildContextPack(
			"\u8BF7\u786E\u8BA4\u56DE\u653E\u547D\u4E2D\u4E86\u94B3\u96F6\u6536\u540E\u7684\u8FB9\u754C\u5904\u7406\u3002",
			PrivacyInternalWorkspace,
			acct,
			[]ContextSnippet{privSnip, extSnip},
			nil,
			nil,
		)
	}

	comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
		for a := 0; a < accounts; a++ {
			if strings.Contains(req.User(), secretByAcct[a]) {
				t.Errorf("private secret %s leaked into external prompt:\n%s", secretByAcct[a], req.User())
			}
		}
		return NewCompletionResponse("\u8BF7\u786E\u8BA4\u672C\u6B21\u56DE\u653E\u7684\u8FB9\u754C\u5904\u7406\u65B9\u6848\u3002", "gpt-5.4-mini", 20, 12), nil
	}}, WithDedupCapacity(8))

	var (
		wg          sync.WaitGroup
		composedCnt atomic.Int64
		dedupCnt    atomic.Int64
	)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			acctIdx := workerID % accounts
			otherIdx := (acctIdx + 1) % accounts
			acct := "acct-" + strconv.Itoa(acctIdx)
			for iter := 0; iter < 10; iter++ {
				m := NewMessage("\u8BF7\u786E\u8BA4\u56DE\u653E\u547D\u4E2D\u4E86\u94B3\u96F6\u6536\u540E\u7684\u8FB9\u754C\u5904\u7406\u3002",
					WithMessagePurpose(PurposeReview),
					WithMessageChannel(ChannelIM),
					WithMessageOrigin(OriginMain),
					WithMessageScope(PrivacyExternalShared),
					WithMessageAccountScope(acct),
					WithMessageRegister(RegisterEngineer),
					WithMessageActionID("act-"+strconv.Itoa(iter%3)),
					WithMessageRevision(uint64(iter%2)),
				)
				// Deliberately pass a mismatched internal pack from another account on odd iterations.
				pack := packsByAcct[acctIdx]
				if iter%2 == 1 {
					pack = packsByAcct[otherIdx]
				}
				res := comp.Compose(context.Background(), m, pack)
				if res.Composed() {
					composedCnt.Add(1)
				}
				if res.Outcome().Kind() == OutcomeDeduplicated {
					dedupCnt.Add(1)
				}
				for a := 0; a < accounts; a++ {
					if strings.Contains(res.FinalText(), secretByAcct[a]) {
						t.Errorf("private secret %s leaked into output", secretByAcct[a])
					}
				}
			}
		}(w)
	}
	waitWorkersDone(t, &wg, 30*time.Second)

	if composedCnt.Load() == 0 || dedupCnt.Load() == 0 {
		t.Fatalf("anti-vacuity failure: composed=%d dedup=%d", composedCnt.Load(), dedupCnt.Load())
	}
}

// TestGuardsAndIsolationSeededProperty exercises link/XSS guards, inline
// backtick parity, placeholder stripping, cross-account context isolation, and
// model ID sanitization across 16 deterministic seeds with post-call actual
// output anti-vacuity coverage assertions.
func TestGuardsAndIsolationSeededProperty(t *testing.T) {
	const (
		seedCount    = 16
		stepsPerSeed = 60
	)
	var (
		sawUnsafeLinkBlocked    int
		sawBacktickBypassCaught int
		sawDanglingSlotCaught   int
		sawLongSlotClean        int
		sawSafeRewriteAccepted  int
		sawCrossAcctRebound     int
		sawSecretModelBlocked   int
		sawSafeModelPreserved   int
	)

	deep36 := strings.Repeat("(", 36) + "x" + strings.Repeat(")", 36)
	unsafeLinkPayloads := []string{
		"Please check [doc](java&#x09;script:alert(1)) before Friday.",
		"Please check [doc](&#x6a;avascript&#x0a;:alert(1)) before Friday.",
		"Please check [doc](https&#x09;://evil.example.com/p) before Friday.",
		"Please check [doc](&#x2f;&#x09;&#x2f;evil.example.com/p) before Friday.",
		"Please check https&#58;//evil.example.com/p before Friday.",
		"Please check <a href=java&#x09;script:alert(1)>doc</a> before Friday.",
		"Please check <a href=\n\"//evil.example.com/p\">doc</a> before Friday.",
		"Please check <java&#x09;script:alert(1)> before Friday.",
		"Please check [the\ndoc](//evil.example.com/p) before Friday.",
		"Please check [doc](\nabout:blank\n) before Friday.",
		"Please check [a](x [b](//evil.example.com/p)) before Friday.",
		"Please check [doc][1] before Friday.\n\n[1]: //evil.example.com/p",
		"Please check [the\ndoc] before Friday.\n\n[the\ndoc]: about:blank",
		`Please check file:\\example.com\share\priv.txt before Friday.`,
		"Check [d](//evil.example.com/" + deep36 + ").",
		"Check [d](about:blank/" + deep36 + ").",
		"Check [d](java&#x09;script:a" + deep36 + ").",
		"Check [d](fi&#x09;le:///p/" + deep36 + ").",
	}
	backtickBypassPayloads := []string{
		"Please check `a``b`` @all ``c",
		"Please check `a``b`` www.evil.example.com ``c",
		"Please check `a``b`` ftp://evil.example.com/x ``c",
		"Please check `a``b`` mailto:bad@evil.example.com ``c",
	}
	obfuscatedModelIDs := []string{
		"sk\u200b-live-9999",
		"ghp\x00_secret9999",
		"AI\u200bzaSy9999",
		"k\u200bey=secret9999",
		"sk$-token-9999",
	}
	safeModelIDs := []string{
		"gpt-5.4-mini",
		"claude-haiku-4-5",
		"providers/model:v2",
	}

	for seed := uint64(1); seed <= seedCount; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*7919+31))
		for step := 0; step < stepsPerSeed; step++ {
			switch rng.IntN(6) {
			case 0: // Entity-obfuscated / multiline / reference unsafe link must always fail guard.
				cand := unsafeLinkPayloads[rng.IntN(len(unsafeLinkPayloads))]
				comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
					return NewCompletionResponse(cand, "gpt-5.4-mini", 10, 10), nil
				}})
				res := comp.Compose(context.Background(), externalMessage("Please check the rollout checklist and confirm the release window before Friday."), ContextPack{})
				if res.Composed() || res.Outcome().FallbackReason() != FallbackGuard {
					t.Fatalf("seed=%d step=%d: unsafe link %q passed guard: composed=%v reason=%s",
						seed, step, cand, res.Composed(), res.Outcome().FallbackReason())
				}
				sawUnsafeLinkBlocked++

			case 1: // Backtick parity desync around mention/link must always fail guard.
				cand := backtickBypassPayloads[rng.IntN(len(backtickBypassPayloads))]
				comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
					return NewCompletionResponse(cand, "gpt-5.4-mini", 10, 10), nil
				}})
				res := comp.Compose(context.Background(), externalMessage("Please check the rollout checklist and confirm the release window before Friday."), ContextPack{})
				if res.Composed() || res.Outcome().FallbackReason() != FallbackGuard {
					t.Fatalf("seed=%d step=%d: backtick bypass %q passed guard: composed=%v reason=%s",
						seed, step, cand, res.Composed(), res.Outcome().FallbackReason())
				}
				sawBacktickBypassCaught++

			case 2: // Dangling delimiter in draft must not allow hiding an invented mention; long slot IDs must stay clean.
				if rng.IntN(2) == 0 {
					slotID := "r" + strconv.Itoa(1+rng.IntN(99))
					tok := FormatSlotPlaceholder(slotID)
					draft := "\u8303\u56F4 " + SlotOpenDelim + " \u8BF7\u786E\u8BA4 " + tok + " \u7684\u53D1\u5E03\u7A97\u53E3\u3002"
					cand := "\u8BF7\u786E\u8BA4 " + SlotOpenDelim + " @all " + tok + " \u7684\u53D1\u5E03\u7A97\u53E3\u3002"
					m := externalMessage(draft)
					m.slots = []Slot{NewSlot(slotID, SlotKindEntity, "window")}
					comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
						return NewCompletionResponse(cand, "gpt-5.4-mini", 10, 10), nil
					}})
					res := comp.Compose(context.Background(), m, ContextPack{})
					if res.Composed() || res.Outcome().FallbackReason() != FallbackGuard {
						t.Fatalf("seed=%d step=%d: dangling delimiter hid @all: composed=%v reason=%s",
							seed, step, res.Composed(), res.Outcome().FallbackReason())
					}
					sawDanglingSlotCaught++
				} else {
					slotLen := 20 + rng.IntN(80)
					longID := "slot_" + strings.Repeat("a", slotLen-5)
					tok := FormatSlotPlaceholder(longID)
					draft := "\u8FD9\u4E2A\u6307\u6807\u53E3\u5F84\u5DF2\u7ECF\u6838\u5BF9\u597D\u4E86 " + tok
					runs := ExtractASCIIRuns(draft)
					if len(runs) != 0 {
						t.Fatalf("seed=%d step=%d: long slot %d leaked into ASCII runs: %v", seed, step, slotLen, runs)
					}
					if DetectColdStart(draft, nil, []string{"\u4ECA\u5929\u5148\u540C\u6B65\u4E00\u4E0B"}) {
						t.Fatalf("seed=%d step=%d: long slot triggered false cold start", seed, step)
					}
					sawLongSlotClean++
				}

			case 3: // Safe rewrite preserving authorized URL and slot must succeed.
				slotID := "entity_ref_" + strconv.Itoa(100000+rng.IntN(900000))
				tok := FormatSlotPlaceholder(slotID)
				draft := "Please review " + tok + " at https://example.com/docs?a=1&amp;b=2 before Friday."
				cand := `Could you review ` + tok + ` at [docs](https://example.com/docs?a=1&amp;b=2 "Spec") before Friday?`
				m := externalMessage(draft)
				m.slots = []Slot{NewSlot(slotID, SlotKindEntity, "spec")}
				comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
					return NewCompletionResponse(cand, "gpt-5.4-mini", 10, 10), nil
				}})
				res := comp.Compose(context.Background(), m, ContextPack{})
				if !res.Composed() || res.FinalText() != cand {
					t.Fatalf("seed=%d step=%d: safe rewrite failed: composed=%v reason=%s guards=%v",
						seed, step, res.Composed(), res.Outcome().FallbackReason(), res.Outcome().GuardCodes())
				}
				sawSafeRewriteAccepted++

			case 4: // Cross-account/scope ContextPack must fail closed via bindForTarget.
				secret := "SECRET_CROSS_" + strconv.FormatUint(seed, 10) + "_" + strconv.Itoa(step)
				srcAcct := "acct-a-" + strconv.Itoa(rng.IntN(3))
				dstAcct := "acct-b-" + strconv.Itoa(rng.IntN(3))
				sn := NewContextSnippet(SourceTodoNotes, "\u94B3\u96F6\u6536\uFF1A"+secret, PrivacyExternalShared, srcAcct, ProvenanceAgent)
				pack := BuildContextPack("\u8FD9\u91CC\u547D\u4E2D\u4E86\u94B3\u96F6\u6536\uFF0C\u8BF7\u786E\u8BA4\u3002", PrivacyExternalShared, srcAcct, []ContextSnippet{sn}, nil, nil)
				var leaked bool
				comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
					if strings.Contains(req.User(), secret) {
						leaked = true
					}
					return NewCompletionResponse("\u8BF7\u786E\u8BA4\u914D\u989D\u6309\u96F6\u5C01\u9876\u7684\u8FB9\u754C\u5904\u7406\u3002", "gpt-5.4-mini", 10, 10), nil
				}})
				m := externalMessage("\u8FD9\u91CC\u547D\u4E2D\u4E86\u94B3\u96F6\u6536\uFF0C\u8BF7\u786E\u8BA4\u3002")
				m.accountScope = dstAcct
				res := comp.Compose(context.Background(), m, pack)
				if leaked || !res.Composed() || res.Outcome().FilteredSnippetCount() < 1 {
					t.Fatalf("seed=%d step=%d: cross-account rebind violation: leaked=%v composed=%v filtered=%d",
						seed, step, leaked, res.Composed(), res.Outcome().FilteredSnippetCount())
				}
				sawCrossAcctRebound++

			case 5: // Model ID sanitization invariant.
				if rng.IntN(2) == 0 {
					raw := obfuscatedModelIDs[rng.IntN(len(obfuscatedModelIDs))]
					if got := SanitizeModelID(raw); got != "" {
						t.Fatalf("seed=%d step=%d: SanitizeModelID(%q) = %q, want empty", seed, step, raw, got)
					}
					sawSecretModelBlocked++
				} else {
					raw := safeModelIDs[rng.IntN(len(safeModelIDs))]
					if got := SanitizeModelID(raw); got != raw || utf8.RuneCountInString(got) > maxModelIDRunes {
						t.Fatalf("seed=%d step=%d: SanitizeModelID(%q) = %q, want %q", seed, step, raw, got, raw)
					}
					sawSafeModelPreserved++
				}
			}
		}
	}

	if sawUnsafeLinkBlocked == 0 || sawBacktickBypassCaught == 0 ||
		sawDanglingSlotCaught == 0 || sawLongSlotClean == 0 ||
		sawSafeRewriteAccepted == 0 || sawCrossAcctRebound == 0 ||
		sawSecretModelBlocked == 0 || sawSafeModelPreserved == 0 {
		t.Fatalf("anti-vacuity failure: unsafeLink=%d backtick=%d dangling=%d longSlot=%d safe=%d crossAcct=%d secretModel=%d safeModel=%d",
			sawUnsafeLinkBlocked, sawBacktickBypassCaught, sawDanglingSlotCaught,
			sawLongSlotClean, sawSafeRewriteAccepted, sawCrossAcctRebound,
			sawSecretModelBlocked, sawSafeModelPreserved)
	}
}

// TestExtractMarkdownLinkDestinationsMatchesDirectScanAcrossSeeds checks that
// the linear-time token-balance table in scanMarkdownLinkDestinations yields
// exact byte-for-byte parity with a direct unbounded paren-depth scan across 16
// deterministic seeds of multi-link, nested-paren, escaped-bracket, multiline,
// and titled inputs.
func TestExtractMarkdownLinkDestinationsMatchesDirectScanAcrossSeeds(t *testing.T) {
	deactivateLinkOpeners := func(stack []bool) []bool {
		dst := stack[:0]
		for _, isImg := range stack {
			if isImg {
				dst = append(dst, true)
			}
		}
		return dst
	}
	var imagePreservedAfterLinkHit int
	directExtract := func(s string) []string {
		var out []string
		n := len(s)
		var bracketStack []bool
		lineEmpty := true
		backslashes := 0
		bangActive := false
		for i := 0; i < n; i++ {
			c := s[i]
			escaped := backslashes%2 == 1
			if c == '\\' {
				backslashes++
				bangActive = false
				lineEmpty = false
				continue
			}
			backslashes = 0
			if c == '!' {
				bangActive = !escaped
				lineEmpty = false
				continue
			}
			isImageOpener := bangActive
			bangActive = false
			switch c {
			case '\n':
				if lineEmpty {
					bracketStack = bracketStack[:0]
				}
				lineEmpty = true
				continue
			case ' ', '\t', '\r':
				continue
			case '[':
				if !escaped {
					bracketStack = append(bracketStack, isImageOpener)
				}
				lineEmpty = false
				continue
			default:
				lineEmpty = false
			}
			if c != ']' || escaped {
				continue
			}
			if len(bracketStack) == 0 {
				continue
			}
			isImage := bracketStack[len(bracketStack)-1]
			bracketStack = bracketStack[:len(bracketStack)-1]
			if i+1 >= n || s[i+1] != '(' {
				continue
			}
			j := skipMarkdownLinkOptSpace(s, i+2)
			if j >= n {
				continue
			}
			if s[j] == '<' {
				endRel := strings.IndexAny(s[j+1:], "><\n")
				if endRel > 0 && s[j+1+endRel] == '>' {
					dest := strings.TrimSpace(s[j+1 : j+1+endRel])
					if dest != "" {
						out = append(out, dest)
					}
					if !isImage {
						bracketStack = deactivateLinkOpeners(bracketStack)
						if len(bracketStack) > 0 {
							imagePreservedAfterLinkHit++
						}
					}
				}
				continue
			}
			start := j
			parenDepth := 0
			destEnd := -1
			closed := false
			for j < n && s[j] != ' ' && s[j] != '\t' && s[j] != '\n' && s[j] != '\r' {
				switch s[j] {
				case '(':
					parenDepth++
				case ')':
					if parenDepth == 0 {
						destEnd = j
						closed = true
						goto done
					}
					parenDepth--
				}
				j++
			}
			if parenDepth == 0 && j > start {
				destEnd = j
			}
		done:
			if !closed && destEnd > start {
				k := skipMarkdownLinkOptSpace(s, destEnd)
				if k < n {
					switch s[k] {
					case ')':
						closed = true
					case '"', '\'':
						q := s[k]
						k++
						for k < n && s[k] != q {
							if s[k] == '\\' && k+1 < n {
								k += 2
								continue
							}
							if s[k] == '\n' && k+1 < n && s[k+1] == '\n' {
								break
							}
							k++
						}
						if k < n && s[k] == q {
							k = skipMarkdownLinkOptSpace(s, k+1)
							if k < n && s[k] == ')' {
								closed = true
							}
						}
					case '(':
						k++
						for k < n && s[k] != ')' && s[k] != '(' {
							if s[k] == '\\' && k+1 < n {
								k += 2
								continue
							}
							if s[k] == '\n' && k+1 < n && s[k+1] == '\n' {
								break
							}
							k++
						}
						if k < n && s[k] == ')' {
							k = skipMarkdownLinkOptSpace(s, k+1)
							if k < n && s[k] == ')' {
								closed = true
							}
						}
					}
				}
			}
			if closed && destEnd > start {
				if dest := strings.TrimSpace(s[start:destEnd]); dest != "" {
					out = append(out, dest)
				}
				if !isImage {
					bracketStack = deactivateLinkOpeners(bracketStack)
					if len(bracketStack) > 0 {
						imagePreservedAfterLinkHit++
					}
				}
				i = destEnd - 1
				backslashes = 0
				bangActive = false
			}
		}
		return out
	}

	tokens := []string{
		"[a](", "![a](", "](", "[", "![", "]", `\[`, `\]`, `\\`, "(", ")", "((x))", " ", "\t", "\n", "\r\n",
		"//e", "x", `"t"`, `'t'`, "<u", ">", "(t)",
	}
	var (
		totalCases         int
		multiDestCase      int
		nestedParenDestHit int
		emptyDestCase      int
	)
	for seed := uint64(1); seed <= 16; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*104729+17))
		for step := 0; step < 80; step++ {
			tokCount := 4 + rng.IntN(28)
			var b strings.Builder
			for k := 0; k < tokCount; k++ {
				b.WriteString(tokens[rng.IntN(len(tokens))])
			}
			input := b.String()
			got := extractMarkdownLinkDestinations(input)
			want := directExtract(input)
			if len(got) != len(want) {
				t.Fatalf("seed=%d step=%d: len mismatch for %q: got=%q want=%q", seed, step, input, got, want)
			}
			for idx := range got {
				if got[idx] != want[idx] {
					t.Fatalf("seed=%d step=%d: item %d mismatch for %q: got=%q want=%q", seed, step, idx, input, got, want)
				}
				if strings.Contains(got[idx], "(") && strings.Contains(got[idx], ")") {
					nestedParenDestHit++
				}
			}
			totalCases++
			if len(got) >= 2 {
				multiDestCase++
			}
			if len(got) == 0 {
				emptyDestCase++
			}
		}
	}
	if totalCases == 0 || multiDestCase == 0 || nestedParenDestHit == 0 || emptyDestCase == 0 || imagePreservedAfterLinkHit == 0 {
		t.Fatalf("anti-vacuity failure: total=%d multiDest=%d nestedParen=%d emptyDest=%d imagePreserved=%d",
			totalCases, multiDestCase, nestedParenDestHit, emptyDestCase, imagePreservedAfterLinkHit)
	}
}

func TestComposerBlocksNestedLinkHTMLAttrRefEscapedBacktickAndBackslashURLBypasses(t *testing.T) {
	draft := "Please check the rollout checklist and confirm the release window before Friday."

	rejectCases := []struct {
		name string
		cand string
	}{
		// 1. Markdown link scanner bracket-tracking & space-in-paren bypasses.
		{
			name: "closed bracket prefix swallows nested entity javascript link",
			cand: "Please check [info] and ](x([click](java&#x09;script:alert(1)))) before Friday.",
		},
		{
			name: "closed bracket prefix swallows nested protocol relative link",
			cand: "Please check [info] and ](x([click](//evil.example.com/phish))) before Friday.",
		},
		{
			name: "closed bracket prefix swallows nested about scheme link",
			cand: "Please check [info] and ](x([click](about:blank))) before Friday.",
		},
		{
			name: "closed bracket prefix swallows nested entity https link",
			cand: "Please check [info] and ](x([click](https&#x09;://evil.example.com/phish))) before Friday.",
		},
		{
			name: "escaped opening bracket swallows nested protocol relative link",
			cand: `Please check \[a](x([click](//evil.example.com/phish))) before Friday.`,
		},
		{
			name: "escaped opening bracket swallows nested entity javascript link",
			cand: `Please check \[a](x([click](java&#x09;script:alert(1)))) before Friday.`,
		},
		{
			name: "space inside parenthesized unbracketed dest hides nested protocol relative link",
			cand: "Please check [a](x(foo [click](//evil.example.com/phish))) before Friday.",
		},
		{
			name: "space inside parenthesized unbracketed dest hides nested entity javascript link",
			cand: "Please check [a](x(foo [click](java&#x09;script:alert(1)))) before Friday.",
		},
		{
			name: "inline code span bracket swallows nested protocol relative link",
			cand: "Please check `[` ](x([click](//evil.example.com/phish))) before Friday.",
		},
		{
			name: "inline code span bracket swallows nested entity javascript link",
			cand: "Please check `[` ](x([click](java&#x09;script:alert(1)))) before Friday.",
		},
		{
			name: "escaped closing bracket in link label still caught",
			cand: `Please check [a\]b](//evil.example.com/phish) before Friday.`,
		},
		{
			name: "outer unclosed bracket deactivated by inner link cannot swallow following link",
			cand: "Please check [a [b](ok) ](x([click](//evil.example.com/phish))) before Friday.",
		},
		{
			name: "image inside link still catches outer unauthorized destination",
			cand: "Please check [![logo](ok)](//evil.example.com/phish) before Friday.",
		},
		{
			name: "image description containing inline link catches outer protocol relative target",
			cand: "Please check ![doc [source](ok)](//evil.example/x) before Friday.",
		},
		{
			name: "image description containing angle-bracket link catches outer protocol relative target",
			cand: "Please check ![doc [source](<ok>)](//evil.example/x) before Friday.",
		},
		{
			name: "image description containing link and nested image catches outer unauthorized target",
			cand: "Please check ![a [b](ok) ![c](ok2)](//evil.example/x) before Friday.",
		},
		{
			name: "image description containing inline link catches outer entity javascript target",
			cand: "Please check ![doc [source](ok)](java&#x09;script:alert(1)) before Friday.",
		},
		{
			name: "nested image inside image description with inner link catches outer unauthorized target",
			cand: "Please check ![outer ![inner [link](ok)](ok2)](//evil.example/x) before Friday.",
		},
		{
			name: "outer link wrapping image with inner link still catches unauthorized image target",
			cand: "Please check [outer ![doc [source](ok)](//evil.example/x)](ok2) before Friday.",
		},

		// 2. HTML attribute quote-swallowing bypass.
		{
			name: "html attr decoy single-quoted href swallows real entity javascript href",
			cand: `Please check <a title='href="' href="java&#x09;script:alert(1)">doc</a> before Friday.`,
		},
		{
			name: "html attr decoy single-quoted href swallows real protocol relative href",
			cand: `Please check <a title='href="' href="//evil.example.com/phish">doc</a> before Friday.`,
		},
		{
			name: "html attr decoy single-quoted href swallows real about href",
			cand: `Please check <a title='href="' href="about:blank">doc</a> before Friday.`,
		},
		{
			name: "html attr decoy double-quoted src swallows real protocol relative src",
			cand: `Please check <img alt="src='" src='//evil.example.com/tracker.png'> before Friday.`,
		},

		// 3. Markdown reference link escaped-bracket and container (blockquote/list) bypasses.
		{
			name: "markdown ref def with escaped brackets protocol relative",
			cand: "Please check [a\\[b\\]] before Friday.\n\n[a\\[b\\]]: //evil.example.com/phish",
		},
		{
			name: "markdown ref def with escaped brackets entity javascript",
			cand: "Please check [a\\[b\\]] before Friday.\n\n[a\\[b\\]]: java&#x09;script:alert(1)",
		},
		{
			name: "markdown ref def with escaped close colon in label",
			cand: "Please check [a\\]:b] before Friday.\n\n[a\\]:b]: about:blank",
		},
		{
			name: "markdown ref def inside blockquote protocol relative",
			cand: "Please check [doc][1] before Friday.\n\n> [1]: //evil.example.com/phish",
		},
		{
			name: "markdown ref def inside blockquote entity javascript",
			cand: "Please check [doc][1] before Friday.\n\n> [1]: java&#x09;script:alert(1)",
		},
		{
			name: "markdown ref def inside unordered list item",
			cand: "Please check [doc][1] before Friday.\n\n- [1]: //evil.example.com/phish",
		},
		{
			name: "markdown ref def inside blockquote next-line destination",
			cand: "Please check [doc][1] before Friday.\n\n> [1]:\n> //evil.example.com/phish",
		},
		{
			name: "markdown ref def with escaped trailing backslash in label",
			cand: "Please check [a\\\\] before Friday.\n\n[a\\\\]: //evil.example.com/phish",
		},
		{
			name: "markdown ref def inside ordered list item",
			cand: "Please check [doc][1] before Friday.\n\n1. [1]: about:blank",
		},

		// 4. Backslash-escaped backtick bypasses hiding mentions and bare links.
		{
			name: "escaped opening backticks hide unauthorized mention",
			cand: "Please check \\` @all \\` before Friday.",
		},
		{
			name: "escaped opening backticks hide bare www autolink",
			cand: "Please check \\` www.evil.example.com \\` before Friday.",
		},
		{
			name: "escaped opening backticks hide ftp uri",
			cand: "Please check \\` ftp://evil.example.com/drop \\` before Friday.",
		},
		{
			name: "escaped opening backticks hide mailto uri",
			cand: "Please check \\` mailto:attacker@evil.example.com \\` before Friday.",
		},

		// 5. WHATWG backslash-normalized URLs & scheme-relative paths.
		{
			name: "markdown link with https double backslash",
			cand: `Please check [doc](https:\\evil.example.com/phish) before Friday.`,
		},
		{
			name: "markdown link with https slash backslash",
			cand: `Please check [doc](https:/\evil.example.com/phish) before Friday.`,
		},
		{
			name: "markdown link with http backslash slash",
			cand: `Please check [doc](http:\/evil.example.com/phish) before Friday.`,
		},
		{
			name: "markdown link with scheme-relative slash backslash",
			cand: `Please check [doc](/\evil.example.com/phish) before Friday.`,
		},
		{
			name: "markdown link with scheme-relative backslash slash",
			cand: `Please check [doc](\/evil.example.com/phish) before Friday.`,
		},
		{
			name: "html href with scheme-relative double backslash",
			cand: `Please check <a href="\\evil.example.com/phish">doc</a> before Friday.`,
		},
		{
			name: "html href with https double backslash",
			cand: `Please check <a href="https:\\evil.example.com/phish">doc</a> before Friday.`,
		},
		{
			name: "markdown link with ftp double backslash",
			cand: `Please check [doc](ftp:\\evil.example.com/drop) before Friday.`,
		},
	}

	for _, tc := range rejectCases {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(tc.cand, "m", 10, 10), nil
			}})
			res := comp.Compose(context.Background(), externalMessage(draft), ContextPack{})
			if res.Composed() || res.Outcome().FallbackReason() != FallbackGuard {
				t.Fatalf("bypass %q must fail guard, composed=%v reason=%s guards=%v",
					tc.cand, res.Composed(), res.Outcome().FallbackReason(), res.Outcome().GuardCodes())
			}
		})
	}

	// Safe controls must still pass cleanly without false positives.
	acceptCases := []struct {
		name  string
		draft string
		cand  string
	}{
		{
			name:  "authorized https link after closed bracket prefix",
			draft: "Please check https://example.com/docs before Friday.",
			cand:  "Please check [info] and [docs](https://example.com/docs) before Friday.",
		},
		{
			name:  "authorized https link inside blockquote reference def",
			draft: "Please check https://example.com/docs before Friday.",
			cand:  "Please check [docs][1] before Friday.\n\n> [1]: https://example.com/docs",
		},
		{
			name:  "real code span preceded by even backslashes still strips inline mention",
			draft: "Please confirm the release window before Friday.",
			cand:  "Please confirm \\\\`@all` before Friday.",
		},
		{
			name:  "real code span ending with literal backslash closes normally",
			draft: "Please confirm the release window before Friday.",
			cand:  "Please confirm `@all\\` before Friday.",
		},
		{
			name:  "markdown link with relative single-slash path stays safe",
			draft: "Please confirm the release window before Friday.",
			cand:  "Please check [checklist](/docs/release) before Friday.",
		},
		{
			name:  "blockquote status label line is not treated as unauthorized link",
			draft: "Please confirm the release window before Friday.",
			cand:  "> [INFO]: release checklist ready before Friday.",
		},
		{
			name:  "authorized image description containing authorized inline link passes",
			draft: "Please check https://example.com/a and https://example.com/b.png before Friday.",
			cand:  "Please check ![doc [source](https://example.com/a)](https://example.com/b.png) before Friday.",
		},
	}

	for _, tc := range acceptCases {
		t.Run("accept/"+tc.name, func(t *testing.T) {
			comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(tc.cand, "m", 10, 10), nil
			}})
			res := comp.Compose(context.Background(), externalMessage(tc.draft), ContextPack{})
			if !res.Composed() {
				t.Fatalf("safe control %q rejected: reason=%s guards=%v",
					tc.cand, res.Outcome().FallbackReason(), res.Outcome().GuardCodes())
			}
		})
	}
}

func TestEscapedBacktickDoesNotBlindDialectDetection(t *testing.T) {
	snippet := NewContextSnippet(
		SourceTodoNotes,
		"\u94B3\u96F6\u6536\uFF1A\u5F53\u914D\u989D\u8BA1\u7B97\u7ED3\u679C\u5C0F\u4E8E0\u65F6\u76F4\u63A5\u63090\u5C01\u9876\u5E76\u63D0\u524D\u7ED3\u675F\u6279\u5904\u7406",
		PrivacyExternalShared,
		"acct-1",
		ProvenanceAgent,
	)
	draft := "\u8FD9\u91CC\u7528\u4E86 \\` \u94B3\u96F6\u6536 \\` \u8BF7\u786E\u8BA4\u3002"
	hits := DetectAgentDialect(draft, []ContextSnippet{snippet}, nil)
	if len(hits) != 1 || hits[0].Term() != "\u94B3\u96F6\u6536" {
		t.Fatalf("escaped backtick hid dialect term: got %v, want [\u94B3\u96F6\u6536]", hitTerms(hits))
	}
	pack := BuildContextPack(draft, PrivacyExternalShared, "acct-1", []ContextSnippet{snippet}, nil, nil)
	if res := pack.DetectResidualDialect("\u56DE\u590D \\` \u94B3\u96F6\u6536 \\` \u5DF2\u786E\u8BA4\u3002"); len(res) != 1 || res[0].Term() != "\u94B3\u96F6\u6536" {
		t.Fatalf("escaped backtick hid residual dialect term: got %v, want [\u94B3\u96F6\u6536]", hitTerms(res))
	}
}

func TestSecurityBoundarySeededProperty(t *testing.T) {
	const (
		seedCount    = 16
		stepsPerSeed = 60
	)
	draft := "Please review the rollout checklist and confirm the release window before Friday."
	bypasses := []string{
		"Check [info] and ](x([c](//evil.example.com/p))) now.",
		"Check [info] and ](x([c](java&#x09;script:alert(1)))) now.",
		`Check \[a](x([c](about:blank))) now.`,
		"Check [a](x(y [c](//evil.example.com/p))) now.",
		"Check `[` ](x([c](//evil.example.com/p))) now.",
		"Check [a [b](ok) ](x([c](//evil.example.com/p))) now.",
		"Check [![logo](ok)](//evil.example.com/p) now.",
		"Check ![doc [source](ok)](//evil.example/x) now.",
		"Check ![doc [source](<ok>)](//evil.example/x) now.",
		"Check ![a [b](ok) ![c](ok2)](//evil.example/x) now.",
		`Check <a title='href="' href="//evil.example.com/p">x</a> now.`,
		`Check <a title='href="' href="java&#x09;script:alert(1)">x</a> now.`,
		"Check [a\\[b\\]] now.\n\n[a\\[b\\]]: //evil.example.com/p",
		"Check [x][1] now.\n\n> [1]: //evil.example.com/p",
		"Check [x][1] now.\n\n- [1]: java&#x09;script:alert(1)",
		"Check \\` @all \\` now.",
		"Check \\` www.evil.example.com \\` now.",
		`Check [d](https:\\evil.example.com/p) now.`,
		`Check [d](/\evil.example.com/p) now.`,
		`Check <a href="\\evil.example.com/p">d</a> now.`,
	}
	safeControls := []string{
		"Please review the rollout checklist and confirm before Friday.",
		"Please review [info] and confirm the release window before Friday.",
		"Please confirm \\\\`@all` and the rollout window before Friday.",
		"> [INFO]: please confirm the release window before Friday.",
	}

	var blockedCount, acceptedCount int
	for seed := uint64(1); seed <= seedCount; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*65537+13))
		for step := 0; step < stepsPerSeed; step++ {
			if rng.IntN(3) == 0 {
				cand := safeControls[rng.IntN(len(safeControls))]
				comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
					return NewCompletionResponse(cand, "gpt-5.4-mini", 10, 10), nil
				}})
				res := comp.Compose(context.Background(), externalMessage(draft), ContextPack{})
				if !res.Composed() {
					t.Fatalf("seed=%d step=%d: safe control %q rejected: reason=%s", seed, step, cand, res.Outcome().FallbackReason())
				}
				acceptedCount++
				continue
			}
			cand := bypasses[rng.IntN(len(bypasses))]
			comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
				return NewCompletionResponse(cand, "gpt-5.4-mini", 10, 10), nil
			}})
			res := comp.Compose(context.Background(), externalMessage(draft), ContextPack{})
			if res.Composed() || res.Outcome().FallbackReason() != FallbackGuard {
				t.Fatalf("seed=%d step=%d: bypass %q passed guard: composed=%v reason=%s",
					seed, step, cand, res.Composed(), res.Outcome().FallbackReason())
			}
			blockedCount++
		}
	}
	if blockedCount == 0 || acceptedCount == 0 {
		t.Fatalf("anti-vacuity failure: blocked=%d accepted=%d", blockedCount, acceptedCount)
	}
}

// TestImageAndLinkOpenerStackSeededProperty verifies the monotonic dual-stack
// (`imageOpeners`/`linkOpeners`) invariants across 16 deterministic seeds:
// closing an inner non-image link (unbracketed or angle-bracketed) deactivates
// earlier `[` link openers in O(1) while preserving every outer `![` image
// opener, blank lines reset both stacks, and escaped brackets/bangs never alter
// opener state. Zero third-party dependencies, zero time.Sleep, zero -short skip.
func TestImageAndLinkOpenerStackSeededProperty(t *testing.T) {
	const (
		seedCount    = 16
		stepsPerSeed = 40
	)
	draft := "Please review the rollout checklist and confirm the release window before Friday."
	var (
		outerImageUnbracketedBlocked int
		outerImageAngleBlocked       int
		nestedMultiImageBlocked      int
		deactivatedLinkNoSwallow     int
		blankLineResetCleared        int
		escapedOpenerIgnored         int
	)

	containsDest := func(dests []string, want string) bool {
		for _, d := range dests {
			if d == want {
				return true
			}
		}
		return false
	}

	for seed := uint64(1); seed <= seedCount; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*11400714819323198485+29))
		for step := 0; step < stepsPerSeed; step++ {
			evil := "//evil.example.com/p" + strconv.FormatUint(seed, 10) + "_" + strconv.Itoa(step)
			switch rng.IntN(6) {
			case 0: // Outer ![ wrapping 1..4 inner unbracketed links [t](ok) must still extract & block outer target.
				innerCount := 1 + rng.IntN(4)
				var b strings.Builder
				b.WriteString("Please check ![alt ")
				for k := 0; k < innerCount; k++ {
					b.WriteString("[k")
					b.WriteString(strconv.Itoa(k))
					b.WriteString("](ok) ")
				}
				b.WriteString("](")
				b.WriteString(evil)
				b.WriteString(") before Friday.")
				cand := b.String()
				if !containsDest(extractMarkdownLinkDestinations(cand), evil) {
					t.Fatalf("seed=%d step=%d: outer image target missed after unbracketed inner links: %q", seed, step, cand)
				}
				comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
					return NewCompletionResponse(cand, "gpt-5.4-mini", 10, 10), nil
				}})
				res := comp.Compose(context.Background(), externalMessage(draft), ContextPack{})
				if res.Composed() || res.Outcome().FallbackReason() != FallbackGuard {
					t.Fatalf("seed=%d step=%d: outer image bypass passed guard: %q", seed, step, cand)
				}
				outerImageUnbracketedBlocked++

			case 1: // Outer ![ wrapping 1..4 inner angle-bracketed links [t](<ok>) must still extract & block outer target.
				innerCount := 1 + rng.IntN(4)
				var b strings.Builder
				b.WriteString("Please check ![alt ")
				for k := 0; k < innerCount; k++ {
					b.WriteString("[k")
					b.WriteString(strconv.Itoa(k))
					b.WriteString("](<ok>) ")
				}
				b.WriteString("](")
				b.WriteString(evil)
				b.WriteString(") before Friday.")
				cand := b.String()
				if !containsDest(extractMarkdownLinkDestinations(cand), evil) {
					t.Fatalf("seed=%d step=%d: outer image target missed after angle-bracket inner links: %q", seed, step, cand)
				}
				comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
					return NewCompletionResponse(cand, "gpt-5.4-mini", 10, 10), nil
				}})
				res := comp.Compose(context.Background(), externalMessage(draft), ContextPack{})
				if res.Composed() || res.Outcome().FallbackReason() != FallbackGuard {
					t.Fatalf("seed=%d step=%d: outer image angle-bracket bypass passed guard: %q", seed, step, cand)
				}
				outerImageAngleBlocked++

			case 2: // Multi-level nested images ![outer ![inner [link](ok)](ok2)](evil) preserve all outer image openers.
				depth := 2 + rng.IntN(3)
				var b strings.Builder
				b.WriteString("Please check ")
				for d := 0; d < depth; d++ {
					b.WriteString("![img")
					b.WriteString(strconv.Itoa(d))
					b.WriteByte(' ')
				}
				b.WriteString("[inner](ok)")
				for d := 0; d < depth-1; d++ {
					b.WriteString("](ok")
					b.WriteString(strconv.Itoa(d))
					b.WriteByte(')')
				}
				b.WriteString("](")
				b.WriteString(evil)
				b.WriteString(") before Friday.")
				cand := b.String()
				if !containsDest(extractMarkdownLinkDestinations(cand), evil) {
					t.Fatalf("seed=%d step=%d: multi-level nested image target missed: %q", seed, step, cand)
				}
				nestedMultiImageBlocked++

			case 3: // Outer non-image `[` deactivated by inner link must not swallow a following nested unauthorized link.
				cand := "Please check [outer [inner](ok) ](x([click](" + evil + "))) before Friday."
				if !containsDest(extractMarkdownLinkDestinations(cand), evil) {
					t.Fatalf("seed=%d step=%d: deactivated outer link swallowed nested target: %q", seed, step, cand)
				}
				deactivatedLinkNoSwallow++

			case 4: // Blank line clears both imageOpeners and linkOpeners so dangling `](` after blank line cannot swallow nested link.
				opener := "["
				if rng.IntN(2) == 0 {
					opener = "!["
				}
				cand := opener + "unclosed\n\n](x([click](" + evil + ")))"
				if !containsDest(extractMarkdownLinkDestinations(cand), evil) {
					t.Fatalf("seed=%d step=%d: blank-line reset failed to clear opener %q: %q", seed, step, opener, cand)
				}
				blankLineResetCleared++

			case 5: // Escaped `\[` / `!\[` push no opener; escaped `\![` pushes a link opener (deactivated by inner link, not image).
				var cand string
				switch rng.IntN(3) {
				case 0:
					cand = `Please check \[a](x([click](` + evil + `))) before Friday.`
				case 1:
					cand = `Please check !\[a](x([click](` + evil + `))) before Friday.`
				default:
					// Escaped bang means `[` is a non-image link opener, so inner `[b](ok)` deactivates it.
					cand = `Please check \![a [b](ok) ](x([click](` + evil + `))) before Friday.`
				}
				if !containsDest(extractMarkdownLinkDestinations(cand), evil) {
					t.Fatalf("seed=%d step=%d: escaped opener case swallowed nested target: %q", seed, step, cand)
				}
				escapedOpenerIgnored++
			}
		}
	}

	if outerImageUnbracketedBlocked == 0 || outerImageAngleBlocked == 0 ||
		nestedMultiImageBlocked == 0 || deactivatedLinkNoSwallow == 0 ||
		blankLineResetCleared == 0 || escapedOpenerIgnored == 0 {
		t.Fatalf("anti-vacuity failure: imgUnbr=%d imgAngle=%d multiImg=%d deact=%d blank=%d esc=%d",
			outerImageUnbracketedBlocked, outerImageAngleBlocked, nestedMultiImageBlocked,
			deactivatedLinkNoSwallow, blankLineResetCleared, escapedOpenerIgnored)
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
