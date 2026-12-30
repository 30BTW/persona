package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// TestAuditV2RedactionTruncateOrderAndAuthSchemes verifies that verification
// codes/links crossing truncation boundaries, links with userinfo, and
// non-Bearer/Basic Authorization schemes never leak unredacted secrets.
func TestAuditV2RedactionTruncateOrderAndAuthSchemes(t *testing.T) {
	t.Run("inbox entry redacts verification link and code straddling 2000-rune clip", func(t *testing.T) {
		magicLink := "https://auth.example.com/magic/secret-session-token-987654321"
		verifCode := "847291"
		pad := strings.Repeat("a", 1955)
		summary := messageSummary{
			ID:               42,
			Direction:        "inbound",
			Address:          "alice@example.org",
			Domain:           "example.org",
			FromAddress:      "security@example.com",
			Subject:          "Sign in",
			VerificationCode: verifCode,
			VerificationLink: magicLink,
			CreatedAt:        time.Now().UTC().Format(time.RFC3339),
			Auth:             &authInfo{SPF: "pass", DKIM: "pass", DMARC: "pass", Aligned: true},
		}
		detail := &messageDetail{
			messageSummary: summary,
			ExtractedText:  pad + " link: " + magicLink + " code: " + verifCode,
			Risk:           &riskInfo{PromptInjection: false},
		}
		entry := buildStoredInboxEntry(summary, detail, true)
		if strings.Contains(entry.Context, "secret-session") || strings.Contains(entry.Context, "/magic/sec") {
			t.Fatalf("truncated verification link leaked into inbox Context:\n%s", entry.Context)
		}

		// Also verify code straddling the 2000-rune boundary.
		detailCode := &messageDetail{
			messageSummary: summary,
			ExtractedText:  strings.Repeat("b", 1995) + verifCode,
			Risk:           &riskInfo{PromptInjection: false},
		}
		entryCode := buildStoredInboxEntry(summary, detailCode, true)
		if strings.Contains(entryCode.Context, "8472") {
			t.Fatalf("truncated verification code prefix leaked into inbox Context:\n%s", entryCode.Context)
		}
	})

	t.Run("read_message redacts verification link straddling 20000-rune clip", func(t *testing.T) {
		magicLink := "https://auth.example.com/magic/read-boundary-secret-77665544"
		pad := strings.Repeat("c", 19955)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v1/me":
				fmt.Fprint(w, `{"data":{"key":{"id":1,"scopes":["mail.read","mailbox.read"]},"user":{"id":1,"username":"alice"}}}`)
			case "/v1/mailboxes":
				fmt.Fprint(w, `{"data":[{"id":1,"address":"alice@example.org","domain":"example.org"}]}`)
			case "/v1/mailboxes/shared":
				fmt.Fprint(w, `{"data":[]}`)
			case "/v1/messages/77":
				_ = json.NewEncoder(w).Encode(apiEnvelope[messageDetail]{
					Data: messageDetail{
						messageSummary: messageSummary{
							ID:               77,
							Direction:        "inbound",
							Address:          "alice@example.org",
							Domain:           "example.org",
							FromAddress:      "security@example.com",
							Subject:          "Verify",
							VerificationLink: magicLink,
							CreatedAt:        time.Now().UTC().Format(time.RFC3339),
						},
						ExtractedText: pad + " " + magicLink,
					},
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		a := newApp(true, srv.Client())
		cfgJSON := fmt.Sprintf(`{"base_url":%q,"allowed_addresses":["alice@example.org"]}`, srv.URL)
		if _, err := a.init(nil, auditInitParams(t, t.TempDir(), cfgJSON, "hpcm_audit_v2_read_key_0001"), nil); err != nil {
			t.Fatalf("init: %v", err)
		}
		out, err := a.callTool(context.Background(), "hpcmail_read_message", json.RawMessage(`{"message_id":77}`))
		if err != nil {
			t.Fatalf("callTool: %v", err)
		}
		if strings.Contains(out, "read-boundary") || strings.Contains(out, "/magic/read") {
			t.Fatalf("truncated verification link leaked in hpcmail_read_message:\n%s", out[len(out)-200:])
		}
	})

	t.Run("verification link with userinfo does not bypass path redaction", func(t *testing.T) {
		link := "https://alice:pw123@auth.example.com/magic/secret-path-xyz987"
		out := redactSensitiveText("Open "+link+" now", "", link, true)
		if strings.Contains(out, "pw123") || strings.Contains(out, "secret-path-xyz987") {
			t.Fatalf("userinfo verification link leaked path/password: %q", out)
		}
	})

	t.Run("non-Bearer/Basic authorization schemes redact credential value", func(t *testing.T) {
		raw := "Authorization: Token tok_val_998877 and Proxy-Authorization: ApiKey key_val_554433 done"
		out := redactSecrets(raw)
		for _, leak := range []string{"tok_val_998877", "key_val_554433"} {
			if strings.Contains(out, leak) {
				t.Fatalf("authorization scheme leaked %q in %q", leak, out)
			}
		}
		if !strings.Contains(out, "and") || !strings.Contains(out, "done") {
			t.Fatalf("non-secret trailing prose was over-redacted: %q", out)
		}
	})
}

// TestAuditV2ClientRejectsUnsolicited304AndBareNullEnvelope verifies that
// HTTP 304 without If-None-Match and bare top-level null bodies on slice
// endpoints fail closed rather than silently returning empty structs/slices.
func TestAuditV2ClientRejectsUnsolicited304AndBareNullEnvelope(t *testing.T) {
	key := "hpcm_audit_v2_client_key_0001"
	reply := func(status int, body string, hdr map[string]string) auditRoundTripper {
		return func(*http.Request) (*http.Response, error) {
			h := make(http.Header)
			for k, v := range hdr {
				h.Set(k, v)
			}
			return &http.Response{
				StatusCode: status,
				Header:     h,
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    &http.Request{},
			}, nil
		}
	}

	t.Run("unsolicited 304 on unconditional endpoints fails closed", func(t *testing.T) {
		c := newHPCClient("https://mail.example.com", key, &http.Client{
			Transport: reply(http.StatusNotModified, "", map[string]string{"ETag": `"v1"`}),
		})
		if _, err := c.getMe(context.Background()); err == nil {
			t.Fatal("getMe accepted unsolicited HTTP 304")
		}
		if _, err := c.listOwnedMailboxes(context.Background(), "", ""); err == nil {
			t.Fatal("listOwnedMailboxes accepted unsolicited HTTP 304")
		}
		if _, err := c.listMessages(context.Background(), listMessagesQuery{Limit: 10}); err == nil {
			t.Fatal("listMessages accepted unsolicited HTTP 304")
		}
		if _, _, err := c.getMessage(context.Background(), 10, ""); err == nil {
			t.Fatal("getMessage without If-None-Match accepted unsolicited HTTP 304")
		}
		// Conditional GET with If-None-Match must still accept 304.
		_, notMod, err := c.getMessage(context.Background(), 10, `"v1"`)
		if err != nil || !notMod {
			t.Fatalf("conditional getMessage with If-None-Match failed: notMod=%v err=%v", notMod, err)
		}
	})

	t.Run("bare top-level null on slice endpoint fails closed", func(t *testing.T) {
		c := newHPCClient("https://mail.example.com", key, &http.Client{
			Transport: reply(http.StatusOK, "null", map[string]string{"Content-Type": "application/json"}),
		})
		if _, err := c.listOwnedMailboxes(context.Background(), "", ""); err == nil {
			t.Fatal("listOwnedMailboxes accepted bare top-level null envelope")
		}
	})
}

// TestAuditV2SafeAttachmentPathSymlinkRootAndBiDiFilename verifies that a
// symlinked rootDir is rejected before MkdirAll and Unicode BiDi format runes
// are neutralized in attachment filenames.
func TestAuditV2SafeAttachmentPathSymlinkRootAndBiDiFilename(t *testing.T) {
	t.Run("symlinked rootDir rejected without creating attachments in target", func(t *testing.T) {
		target := t.TempDir()
		linkRoot := filepath.Join(t.TempDir(), "data-link")
		if err := os.Symlink(target, linkRoot); err != nil {
			t.Fatal(err)
		}
		if _, _, err := safeAttachmentPath(linkRoot, "scope1", 10, 20, "report.pdf"); err == nil {
			t.Fatal("safeAttachmentPath followed symlinked rootDir")
		}
		if _, err := os.Stat(filepath.Join(target, "attachments")); !os.IsNotExist(err) {
			t.Fatalf("safeAttachmentPath created attachments dir inside symlink target: stat err=%v", err)
		}
	})

	t.Run("BiDi override characters neutralized in attachment filename", func(t *testing.T) {
		name, err := sanitizeAttachmentFilename("invoice_\u202efdp.exe", 1)
		if err != nil {
			t.Fatalf("sanitizeAttachmentFilename returned unexpected error: %v", err)
		}
		if strings.ContainsRune(name, '\u202e') {
			t.Fatalf("BiDi override rune U+202E survived in sanitized filename: %q", name)
		}
	})
}

// TestAuditV2ValidateBaseURLAndStrictJSONSurrogates verifies trailing query/fragment
// markers and Unicode whitespace in base_url, and lone UTF-16 surrogates in strict JSON.
func TestAuditV2ValidateBaseURLAndStrictJSONSurrogates(t *testing.T) {
	for name, raw := range map[string]string{
		"trailing question mark": "https://mail.example.com?",
		"trailing hash":          "https://mail.example.com#",
		"unicode nbsp":           "https://mail.example.com\u00a0bad",
	} {
		if got, err := validateBaseURL(raw, false); err == nil {
			t.Fatalf("validateBaseURL(%s) accepted %q -> %q", name, raw, got)
		}
	}

	type args struct {
		Cursor string `json:"cursor"`
	}
	for name, raw := range map[string]string{
		"lone high surrogate":     `{"cursor":"\uD800"}`,
		"lone low surrogate":      `{"cursor":"\uDC00"}`,
		"high followed by ascii":  `{"cursor":"\uD800\u0041"}`,
		"reversed surrogate pair": `{"cursor":"\uDC00\uD800"}`,
		"lone high in key":        `{"\uD800":"x"}`,
	} {
		t.Run(name, func(t *testing.T) {
			var in args
			if err := decodeStrictArgs(json.RawMessage(raw), &in); err == nil {
				t.Fatalf("decodeStrictArgs accepted %s -> %+v", raw, in)
			}
		})
	}
	// Valid surrogate pair (U+1F600 grinning face) must remain accepted.
	var valid args
	if err := decodeStrictArgs(json.RawMessage(`{"cursor":"\uD83D\uDE00"}`), &valid); err != nil {
		t.Fatalf("decodeStrictArgs rejected valid surrogate pair: %v", err)
	}
	if valid.Cursor != "\U0001F600" {
		t.Fatalf("decoded valid surrogate pair = %q, want U+1F600", valid.Cursor)
	}
}

// TestAuditV2RangeArithmeticNoInt64Overflow verifies addIDRange and countIDRanges
// do not overflow int64 near math.MaxInt64.
func TestAuditV2RangeArithmeticNoInt64Overflow(t *testing.T) {
	got := addIDRange([]idRange{{Start: math.MaxInt64 - 1, End: math.MaxInt64}}, math.MaxInt64)
	if len(got) != 1 || got[0].Start != math.MaxInt64-1 || got[0].End != math.MaxInt64 {
		t.Fatalf("addIDRange overflowed near MaxInt64: got %+v", got)
	}
	got2 := addIDRange([]idRange{{Start: math.MaxInt64, End: math.MaxInt64}}, math.MaxInt64-1)
	if len(got2) != 1 || got2[0].Start != math.MaxInt64-1 || got2[0].End != math.MaxInt64 {
		t.Fatalf("addIDRange failed to merge adjacent MaxInt64-1: got %+v", got2)
	}
	cnt := countIDRanges([]idRange{{Start: 1, End: math.MaxInt64}, {Start: 1, End: 10}})
	if cnt <= 0 {
		t.Fatalf("countIDRanges overflowed to non-positive %d", cnt)
	}
}

// TestAuditV2WatchLoopRefreshesSnapshotAfterSyncOnce verifies watchLoop reads
// the post-sync snapshot (with updated scopeFP/policy) before checking pending
// queue capacity, so a full queue after initial sync enters backpressure wait
// instead of falling through to waitOnce.
func TestAuditV2WatchLoopRefreshesSnapshotAfterSyncOnce(t *testing.T) {
	var waitCalls atomic.Int64
	bpEntered := make(chan struct{}, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/me":
			fmt.Fprint(w, `{"data":{"key":{"id":1,"scopes":["mail.read","mailbox.read"]},"user":{"id":1,"username":"alice"}}}`)
		case "/v1/mailboxes":
			fmt.Fprint(w, `{"data":[{"id":1,"address":"alice@example.org","domain":"example.org"}]}`)
		case "/v1/mailboxes/shared":
			fmt.Fprint(w, `{"data":[]}`)
		case "/v1/messages":
			_ = json.NewEncoder(w).Encode(apiEnvelope[messagePage]{
				Data: messagePage{
					Items: []messageSummary{{
						ID:          101,
						Direction:   "inbound",
						Address:     "alice@example.org",
						Domain:      "example.org",
						FromAddress: "sender@example.com",
						Subject:     "Large payload",
						Preview:     strings.Repeat("x", 180),
						CreatedAt:   time.Now().UTC().Format(time.RFC3339),
					}},
				},
			})
		case "/v1/messages/101":
			_ = json.NewEncoder(w).Encode(apiEnvelope[messageDetail]{
				Data: messageDetail{
					messageSummary: messageSummary{
						ID:          101,
						Direction:   "inbound",
						Address:     "alice@example.org",
						Domain:      "example.org",
						FromAddress: "sender@example.com",
						Subject:     "Large payload",
						CreatedAt:   time.Now().UTC().Format(time.RFC3339),
					},
					ExtractedText: strings.Repeat("y", 1500),
					Risk:          &riskInfo{PromptInjection: false},
				},
			})
		case "/v1/messages/wait":
			waitCalls.Add(1)
			fmt.Fprint(w, `{"data":{"scannedThroughId":101}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	a := newApp(true, srv.Client())
	a.baseBackoff = 5 * time.Millisecond
	a.maxBackoff = 20 * time.Millisecond
	a.minEmptyPoll = 5 * time.Millisecond
	// Tiny byte budget so a single ingested item immediately fills pending capacity.
	a.collectByteBudget = 512

	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		a.waitWatchLoopDone()
	}()

	a.bpWaitFn = func(wctx context.Context, _ time.Duration, _ <-chan struct{}) (bool, bool) {
		select {
		case bpEntered <- struct{}{}:
		default:
		}
		cancel()
		return false, false
	}

	// Capture waitOnce fallthrough: if watchLoop misses the full queue on the
	// first iteration, it calls /v1/messages/wait or waitOnce's refresh path.
	var emptySleepCalls atomic.Int64
	a.sleepFn = func(sctx context.Context, _ time.Duration) bool {
		if emptySleepCalls.Add(1) >= 2 {
			cancel()
			return false
		}
		return sctx.Err() == nil
	}

	cfgJSON := fmt.Sprintf(`{"base_url":%q,"allowed_addresses":["alice@example.org"],"initial_sync_strategy":"recent_window","initial_backfill_limit":1}`, srv.URL)
	if _, err := a.init(ctx, auditInitParams(t, t.TempDir(), cfgJSON, "hpcm_audit_v2_watch_key_0001"), nil); err != nil {
		t.Fatalf("init: %v", err)
	}

	select {
	case <-bpEntered:
	case <-time.After(3 * time.Second):
		t.Fatalf("watchLoop failed to enter backpressure wait on first iteration after filling pending queue (waitCalls=%d emptySleepCalls=%d)", waitCalls.Load(), emptySleepCalls.Load())
	}
	if got := emptySleepCalls.Load(); got > 0 {
		t.Fatalf("watchLoop fell through stale snapshot to waitOnce/minEmptyPoll (%d times) before detecting full queue", got)
	}
}

// TestAuditV2RemoveIDsFromRangesWideAndMaxInt64 verifies O(|ranges| log |ids|)
// subtraction over wide ranges and math.MaxInt64 boundaries without hanging or
// overflowing int64.
func TestAuditV2RemoveIDsFromRangesWideAndMaxInt64(t *testing.T) {
	wide := []idRange{{Start: 1, End: math.MaxInt64}}
	got := removeIDsFromRanges(wide, []int64{1, 500, math.MaxInt64})
	want := []idRange{
		{Start: 2, End: 499},
		{Start: 501, End: math.MaxInt64 - 1},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("removeIDsFromRanges wide/MaxInt64 = %+v, want %+v", got, want)
	}

	// Verify commitSyncProgress retires a wide range via removeIDsFromRanges cleanly.
	s, err := openStateStore("")
	if err != nil {
		t.Fatal(err)
	}
	scope := "scope-wide-range"
	if _, err := s.commitSyncProgress(scope, syncCommit{
		MarkInitialized:    true,
		UpdateAddrRecovery: "alice@example.org",
		NextAddrRecovery: &addrRecoveryState{
			Active:        true,
			BaseAfterID:   0,
			SweepPending:  true,
			PendingRanges: []idRange{{Start: math.MaxInt64 - 2, End: math.MaxInt64}},
		},
		Now: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("seed recovery range: %v", err)
	}
	if _, err := s.commitSyncProgress(scope, syncCommit{
		Entries: []storedInboxEntry{{
			MessageID: math.MaxInt64,
			Address:   "alice@example.org",
			Domain:    "example.org",
			Subject:   "Max ID item",
			At:        time.Now().UTC(),
		}},
		Now: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("retire MaxInt64 from recovery range: %v", err)
	}
	rec := s.snapshot(scope).AddrRecovery["alice@example.org"]
	if rec == nil || !slices.Equal(rec.PendingRanges, []idRange{{Start: math.MaxInt64 - 2, End: math.MaxInt64 - 1}}) {
		t.Fatalf("unexpected PendingRanges after MaxInt64 retirement: %+v", rec)
	}
}

// TestAuditV2RangeModelRapid is a model-based rapid property test verifying
// addIDRange, removeIDsFromRanges, hasIDInRanges, and countIDRanges against an
// exact set model across normal and math.MaxInt64-adjacent IDs.
func TestAuditV2RangeModelRapid(t *testing.T) {
	var totalAdds, totalMerges, totalRemovals, totalSplits, totalMaxBoundary atomic.Int64

	rapid.Check(t, func(rt *rapid.T) {
		nearMax := rapid.Bool().Draw(rt, "nearMax")
		var base int64 = 1
		if nearMax {
			base = math.MaxInt64 - 30
		}
		model := make(map[int64]bool)
		var ranges []idRange

		steps := rapid.IntRange(8, 30).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			if rapid.Bool().Draw(rt, fmt.Sprintf("isAdd-%d", step)) {
				offset := rapid.Int64Range(0, 30).Draw(rt, fmt.Sprintf("addOff-%d", step))
				id := base + offset
				prevLen := len(ranges)
				ranges = addIDRange(ranges, id)
				model[id] = true
				totalAdds.Add(1)
				if len(ranges) < prevLen {
					totalMerges.Add(1)
				}
				if id == math.MaxInt64 {
					totalMaxBoundary.Add(1)
				}
			} else {
				nRem := rapid.IntRange(1, 5).Draw(rt, fmt.Sprintf("remCount-%d", step))
				rem := make([]int64, 0, nRem)
				for j := 0; j < nRem; j++ {
					offset := rapid.Int64Range(0, 30).Draw(rt, fmt.Sprintf("remOff-%d-%d", step, j))
					id := base + offset
					rem = append(rem, id)
					delete(model, id)
				}
				prevLen := len(ranges)
				ranges = removeIDsFromRanges(ranges, rem)
				totalRemovals.Add(1)
				if len(ranges) > prevLen {
					totalSplits.Add(1)
				}
			}

			// Invariant 1: canonical sorted, non-overlapping, non-adjacent ranges.
			for i, r := range ranges {
				if r.Start <= 0 || r.End < r.Start {
					rt.Fatalf("invalid range %+v in %+v", r, ranges)
				}
				if i > 0 && ranges[i-1].End >= r.Start-1 {
					rt.Fatalf("unsorted/overlapping/adjacent ranges: %+v", ranges)
				}
			}
			// Invariant 2: exact count matches model cardinality.
			if got, want := countIDRanges(ranges), len(model); got != want {
				rt.Fatalf("countIDRanges=%d want=%d ranges=%+v", got, want, ranges)
			}
			// Invariant 3: exact membership matches model for every point in window.
			for off := int64(0); off <= 30; off++ {
				id := base + off
				if hasIDInRanges(ranges, id) != model[id] {
					rt.Fatalf("membership mismatch for id=%d: range=%v model=%v ranges=%+v",
						id, hasIDInRanges(ranges, id), model[id], ranges)
				}
			}
		}
	})

	if totalAdds.Load() == 0 || totalMerges.Load() == 0 || totalRemovals.Load() == 0 || totalSplits.Load() == 0 || totalMaxBoundary.Load() == 0 {
		t.Fatalf("anti-vacuity check failed: adds=%d merges=%d removals=%d splits=%d maxBoundary=%d",
			totalAdds.Load(), totalMerges.Load(), totalRemovals.Load(), totalSplits.Load(), totalMaxBoundary.Load())
	}
}

// TestAuditV2RedactionBoundaryRapid checks that sanitizeBodyForDisplay never
// leaks verification links or codes across arbitrary truncation offsets and
// that redactSecrets scrubs credentials after every supported auth scheme.
func TestAuditV2RedactionBoundaryRapid(t *testing.T) {
	var linkStraddles, codeStraddles, schemeChecks atomic.Int64
	schemes := []string{"Bearer", "Basic", "Token", "ApiKey", "Api-Key", "OAuth", "Digest", "NTLM", "Negotiate"}

	rapid.Check(t, func(rt *rapid.T) {
		secretSlug := rapid.StringMatching(`[a-z0-9]{12,20}`).Draw(rt, "secretSlug")
		verifCode := rapid.StringMatching(`[0-9]{6,8}`).Draw(rt, "verifCode")
		link := "https://auth.example.com/magic/" + secretSlug

		padLen := rapid.IntRange(40, 120).Draw(rt, "padLen")
		body := strings.Repeat("x", padLen) + " " + link + " " + verifCode
		// Pick clip limit so it frequently lands inside the link or code.
		mode := rapid.IntRange(0, 2).Draw(rt, "mode")
		var maxRunes int
		switch mode {
		case 0:
			// Straddle the link secret slug.
			maxRunes = padLen + len(" https://auth.example.com/magic/") + rapid.IntRange(2, len(secretSlug)-1).Draw(rt, "linkCut")
			linkStraddles.Add(1)
		case 1:
			// Straddle the verification code.
			maxRunes = padLen + 1 + len(link) + 1 + rapid.IntRange(2, len(verifCode)-1).Draw(rt, "codeCut")
			codeStraddles.Add(1)
		default:
			maxRunes = padLen + len(link) + len(verifCode) + 32
		}

		out := sanitizeBodyForDisplay(body, "", maxRunes, verifCode, link, true)
		if strings.Contains(out, secretSlug[:6]) {
			rt.Fatalf("verification link slug prefix %q leaked in %q (maxRunes=%d)", secretSlug[:6], out, maxRunes)
		}
		if strings.Contains(out, verifCode[:4]) {
			rt.Fatalf("verification code prefix %q leaked in %q (maxRunes=%d)", verifCode[:4], out, maxRunes)
		}

		scheme := rapid.SampledFrom(schemes).Draw(rt, "scheme")
		cred := rapid.StringMatching(`[A-Za-z0-9._-]{10,18}`).Draw(rt, "cred")
		header := rapid.SampledFrom([]string{"Authorization", "Proxy-Authorization"}).Draw(rt, "header")
		rawLog := fmt.Sprintf("%s: %s %s trailing-ok", header, scheme, cred)
		redacted := redactSecrets(rawLog)
		schemeChecks.Add(1)
		if strings.Contains(redacted, cred) {
			rt.Fatalf("credential %q leaked for %s %s: %q", cred, header, scheme, redacted)
		}
		if !strings.Contains(redacted, "trailing-ok") {
			rt.Fatalf("trailing non-secret text stripped in %q", redacted)
		}
	})

	if linkStraddles.Load() == 0 || codeStraddles.Load() == 0 || schemeChecks.Load() == 0 {
		t.Fatalf("anti-vacuity check failed: linkStraddles=%d codeStraddles=%d schemeChecks=%d",
			linkStraddles.Load(), codeStraddles.Load(), schemeChecks.Load())
	}
}

// TestAuditV2StrictJSONSurrogatesRapid verifies checkStrictObject rejects all
// unpaired UTF-16 surrogates while accepting valid surrogate pairs and literal
// escaped backslashes before uD800.
func TestAuditV2StrictJSONSurrogatesRapid(t *testing.T) {
	var loneHighs, loneLows, validPairs, escapedLiterals atomic.Int64

	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.IntRange(0, 3).Draw(rt, "kind")
		switch kind {
		case 0: // lone high surrogate
			hi := rapid.IntRange(0xD800, 0xDBFF).Draw(rt, "hi")
			raw := []byte(fmt.Sprintf(`{"k":"\u%04X"}`, hi))
			loneHighs.Add(1)
			if err := checkStrictObject(raw, maxToolArgsBytes); err == nil {
				rt.Fatalf("accepted lone high surrogate %s", raw)
			}
		case 1: // lone low surrogate
			lo := rapid.IntRange(0xDC00, 0xDFFF).Draw(rt, "lo")
			raw := []byte(fmt.Sprintf(`{"k":"\u%04X"}`, lo))
			loneLows.Add(1)
			if err := checkStrictObject(raw, maxToolArgsBytes); err == nil {
				rt.Fatalf("accepted lone low surrogate %s", raw)
			}
		case 2: // valid surrogate pair
			hi := rapid.IntRange(0xD800, 0xDBFF).Draw(rt, "hi")
			lo := rapid.IntRange(0xDC00, 0xDFFF).Draw(rt, "lo")
			raw := []byte(fmt.Sprintf(`{"k":"\u%04X\u%04X"}`, hi, lo))
			validPairs.Add(1)
			if err := checkStrictObject(raw, maxToolArgsBytes); err != nil {
				rt.Fatalf("rejected valid surrogate pair %s: %v", raw, err)
			}
		case 3: // escaped backslash followed by literal uD800
			hi := rapid.IntRange(0xD800, 0xDBFF).Draw(rt, "hi")
			raw := []byte(fmt.Sprintf(`{"k":"\\u%04X"}`, hi))
			escapedLiterals.Add(1)
			if err := checkStrictObject(raw, maxToolArgsBytes); err != nil {
				rt.Fatalf("rejected literal escaped backslash %s: %v", raw, err)
			}
		}
	})

	if loneHighs.Load() == 0 || loneLows.Load() == 0 || validPairs.Load() == 0 || escapedLiterals.Load() == 0 {
		t.Fatalf("anti-vacuity check failed: loneHighs=%d loneLows=%d validPairs=%d escapedLiterals=%d",
			loneHighs.Load(), loneLows.Load(), validPairs.Load(), escapedLiterals.Load())
	}
}

// TestAuditV2BeginMetaRefreshSnapshotConcurrentRace exercises
// beginMetaRefreshSnapshot concurrently with re-init rotations to verify
// snapshot/epoch atomicity under -race without timed sleeps.
func TestAuditV2BeginMetaRefreshSnapshotConcurrentRace(t *testing.T) {
	a := newApp(true, nil)
	dir := t.TempDir()
	key1 := "hpcm_race_meta_snap_0001"
	key2 := "hpcm_race_meta_snap_0002"
	cfg1 := `{"base_url":"https://node-a.example.com"}`
	cfg2 := `{"base_url":"https://box-1.example.com"}`

	if _, err := a.init(nil, auditInitParams(t, dir, cfg1, key1), nil); err != nil {
		t.Fatalf("initial init: %v", err)
	}

	var snapshots, rotations atomic.Int64
	start := make(chan struct{})
	var wg sync.WaitGroup

	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := 0; i < 60; i++ {
				snap, seq := a.beginMetaRefreshSnapshot()
				if snap.authEpoch == 0 || seq == 0 {
					t.Errorf("invalid epoch/seq from beginMetaRefreshSnapshot: epoch=%d seq=%d", snap.authEpoch, seq)
					return
				}
				if snap.client != nil && snap.client.configured() {
					// client baseURL and cfg BaseURL must always match within the atomic snapshot.
					if snap.client.baseURL != snap.cfg.BaseURL {
						t.Errorf("mismatched client.baseURL=%q vs cfg.BaseURL=%q in atomic snapshot", snap.client.baseURL, snap.cfg.BaseURL)
						return
					}
				}
				snapshots.Add(1)
			}
		}()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 40; i++ {
			if i%2 == 0 {
				_, _ = a.init(nil, auditInitParams(t, dir, cfg2, key2), nil)
			} else {
				_, _ = a.init(nil, auditInitParams(t, dir, cfg1, key1), nil)
			}
			rotations.Add(1)
		}
	}()

	close(start)
	wg.Wait()

	if snapshots.Load() != 240 || rotations.Load() != 40 {
		t.Fatalf("unexpected concurrency counts: snapshots=%d rotations=%d", snapshots.Load(), rotations.Load())
	}
}
