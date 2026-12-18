package proposalbrief

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func longBody() string {
	return "We propose to adopt the new review flow. The team will roll it out in two stages and keep the old path available."
}

func TestPrepareDocumentReturnsPrechecks(t *testing.T) {
	h := newBriefHandler()
	res, err := h.Prepare(context.Background(), wire.OutboundPrepareParams{
		Surface: "document", Purpose: "review", Text: longBody(),
	})
	if err != nil {
		t.Fatal(err)
	}
	codes := map[string]bool{}
	for _, a := range res.Annotations {
		codes[a.Code] = true
		if a.Severity != "soft" && a.Severity != "info" {
			t.Fatalf("bad severity %q", a.Severity)
		}
	}
	if !codes["brief.objective_missing"] {
		t.Fatalf("expected objective_missing annotation, got %+v", res.Annotations)
	}
	if res.Text != "" {
		t.Fatalf("already-normal body should yield no candidate text, got %q", res.Text)
	}
	if got := h.stats.snapshot(); got.PrepareCalls != 1 || got.Prechecks != int64(len(res.Annotations)) {
		t.Fatalf("stats = %+v", got)
	}
}

func TestPrepareSignoffFlagsUnstatedDecision(t *testing.T) {
	h := newBriefHandler()
	res, err := h.Prepare(context.Background(), wire.OutboundPrepareParams{
		Surface: "document", Purpose: "signoff", Ask: "Please approve", Text: longBody(),
	})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range res.Annotations {
		if a.Code == "brief.decision_unstated" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected decision_unstated for a sign-off without the word decision: %+v", res.Annotations)
	}
}

func TestPrepareNormalizesDocumentWhitespace(t *testing.T) {
	h := newBriefHandler()
	raw := "Title   \n\n\n\nBody line   \n"
	res, err := h.Prepare(context.Background(), wire.OutboundPrepareParams{
		Surface: "document", Purpose: "inform", Ask: "summarize", Text: raw,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text == "" {
		t.Fatal("expected a normalized candidate")
	}
	if strings.Contains(res.Text, "\n\n\n") || strings.HasSuffix(res.Text, " ") {
		t.Fatalf("normalization did not collapse blank lines/trailing spaces: %q", res.Text)
	}
	if res.Text != "Title\n\nBody line" {
		t.Fatalf("normalized = %q", res.Text)
	}
}

func TestPrepareRejectsInvalidDocumentContext(t *testing.T) {
	cases := []struct {
		name   string
		params wire.OutboundPrepareParams
	}{
		{"empty body", wire.OutboundPrepareParams{Surface: "document", Purpose: "review", Text: "  "}},
		{"unknown purpose", wire.OutboundPrepareParams{Surface: "document", Purpose: "celebrate", Text: longBody()}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newBriefHandler()
			_, err := h.Prepare(context.Background(), tc.params)
			var coded *ext.Error
			if !errors.As(err, &coded) || coded.Code != "invalid_params" {
				t.Fatalf("want invalid_params, got %v", err)
			}
		})
	}
}

func TestPrepareAcceptsCoreIntentPurposes(t *testing.T) {
	// Every Core visiblewrite IntentPurpose string must pass the gate; the
	// proposal_review value is the engine's primary generation trigger and must
	// not be rejected as unknown. Matching is case/space tolerant like Core's
	// ParseIntentPurpose.
	for _, purpose := range []string{"inform", "ask", "review", "signoff", "proposal_review", "PROPOSAL_REVIEW"} {
		h := newBriefHandler()
		_, err := h.Prepare(context.Background(), wire.OutboundPrepareParams{
			Surface: "document", Purpose: purpose, Text: longBody(),
		})
		if err != nil {
			t.Fatalf("purpose %q must be accepted, got %v", purpose, err)
		}
	}
}

func TestPrepareIgnoresMessageSurface(t *testing.T) {
	h := newBriefHandler()
	res, err := h.Prepare(context.Background(), wire.OutboundPrepareParams{
		Surface: "message", Purpose: "inform", Text: "hi",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Annotations) != 0 || res.Text != "" {
		t.Fatalf("message calls must be ignored by the document extension: %+v", res)
	}
}

func TestObserveLedgerCountsDocWrites(t *testing.T) {
	h := newBriefHandler()
	ev := func(ref string) wire.OutboundObserveParams {
		return wire.OutboundObserveParams{
			Surface: "document", Kind: "doc_write", DocRef: ref, Timestamp: time.Now(),
		}
	}
	if err := h.Observe(context.Background(), ev("doc-1")); err != nil {
		t.Fatal(err)
	}
	if err := h.Observe(context.Background(), ev("doc-1")); err != nil {
		t.Fatal(err)
	}
	if err := h.Observe(context.Background(), ev("doc-2")); err != nil {
		t.Fatal(err)
	}
	// Other surfaces/kinds are ignored.
	if err := h.Observe(context.Background(), wire.OutboundObserveParams{Surface: "message", Kind: "sent"}); err != nil {
		t.Fatal(err)
	}
	if got := h.stats.snapshot(); got.DocWrites != 3 {
		t.Fatalf("stats = %+v, want 3 doc writes", got)
	}
	if _, count, ok := h.writes.Lookup("doc-1"); !ok || count != 2 {
		t.Fatalf("doc-1 count = %d ok=%v, want 2", count, ok)
	}
	if _, count, ok := h.writes.Lookup("doc-2"); !ok || count != 1 {
		t.Fatalf("doc-2 count = %d ok=%v, want 1", count, ok)
	}
}

func TestObserveRequiresDocRef(t *testing.T) {
	h := newBriefHandler()
	err := h.Observe(context.Background(), wire.OutboundObserveParams{Surface: "document", Kind: "doc_write"})
	var coded *ext.Error
	if !errors.As(err, &coded) || coded.Code != "invalid_params" {
		t.Fatalf("want invalid_params for missing doc_ref, got %v", err)
	}
	if got := h.stats.snapshot(); got.DocWrites != 0 {
		t.Fatalf("rejected event must not be ledgered: %+v", got)
	}
}

func TestObserveLedgerBoundsDistinctDocs(t *testing.T) {
	h := newBriefHandler()
	// Exercise the anonymous ledger's own capacity with a smaller cap so the
	// test stays fast while proving FIFO bound behavior through Observe.
	h.writes.maxCap = 256
	for i := 0; i < 306; i++ {
		if err := h.Observe(context.Background(), wire.OutboundObserveParams{
			Surface: "document", Kind: "doc_write", DocRef: "doc-" + strconv.Itoa(i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if got := h.writes.Len(); got > 256 {
		t.Fatalf("ledger keys = %d, bound 256", got)
	}
	if got := h.stats.snapshot(); got.DocWrites != 306 {
		t.Fatalf("total = %d, want every event counted", got.DocWrites)
	}
}

func TestObserveNeverRetainsRawReference(t *testing.T) {
	h := newBriefHandler()
	const secretToken = "DOCTOKENRAWSECRET999"
	rawURL := "https://team.feishu.cn/docx/" + secretToken
	if err := h.Observe(context.Background(), wire.OutboundObserveParams{
		Surface: "document", Kind: "doc_write", DocRef: rawURL,
	}); err != nil {
		t.Fatal(err)
	}
	for key := range h.writes.snapshotCounts() {
		if strings.Contains(key, secretToken) || strings.Contains(key, "feishu") || strings.Contains(key, "http") {
			t.Fatalf("ledger retained non-anonymous key %q", key)
		}
	}
}

func TestLedgerConcurrent(t *testing.T) {
	stats := newLedger()
	writes := newWriteLedger(time.Now)
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			stats.recordDocWrite()
			stats.recordPrepare()
			writes.Record("doc-shared", time.Now())
		}()
	}
	wg.Wait()
	got := stats.snapshot()
	if got.DocWrites != 32 || got.PrepareCalls != 32 {
		t.Fatalf("concurrent stats = %+v", got)
	}
	if _, count, ok := writes.Lookup("doc-shared"); !ok || count != 32 {
		t.Fatalf("concurrent writes count = %d ok=%v", count, ok)
	}
}
