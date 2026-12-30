package memsrc

import (
	"math"
	"testing"
	"time"
)

func TestTokenizeRecallQueryTerms_OccRunsPreserveRepeatedCJKBigramAdjacency(t *testing.T) {
	// Construct a contiguous CJK run AB CD AB EF where AB repeats.
	// Bigrams in occurrence order: AB(0), BC(1), CD(2), DA(3), AB(0), BE(4), EF(5).
	rA, rB, rC, rD, rE, rF := rune(0x7400), rune(0x7401), rune(0x7402), rune(0x7403), rune(0x7404), rune(0x7405)
	query := string([]rune{rA, rB, rC, rD, rA, rB, rE, rF})

	terms, occRuns := TokenizeRecallQueryTerms(query)
	if len(terms) != 6 {
		t.Fatalf("len(terms) = %d, want 6 deduplicated bigrams (%+v)", len(terms), terms)
	}
	if len(occRuns) != 1 {
		t.Fatalf("len(occRuns) = %d, want 1", len(occRuns))
	}
	wantRun := []int{0, 1, 2, 3, 0, 4, 5}
	if len(occRuns[0]) != len(wantRun) {
		t.Fatalf("occRuns[0] = %v, want %v", occRuns[0], wantRun)
	}
	for i := range wantRun {
		if occRuns[0][i] != wantRun[i] {
			t.Fatalf("occRuns[0] = %v, want %v", occRuns[0], wantRun)
		}
	}

	// AB(0), CD(2), EF(5) are frequent real words; BC(1), DA(3), BE(4) are low-DF seams.
	// Previously, dedup dropped the second AB so DA(3) lacked rightDF and BE(4) lacked leftDF.
	df := []int{600, 12, 700, 10, 11, 650}
	weights := []int{450, 900, 430, 910, 905, 440}
	SuppressRecallBigramValleys(occRuns, df, weights)

	if weights[0] != 450 || weights[2] != 430 || weights[5] != 440 {
		t.Fatalf("real-word weights altered: %v", weights)
	}
	if weights[1] != 0 || weights[3] != 0 || weights[4] != 0 {
		t.Fatalf("cross-word seams around repeated bigram not suppressed: weights=%v (want indices 1,3,4 == 0)", weights)
	}
}

func TestRecallUniformContentScoring_NoFreeTextAnchorBoost(t *testing.T) {
	items := []RecallItem{
		{
			ID: "anchor-only", Kind: RecallKindEntityFact, Domain: WireDomainWork,
			Rank: 720, SourceRef: "quorumdrift", Text: "general operational note",
			Triggers: &RecallTriggers{TaskHint: "quorumdrift", Entities: []string{"quorumdrift"}},
		},
		{
			ID: "body-only", Kind: RecallKindEntityFact, Domain: WireDomainWork,
			Rank: 720, Text: "quorumdrift observed during rollout",
		},
	}
	idx := &RecallIndex{items: items}
	stats := &RecallCorpusStats{TotalDocs: 600, TermDF: []int{2}}
	resp := SelectRecallWithStats(RecallRequest{
		Trigger: RecallTriggerTurnOpen, Domain: WireDomainWork,
		Query: "quorumdrift",
	}, idx, nil, stats, nil, time.Now())

	if len(resp.Items) != 2 {
		t.Fatalf("got %d items, want 2: %+v", len(resp.Items), resp.Items)
	}
	if resp.Items[0].Score != resp.Items[1].Score {
		t.Fatalf("anchor-only score (%d) != body-only score (%d); free-text anchor boost must be removed",
			resp.Items[0].Score, resp.Items[1].Score)
	}
}

func TestRecallContentScorer_CosineQueryLengthNormalization(t *testing.T) {
	// Build 16 non-overlapping query terms with weight 1000 each -> queryBudget = 16000.
	// Cosine normalization factor: sqrt(4000 / 16000) = 0.5.
	terms := make([]RecallQueryTerm, 16)
	weights := make([]int, 16)
	df := make([]int, 16)
	for i := range terms {
		terms[i] = RecallQueryTerm{Token: "term" + string(rune('a'+i))}
		weights[i] = 1000
		df[i] = 1
	}

	scorer := NewRecallContentScorer(terms, weights, df, nil, nil, 1000)
	if scorer.QueryBudget() != 16000 {
		t.Fatalf("QueryBudget() = %d, want 16000", scorer.QueryBudget())
	}
	if math.Abs(scorer.NormScale()-0.5) > 1e-9 {
		t.Fatalf("NormScale() = %v, want 0.5", scorer.NormScale())
	}

	// Weak 1-term or 1-term+small-overlap (raw 1000 -> normalized 500 < 820) must be rejected.
	// Even 2 terms with raw 1600 -> normalized 800 < 820 must be rejected (old 6000*16%=960 cap let 1000+ pass).
	weakWeights := make([]int, 16)
	for i := range weakWeights {
		weakWeights[i] = 800
	}
	weakScorer := NewRecallContentScorer(terms, weakWeights, df, nil, nil, 1000)
	// queryBudget = 12800, normScale = sqrt(4000/12800) ≈ 0.559017
	// 2 hits => raw 1600 => normalized round(894.4) = 894 >= 820 (passes)
	// Let's test 2 hits of weight 500 inside a 16000-budget query: raw 1000 => normalized 500 < 820 (rejected).
	mixedWeights := make([]int, 16)
	for i := range mixedWeights {
		mixedWeights[i] = 1000
	}
	mixedWeights[0], mixedWeights[1] = 500, 500
	// queryBudget = 15000, normScale = sqrt(4000/15000) ≈ 0.516398
	// 2 weak hits => raw 1000 => normalized 516 < 820 (rejected).
	mixedScorer := NewRecallContentScorer(terms, mixedWeights, df, nil, nil, 1000)
	if sc, ok := mixedScorer.Score(0b11, 0, 0, 0); ok {
		t.Fatalf("weak 2-hit overlap on 15000-budget query should be rejected, got score=%d", sc)
	}
	// 2 strong hits (raw 2000 -> normalized 1033 >= 820) must pass.
	if sc, ok := mixedScorer.Score(0b1100, 0, 0, 0); !ok || sc < RecallMinContentRelevanceScore {
		t.Fatalf("strong 2-hit match on 15000-budget query got (%d, %v), want pass >= %d", sc, ok, RecallMinContentRelevanceScore)
	}
	_ = weakScorer

	// Small corpus (< 500 docs) does not apply cosine length normalization.
	smallScorer := NewRecallContentScorer(terms, weights, df, nil, nil, 200)
	if smallScorer.NormScale() != 1.0 {
		t.Fatalf("small corpus NormScale() = %v, want 1.0", smallScorer.NormScale())
	}

	// Short/medium query (queryBudget <= 4000) on large corpus keeps NormScale == 1.0.
	shortScorer := NewRecallContentScorer(terms[:4], weights[:4], df[:4], nil, nil, 1000)
	if shortScorer.NormScale() != 1.0 {
		t.Fatalf("short query NormScale() = %v, want 1.0", shortScorer.NormScale())
	}
}

func TestRecallContentScorer_RejectsPureProjectSingleHitWithFreeTextQuery(t *testing.T) {
	terms := []RecallQueryTerm{{Token: "unmatchedtopic"}}
	weights := []int{900}
	termDF := []int{2}
	entDF := []int{2}
	projDF := []int{2} // specific project (weight > 820 on totalDocs=1000)

	scorer := NewRecallContentScorer(terms, weights, termDF, entDF, projDF, 1000)

	// Pure project match with free-text query present and 0 active query-term / entity / scope hits -> rejected.
	if sc, ok := scorer.Score(0, 0, 0b1, 0); ok {
		t.Fatalf("pure-project single hit with free-text query must be rejected, got score=%d", sc)
	}
	// Project + active query term -> accepted.
	if sc, ok := scorer.Score(0b1, 0, 0b1, 0); !ok || sc < RecallMinContentRelevanceScore {
		t.Fatalf("project + active query term got (%d, %v), want pass", sc, ok)
	}
	// Project + entity match -> accepted.
	if sc, ok := scorer.Score(0, 0b1, 0b1, 0); !ok || sc < RecallMinContentRelevanceScore {
		t.Fatalf("project + entity match got (%d, %v), want pass", sc, ok)
	}
	// Project + tool scope match -> accepted.
	if sc, ok := scorer.Score(0, 0, 0b1, 1); !ok || sc < RecallMinContentRelevanceScore {
		t.Fatalf("project + tool scope match got (%d, %v), want pass", sc, ok)
	}

	// Without free-text query terms, a specific project match alone is still accepted.
	projOnlyScorer := NewRecallContentScorer(nil, nil, nil, nil, projDF, 1000)
	if sc, ok := projOnlyScorer.Score(0, 0, 0b1, 0); !ok || sc < RecallMinContentRelevanceScore {
		t.Fatalf("project-only query (no free text) got (%d, %v), want pass", sc, ok)
	}

	// End-to-end hot-index SelectRecallWithStats check for pure-project rejection.
	items := []RecallItem{
		{
			ID: "proj-only-noise", Kind: RecallKindEntityFact, Domain: WireDomainWork,
			Rank: 740, SourceRef: "project-zephyr", Text: "unrelated deployment schedule",
		},
		{
			ID: "proj-plus-term", Kind: RecallKindEntityFact, Domain: WireDomainWork,
			Rank: 720, SourceRef: "project-zephyr", Text: "unmatchedtopic calibration guide",
		},
	}
	idx := &RecallIndex{items: items}
	stats := &RecallCorpusStats{
		TotalDocs: 1000,
		TermDF:    []int{2},
		ProjectDF: map[string]int{"project-zephyr": 2},
	}
	resp := SelectRecallWithStats(RecallRequest{
		Trigger:  RecallTriggerTurnOpen,
		Domain:   WireDomainWork,
		Query:    "unmatchedtopic",
		Projects: []string{"project-zephyr"},
	}, idx, nil, stats, nil, time.Now())
	if len(resp.Items) != 1 || resp.Items[0].ID != "proj-plus-term" {
		t.Fatalf("got %+v, want only proj-plus-term (proj-only-noise must be rejected)", resp.Items)
	}
}

func TestRecallContentScorer_ZeroAllocations(t *testing.T) {
	terms := []RecallQueryTerm{
		{Token: "alpha"},
		{Token: "beta"},
		{Token: "ab", RunID: 1, Pos: 0},
		{Token: "bc", RunID: 1, Pos: 1},
		{Token: "cd", RunID: 1, Pos: 2},
	}
	weights := []int{900, 850, 700, 400, 750}
	termDF := []int{3, 4, 10, 50, 8}
	entDF := []int{5}
	projDF := []int{12}

	scorer := NewRecallContentScorer(terms, weights, termDF, entDF, projDF, 1000)
	allocs := testing.AllocsPerRun(100, func() {
		sc, ok := scorer.Score(0b10101, 0b1, 0b1, 0)
		if !ok || sc <= 0 {
			t.Fatal("unexpected rejection in zero-alloc check")
		}
	})
	if allocs != 0 {
		t.Fatalf("RecallContentScorer.Score allocated %.1f times/op, want 0", allocs)
	}
}
