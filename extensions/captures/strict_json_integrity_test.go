package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

var testNotifyOccurrenceKeyPattern = regexp.MustCompile(`^[a-zA-Z0-9._:+-]{1,192}$`)

func assertValidKBDocID(t *testing.T, id wire.KBDocID) {
	t.Helper()
	raw := string(id)
	if len(raw) == 0 || len(raw) > 120 || strings.Contains(raw, "..") {
		t.Fatalf("invalid KBDocID length or traversal: %q", raw)
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		alnum := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
		sep := c == '.' || c == '_' || c == '-'
		if !alnum && !sep {
			t.Fatalf("invalid KBDocID character %q in %q", c, raw)
		}
		if (i == 0 || i == len(raw)-1) && !alnum {
			t.Fatalf("invalid KBDocID boundary character %q in %q", c, raw)
		}
	}
}

func TestSecurityClassifierStrictJSONFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{
			name: "case-folded categories overwrite",
			raw:  `{"action":"keep","title":"Annual lab panel","deep":false,"categories":["health"],"Categories":[]}`,
		},
		{
			name: "unicode case-folded categories collision",
			raw:  `{"action":"keep","title":"Annual lab panel","deep":false,"categories":["health"],"categorie\u017f":[]}`,
		},
		{
			name: "duplicate exact categories overwrite",
			raw:  `{"action":"keep","title":"Annual lab panel","deep":false,"categories":["health"],"categories":[]}`,
		},
		{
			name: "non-canonical casing categories only",
			raw:  `{"action":"keep","title":"Annual lab panel","deep":false,"Categories":[]}`,
		},
		{
			name: "case-folded title duplicate",
			raw:  `{"action":"keep","title":"Safe","Title":"Other","deep":false,"categories":[]}`,
		},
		{
			name: "duplicate action",
			raw:  `{"action":"keep","action":"research","title":"Note","deep":false,"categories":[]}`,
		},
		{
			name: "nested duplicate key in extra object",
			raw:  `{"action":"keep","title":"Note","deep":false,"categories":[],"meta":{"a":1,"A":2}}`,
		},
		{
			name: "unpaired high surrogate in title",
			raw:  `{"action":"keep","title":"Note \uD800","deep":false,"categories":[]}`,
		},
		{
			name: "unpaired low surrogate in title",
			raw:  `{"action":"keep","title":"Note \uDC00","deep":false,"categories":[]}`,
		},
		{
			name: "high surrogate followed by non-low escape",
			raw:  `{"action":"keep","title":"Note \uD800\u0041","deep":false,"categories":[]}`,
		},
		{
			name: "raw invalid utf8 byte",
			raw:  "{\"action\":\"keep\",\"title\":\"Note \xff\",\"deep\":false,\"categories\":[]}",
		},
		{
			name: "bare null action",
			raw:  `{"action":null,"title":"Note","deep":false,"categories":[]}`,
		},
		{
			name: "bare null title",
			raw:  `{"action":"keep","title":null,"deep":false,"categories":[]}`,
		},
		{
			name: "bare null deep",
			raw:  `{"action":"keep","title":"Note","deep":null,"categories":[]}`,
		},
		{
			name: "null item in categories",
			raw:  `{"action":"keep","title":"Note","deep":false,"categories":[null]}`,
		},
		{
			name: "trailing json object",
			raw:  `{"action":"keep","title":"Note","deep":false,"categories":[]}{"extra":true}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := &scriptedModel{answer: tc.raw}
			got, err := newModelClassifier(model).Classify(t.Context(), Capture{Source: SourceWeb, Text: "private medical visit"})
			if err == nil {
				t.Fatalf("%s accepted as valid classification %+v", tc.name, got)
			}
		})
	}

	// Valid UTF-16 surrogate pair and harmless extra property must still decode cleanly.
	validRaw := `{"action":"keep","title":"Trail run \uD83D\uDE00","deep":false,"categories":[],"extra":{"ok":true}}`
	got, err := newModelClassifier(&scriptedModel{answer: validRaw}).Classify(t.Context(), Capture{Source: SourceWeb, Text: "trail run"})
	if err != nil {
		t.Fatalf("valid surrogate pair rejected: %v", err)
	}
	if !got.Tagged || got.Title != "Trail run \U0001F600" || len(got.Categories) != 0 {
		t.Fatalf("unexpected classification: %+v", got)
	}

	// Nil receiver or nil model must return errClassifierUnavailable without panicking.
	var nilClassifier *modelClassifier
	if _, err := nilClassifier.Classify(t.Context(), Capture{Text: "note"}); !errors.Is(err, errClassifierUnavailable) {
		t.Fatalf("nil classifier err = %v, want errClassifierUnavailable", err)
	}
	if _, err := newModelClassifier(nil).Classify(t.Context(), Capture{Text: "note"}); !errors.Is(err, errClassifierUnavailable) {
		t.Fatalf("nil model err = %v, want errClassifierUnavailable", err)
	}
}

func TestSecurityRecordStoreCorruptionAndBounds(t *testing.T) {
	ctx := t.Context()
	scope := testRecordScope()
	now := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)

	t.Run("non-canonical base64 with newline rejected", func(t *testing.T) {
		hub := newMemoryRecordHub()
		store, err := newHubRecordStore(hub, scope)
		if err != nil {
			t.Fatal(err)
		}
		c := testRecordCapture("cap_b64_nl", "op-b64-nl-00001", now)
		if _, _, err := store.Insert(ctx, scope, c); err != nil {
			t.Fatal(err)
		}
		hub.mu.Lock()
		rec := hub.rows[recordCollectionCaptures][string(c.ID)]
		rec.DataB64 = rec.DataB64[:8] + "\n" + rec.DataB64[8:]
		hub.rows[recordCollectionCaptures][string(c.ID)] = rec
		hub.mu.Unlock()

		if _, _, err := store.GetByOperation(ctx, scope, c.ClientOperationID); err == nil {
			t.Fatal("non-canonical base64 containing newline was accepted")
		}
	})

	t.Run("record key and payload id mismatch rejected", func(t *testing.T) {
		hub := newMemoryRecordHub()
		store, err := newHubRecordStore(hub, scope)
		if err != nil {
			t.Fatal(err)
		}
		cA := testRecordCapture("cap_alpha", "op-alpha-000001", now)
		cB := testRecordCapture("cap_beta", "op-beta-0000001", now.Add(time.Second))
		if _, _, err := store.Insert(ctx, scope, cA); err != nil {
			t.Fatal(err)
		}
		if _, _, err := store.Insert(ctx, scope, cB); err != nil {
			t.Fatal(err)
		}
		// Corrupt pending["cap_alpha"] so its JSON claims id="cap_beta".
		mismatched, err := marshalRecordJSON(cB)
		if err != nil {
			t.Fatal(err)
		}
		hub.mu.Lock()
		rec := hub.rows[recordCollectionPending][string(cA.ID)]
		rec.DataB64 = base64.StdEncoding.EncodeToString(mismatched)
		hub.rows[recordCollectionPending][string(cA.ID)] = rec
		hub.mu.Unlock()

		if _, err := store.Pending(ctx, scope, 10); err == nil {
			t.Fatal("Pending accepted a record whose payload id did not match its storage key")
		}
	})

	t.Run("operation index pointing to different operation id rejected", func(t *testing.T) {
		hub := newMemoryRecordHub()
		store, err := newHubRecordStore(hub, scope)
		if err != nil {
			t.Fatal(err)
		}
		cA := testRecordCapture("cap_op_a", "op-origin-aaaa1", now)
		cB := testRecordCapture("cap_op_b", "op-origin-bbbb2", now.Add(time.Second))
		if _, _, err := store.Insert(ctx, scope, cA); err != nil {
			t.Fatal(err)
		}
		if _, _, err := store.Insert(ctx, scope, cB); err != nil {
			t.Fatal(err)
		}
		// Repoint operations[cA.ClientOperationID] to cB.ID.
		badLink, err := marshalRecordJSON(operationLink{CaptureID: cB.ID})
		if err != nil {
			t.Fatal(err)
		}
		hub.mu.Lock()
		rec := hub.rows[recordCollectionOperations][string(cA.ClientOperationID)]
		rec.DataB64 = base64.StdEncoding.EncodeToString(badLink)
		hub.rows[recordCollectionOperations][string(cA.ClientOperationID)] = rec
		hub.mu.Unlock()

		if got, _, err := store.GetByOperation(ctx, scope, cA.ClientOperationID); err == nil {
			t.Fatalf("GetByOperation returned mismatched capture %+v", got)
		}
	})

	t.Run("negative list limit returns empty without scanning", func(t *testing.T) {
		hub := newMemoryRecordHub()
		store, err := newHubRecordStore(hub, scope)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := store.Insert(ctx, scope, testRecordCapture("cap_neg_1", "op-neg-limit-01", now)); err != nil {
			t.Fatal(err)
		}
		rows, err := store.List(ctx, scope, Filter{Statuses: ActiveStatuses(), Limit: -5})
		if err != nil {
			t.Fatalf("List negative limit err = %v", err)
		}
		if len(rows) != 0 {
			t.Fatalf("List negative limit returned %d rows, want 0", len(rows))
		}
	})
}

func TestSecurityClassifyPendingNoWritebackAfterCancelOnSuccess(t *testing.T) {
	store := newFixtureStore()
	ctx, cancel := context.WithCancel(t.Context())
	service := newTestService(t, store, WithClassifier(classifierFunc(func(ctx context.Context, _ Capture) (Classification, error) {
		// Simulate cancellation arriving right as the model call succeeds.
		cancel()
		return Classification{Title: "Should not persist", Action: "keep", Tagged: true}, nil
	})))

	if _, err := service.Create(t.Context(), validCreate("op-cancel-writeback-1", "pending note")); err != nil {
		t.Fatal(err)
	}
	batch, err := service.ClassifyPending(ctx, sortBatchMost)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("ClassifyPending err = %v (batch=%+v), want context.Canceled", err, batch)
	}
	row, found, err := store.GetByOperation(t.Context(), testScope, "op-cancel-writeback-1")
	if err != nil || !found {
		t.Fatalf("GetByOperation: found=%v err=%v", found, err)
	}
	if row.Status != StatusNew || row.Classification.Tagged {
		t.Fatalf("cancelled ClassifyPending persisted classification: %+v", row)
	}
}

type captureNotifyClient struct {
	mu   sync.Mutex
	reqs []ext.NotifyRequest
}

func (c *captureNotifyClient) SendNotify(_ context.Context, req ext.NotifyRequest) (ext.NotifyResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reqs = append(c.reqs, req)
	return ext.NotifyResult{Sent: true}, nil
}

func (c *captureNotifyClient) lastKey(t *testing.T) wire.NotifyOccurrenceKey {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.reqs) == 0 {
		t.Fatal("expected SendNotify call")
	}
	return c.reqs[len(c.reqs)-1].OccurrenceKey
}

func TestSecurityFilerAndNoticeSafeIdentifiersAndNilGuards(t *testing.T) {
	now := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	okHub := stubRuntimeInfo{info: wire.HubInfo{Locale: "en", Capabilities: []string{capabilityNotifyOccurrences}}}
	notifySink := &captureNotifyClient{}
	notifier := &hubNotifier{hub: okHub, client: notifySink}

	// Standard capture IDs keep their canonical human-readable prefix.
	normalDoc := captureDocument(Capture{ID: "cap_0123456789abcdef", Text: "hello", CreatedAt: now}, "en")
	if normalDoc.ID != "captures-cap_0123456789abcdef" {
		t.Fatalf("normal doc ID = %q", normalDoc.ID)
	}
	if err := notifier.NotifySorted(t.Context(), Capture{ID: "cap_0123456789abcdef", Status: StatusSorted, Classification: Classification{Tagged: true, Title: "ok"}}); err != nil {
		t.Fatal(err)
	}
	if got := notifySink.lastKey(t); got != "sorted:cap_0123456789abcdef" {
		t.Fatalf("normal occurrence key = %q", got)
	}

	hostileIDs := []CaptureID{
		"",
		"../etc/passwd",
		"cap..traversal",
		"cap/with/slash",
		"cap\\backslash",
		"cap with spaces",
		"cap_trailing-",
		"cap_trailing.",
		"cap_trailing_",
		CaptureID("cap_" + strings.Repeat("a", 200)),
		"cap_\x00ctrl",
	}
	for _, id := range hostileIDs {
		doc := captureDocument(Capture{ID: id, Text: "note", CreatedAt: now}, "en")
		assertValidKBDocID(t, doc.ID)
		rawDoc, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.ValidateJSON("KBPutDocParams", rawDoc); err != nil {
			t.Fatalf("id %q produced schema-invalid KBPutDocParams: %v", id, err)
		}
		// Deterministic across retries.
		if doc2 := captureDocument(Capture{ID: id, Text: "note", CreatedAt: now}, "en"); doc2.ID != doc.ID {
			t.Fatalf("captureDocID not deterministic for %q: %q vs %q", id, doc.ID, doc2.ID)
		}

		if err := notifier.NotifySorted(t.Context(), Capture{ID: id, Status: StatusSorted, Classification: Classification{Tagged: true, Title: "ok"}}); err != nil {
			t.Fatalf("NotifySorted(%q) err = %v", id, err)
		}
		occ := notifySink.lastKey(t)
		if !testNotifyOccurrenceKeyPattern.MatchString(string(occ)) {
			t.Fatalf("id %q produced invalid NotifyOccurrenceKey %q", id, occ)
		}
		if err := notifier.NotifySorted(t.Context(), Capture{ID: id, Status: StatusSorted, Classification: Classification{Tagged: true, Title: "ok"}}); err != nil {
			t.Fatalf("NotifySorted retry(%q) err = %v", id, err)
		}
		if occ2 := notifySink.lastKey(t); occ2 != occ {
			t.Fatalf("NotifyOccurrenceKey not deterministic for %q: %q vs %q", id, occ, occ2)
		}
	}

	// Nil guards must fail cleanly without panicking.
	var nilFiler *kbFiler
	if _, err := nilFiler.File(t.Context(), Capture{ID: "cap_1", Text: "x"}); !errors.Is(err, errFilerUnavailable) {
		t.Fatalf("nil kbFiler err = %v, want errFilerUnavailable", err)
	}
	if _, err := (&kbFiler{}).File(t.Context(), Capture{ID: "cap_1", Text: "x"}); !errors.Is(err, errFilerUnavailable) {
		t.Fatalf("nil kb docWriter err = %v, want errFilerUnavailable", err)
	}
	var nilNotifier *hubNotifier
	if err := nilNotifier.NotifySorted(t.Context(), Capture{ID: "cap_1"}); !errors.Is(err, errNoticeUnavailable) {
		t.Fatalf("nil hubNotifier err = %v, want errNoticeUnavailable", err)
	}
	if err := (&hubNotifier{}).NotifySorted(t.Context(), Capture{ID: "cap_1"}); !errors.Is(err, errNoticeUnavailable) {
		t.Fatalf("empty hubNotifier err = %v, want errNoticeUnavailable", err)
	}
}

func TestSecurityCaptureSafeTrackURLValidationAndSafeTitleRedaction(t *testing.T) {
	// Control-only FiledTo.Track must fall back to Classification.Track rather than returning ("", true).
	withFallback := Capture{
		Classification: Classification{Tagged: true, Track: "work"},
		FiledTo:        &FiledTo{Track: "\x01\x07"},
	}
	if track, ok := withFallback.SafeTrack(); !ok || track != "work" {
		t.Fatalf("SafeTrack with control-only FiledTo.Track = (%q, %v), want (\"work\", true)", track, ok)
	}
	withoutFallback := Capture{
		Classification: Classification{Tagged: true},
		FiledTo:        &FiledTo{Track: "\x01\x07"},
	}
	if track, ok := withoutFallback.SafeTrack(); ok || track != "" {
		t.Fatalf("SafeTrack with control-only FiledTo.Track and no fallback = (%q, %v), want (\"\", false)", track, ok)
	}

	// Empty hostname, whitespace, and Unicode C1 control chars in URL must be rejected.
	for _, tc := range []struct {
		name string
		url  string
	}{
		{"port only empty hostname", "https://:443/path"},
		{"userinfo port only", "https://alice:pass@:8080/path"},
		{"space in path", "https://example.com/a b"},
		{"c1 control nel", "https://example.com/doc\u0085x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := normalizeCreate(CreateInput{
				ClientOperationID: "op-url-check-0001",
				Source:            string(SourceWeb),
				Kind:              string(KindURL),
				URL:               tc.url,
			})
			if !errors.Is(err, ErrInvalidCapture) {
				t.Fatalf("%s (%q): err = %v, want ErrInvalidCapture", tc.name, tc.url, err)
			}
		})
	}

	// Valid RFC 5737 IPv4 URL must still be accepted.
	if _, err := normalizeCreate(CreateInput{
		ClientOperationID: "op-url-check-0002",
		Source:            string(SourceWeb),
		Kind:              string(KindURL),
		URL:               "https://203.0.113.10:8443/notes",
	}); err != nil {
		t.Fatalf("valid RFC 5737 URL rejected: %v", err)
	}

	// SafeTitle falling back to Capture.URL must strip embedded userinfo, query, and fragment.
	credURL := "https://alice:demo-pass@example.com/docs/plan?code=demo-val#frag-val"
	c := Capture{
		ID:             "cap_cred_url",
		Status:         StatusFiled,
		Kind:           KindURL,
		URL:            credURL,
		Classification: Classification{Tagged: true},
	}
	safeTitle, ok := c.SafeTitle()
	if !ok {
		t.Fatal("SafeTitle returned ok=false for non-sensitive URL capture")
	}
	if safeTitle != "https://example.com/docs/plan" {
		t.Fatalf("SafeTitle = %q, want %q", safeTitle, "https://example.com/docs/plan")
	}
	for _, forbidden := range []string{"alice", "demo-pass", "demo-val", "frag-val"} {
		if strings.Contains(safeTitle, forbidden) {
			t.Fatalf("SafeTitle leaked %q in %q", forbidden, safeTitle)
		}
	}
	_, noticeBody := noticeText(c, "en")
	for _, forbidden := range []string{"alice", "demo-pass", "demo-val", "frag-val"} {
		if strings.Contains(noticeBody, forbidden) {
			t.Fatalf("noticeText leaked %q in %q", forbidden, noticeBody)
		}
	}
	// Malformed legacy URL with embedded credentials must fail closed rather than echo raw input.
	malformed := Capture{
		ID:             "cap_bad_cred_url",
		Status:         StatusFiled,
		Kind:           KindURL,
		URL:            "https://alice:demo-pass@bad host/docs?code=demo-val",
		Classification: Classification{Tagged: true},
	}
	if title, ok := malformed.SafeTitle(); ok || title != "" {
		t.Fatalf("malformed URL SafeTitle = (%q, %v), want (\"\", false)", title, ok)
	}
}

func TestSecurityQuickCapabilityConcurrentNoRace(t *testing.T) {
	var capState quickCapability
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 200 {
				if (id+i)%2 == 0 {
					capState.record([]string{wire.HubCapabilityQuickActions})
				} else {
					capState.record(nil)
				}
				_ = capState.unsupported()
			}
		}(g)
	}
	wg.Wait()
}

func TestSecurityMultiSeedPropertyInvariants(t *testing.T) {
	const (
		seedCount = 16
		steps     = 64
	)
	alphabet := []byte("abcXYZ012._-/: \\@?#\x00\x07\xff")
	okHub := stubRuntimeInfo{info: wire.HubInfo{Locale: "en", Capabilities: []string{capabilityNotifyOccurrences}}}
	notifySink := &captureNotifyClient{}
	notifier := &hubNotifier{hub: okHub, client: notifySink}
	for seed := range uint64(seedCount) {
		rng := rand.New(rand.NewPCG(seed+1, seed*7+13))
		var (
			checkedIDs   int
			rejectedJSON int
			checkedURLs  int
		)
		for range steps {
			// 1. Arbitrary capture IDs always yield schema-valid KBDocID and NotifyOccurrenceKey.
			n := rng.IntN(220)
			buf := make([]byte, n)
			for i := range buf {
				buf[i] = alphabet[rng.IntN(len(alphabet))]
			}
			id := CaptureID(string(buf))
			doc := captureDocument(Capture{ID: id, Text: "note", CreatedAt: time.Unix(1767000000, 0).UTC()}, "en")
			assertValidKBDocID(t, doc.ID)
			if err := notifier.NotifySorted(t.Context(), Capture{ID: id, Status: StatusSorted, Classification: Classification{Tagged: true, Title: "ok"}}); err != nil {
				t.Fatalf("seed %d: NotifySorted failed: %v", seed, err)
			}
			if !testNotifyOccurrenceKeyPattern.MatchString(string(notifySink.lastKey(t))) {
				t.Fatalf("seed %d: invalid NotifyOccurrenceKey for %q", seed, id)
			}
			checkedIDs++

			// 2. Duplicate / case-folded categories overwrite payloads always fail closed.
			cat := sortCategories[rng.IntN(len(sortCategories))]
			var payload string
			switch rng.IntN(3) {
			case 0:
				payload = `{"action":"keep","title":"x","deep":false,"categories":["` + cat + `"],"Categories":[]}`
			case 1:
				payload = `{"action":"keep","title":"x","deep":false,"categories":["` + cat + `"],"categories":[]}`
			default:
				payload = `{"action":"keep","title":"x\uD800","deep":false,"categories":[]}`
			}
			if _, err := newModelClassifier(&scriptedModel{answer: payload}).Classify(t.Context(), Capture{Text: "x"}); err == nil {
				t.Fatalf("seed %d: classifier accepted hostile payload %s", seed, payload)
			}
			rejectedJSON++

			// 3. URL credential stripping invariant on SafeTitle.
			host := "203.0.113." + string(byte('1'+rng.IntN(8)))
			rawURL := "https://u" + string(byte('a'+rng.IntN(26))) + ":p" + string(byte('a'+rng.IntN(26))) + "@" + host + "/p?k=secretval#f"
			c := Capture{URL: rawURL, Classification: Classification{Tagged: true}}
			title, ok := c.SafeTitle()
			if !ok || strings.Contains(title, "@") || strings.Contains(title, "secretval") || strings.Contains(title, "#f") || !utf8.ValidString(title) {
				t.Fatalf("seed %d: SafeTitle leaked URL credentials or invalid utf8: %q (ok=%v)", seed, title, ok)
			}
			checkedURLs++
		}
		if checkedIDs != steps || rejectedJSON != steps || checkedURLs != steps {
			t.Fatalf("seed %d: anti-vacuity counter mismatch", seed)
		}
	}
}
