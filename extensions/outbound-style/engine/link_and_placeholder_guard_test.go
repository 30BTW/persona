package engine

import (
	"context"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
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
			cand: `Please check file:\\filesrv\share\secret.txt before Friday.`,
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
			cand: "Please check `x``y`` mailto:attacker@evil.example ``z",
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
		"钳零收：当配额计算结果小于0时直接按0封顶并提前结束批处理",
		PrivacyExternalShared,
		"acct-1",
		ProvenanceAgent,
	)
	dialectDraft := "这里用了 `x``y`` 钳零收 ``z 请确认。"
	hits := DetectAgentDialect(dialectDraft, []ContextSnippet{snippet}, nil)
	if len(hits) != 1 || hits[0].Term() != "钳零收" {
		t.Fatalf("backtick parity hid dialect term: got %v, want [钳零收]", hitTerms(hits))
	}
	pack := BuildContextPack(dialectDraft, PrivacyExternalShared, "acct-1", []ContextSnippet{snippet}, nil, nil)
	if res := pack.DetectResidualDialect("回复 `x``y`` 钳零收 ``z 已确认。"); len(res) != 1 || res[0].Term() != "钳零收" {
		t.Fatalf("backtick parity hid residual dialect term: got %v, want [钳零收]", hitTerms(res))
	}
}

func TestPlaceholderStrippingPreventsSwallowingAndRespectsLongSlotIDs(t *testing.T) {
	t.Run("dangling delimiter cannot hide mention", func(t *testing.T) {
		draftWithDangling := "范围 ⟦ 请确认 ⟦r1⟧ 的发布窗口。"
		candHidingMention := "请确认 ⟦ @all ⟦r1⟧ 的发布窗口。"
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
		draftWithLongSlot := "这个指标口径我已经核对好了 " + FormatSlotPlaceholder(longID)
		if runs := ExtractASCIIRuns(draftWithLongSlot); len(runs) != 0 {
			t.Fatalf("long slot ID leaked into ExtractASCIIRuns: %v", runs)
		}
		if DetectColdStart(draftWithLongSlot, nil, []string{"今天先同步一下"}) {
			t.Fatal("long slot ID triggered false cold-start detection")
		}
	})

	t.Run("max 128 rune utf8 slot id stripped cleanly while invalid utf8 rejected", func(t *testing.T) {
		maxRunesID := strings.Repeat("甲", maxSlotIDRunes)
		if !isValidSlotID(maxRunesID) {
			t.Fatal("128-rune valid UTF-8 slot ID must be accepted")
		}
		if stripped := stripSlotPlaceholders("prefix " + FormatSlotPlaceholder(maxRunesID) + " suffix"); strings.Contains(stripped, "甲") {
			t.Fatalf("128-rune slot ID was not stripped: %q", stripped)
		}
		if isValidSlotID("bad\xff\xfeid") {
			t.Fatal("invalid UTF-8 slot ID must be rejected")
		}
	})

	t.Run("schema valid long han slot id does not leak into dialect detection", func(t *testing.T) {
		hanSlotID := "实体引用编号甲乙丙"
		snippet := NewContextSnippet(
			SourceTodoNotes,
			"引用编号：内部编号字段的简写说明",
			PrivacyExternalShared,
			"acct-1",
			ProvenanceAgent,
		)
		if hits := DetectAgentDialect("请查收 "+FormatSlotPlaceholder(hanSlotID), []ContextSnippet{snippet}, nil); len(hits) != 0 {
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
		"ht\u200btp-internal-host",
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

	manyBackticks := strings.Repeat("`a``b", 5000) + " @all"
	if stripped := stripCodeBlocksAndSpans(manyBackticks); !strings.Contains(stripped, "@all") {
		t.Fatalf("stripCodeBlocksAndSpans dropped trailing mention on long backtick input")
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
			"钳零收："+secretByAcct[a]+" 仅内部可见",
			PrivacyInternalWorkspace,
			acct,
			ProvenanceAgent,
		)
		extSnip := NewContextSnippet(
			SourceProjectSummary,
			"公开范围说明_"+strconv.Itoa(a)+"：允许外发",
			PrivacyExternalShared,
			acct,
			ProvenanceAgent,
		)
		// Build a pack scoped to internal workspace of acct a so Compose must
		// rebind fail-closed when reused against external_shared or another account.
		packsByAcct[a] = BuildContextPack(
			"请确认回放命中了钳零收后的边界处理。",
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
		return NewCompletionResponse("请确认本次回放的边界处理方案。", "gpt-5.4-mini", 20, 12), nil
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
				m := NewMessage("请确认回放命中了钳零收后的边界处理。",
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
	wg.Wait()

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
		`Please check file:\\srv\share\priv.txt before Friday.`,
	}
	backtickBypassPayloads := []string{
		"Please check `a``b`` @all ``c",
		"Please check `a``b`` www.evil.example.com ``c",
		"Please check `a``b`` ftp://evil.example.com/x ``c",
		"Please check `a``b`` mailto:bad@evil.example ``c",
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
					draft := "范围 " + SlotOpenDelim + " 请确认 " + tok + " 的发布窗口。"
					cand := "请确认 " + SlotOpenDelim + " @all " + tok + " 的发布窗口。"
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
					draft := "这个指标口径已经核对好了 " + tok
					runs := ExtractASCIIRuns(draft)
					if len(runs) != 0 {
						t.Fatalf("seed=%d step=%d: long slot %d leaked into ASCII runs: %v", seed, step, slotLen, runs)
					}
					if DetectColdStart(draft, nil, []string{"今天先同步一下"}) {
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
				sn := NewContextSnippet(SourceTodoNotes, "钳零收："+secret, PrivacyExternalShared, srcAcct, ProvenanceAgent)
				pack := BuildContextPack("这里命中了钳零收，请确认。", PrivacyExternalShared, srcAcct, []ContextSnippet{sn}, nil, nil)
				var leaked bool
				comp := NewComposer(stubCompleter{fn: func(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
					if strings.Contains(req.User(), secret) {
						leaked = true
					}
					return NewCompletionResponse("请确认配额按零封顶的边界处理。", "gpt-5.4-mini", 10, 10), nil
				}})
				m := externalMessage("这里命中了钳零收，请确认。")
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
