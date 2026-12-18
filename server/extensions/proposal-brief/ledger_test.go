package proposalbrief

import (
	"sync"
	"testing"
	"time"
)

func TestNormalizeDocKeyFeishuAndCommonDocs(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"https://team.feishu.cn/docx/doxcnValid888", "feishu:docx/doxcnValid888"},
		{"https://team.feishu.cn/docs/doccnAbc123?from=share#x", "feishu:docs/doccnAbc123"},
		{"https://team.larksuite.com/wiki/wikcnXyz789", "feishu:wiki/wikcnXyz789"},
		{"https://open.feishu.cn/open-apis/docx/v1/documents/DOCTOKEN123/blocks", "feishu:docx/DOCTOKEN123"},
		{"https://open.feishu.cn/open-apis/doc/v2/DOCTOKEN456/batch_update", "feishu:docs/DOCTOKEN456"},
		{"feishu:docx/doxcnCanonical", "feishu:docx/doxcnCanonical"},
		{"https://team.notion.so/Proposal-abc", "url:team.notion.so/Proposal-abc"},
		{"https://docs.example.org/specs/99", "url:docs.example.org/specs/99"},
		{"  ", ""},
		{"not-a-url", ""},
		// Reserved segments fall through to a generic url: key (normalization
		// succeeds), but ExtractDocRefKeys/isLikelyDocURL reject them as docs.
		{"https://team.feishu.cn/wiki/settings", "url:team.feishu.cn/wiki/settings"},
		{"https://team.feishu.cn/docs/new", "url:team.feishu.cn/docs/new"},
		{"https://fake-notion.so.evil.com/page/abc", "url:fake-notion.so.evil.com/page/abc"},
	}
	for _, tc := range cases {
		if got := NormalizeDocKey(tc.raw); got != tc.want {
			t.Errorf("NormalizeDocKey(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestExtractDocRefKeysSkipsPollutionAndDedupes(t *testing.T) {
	nonDoc := "Links: https://team.feishu.cn/wiki/settings https://team.feishu.cn/wiki/spaces " +
		"https://team.feishu.cn/docs/new https://team.feishu.cn/drive/folder/docs/abc123 " +
		"https://open.feishu.cn/open-apis/docx/v1/documents/blocks/convert " +
		"https://fake-notion.so.evil.com/page/abc https://evil-docs.google.com.attacker.test/edit"
	if keys := ExtractDocRefKeys(nonDoc); len(keys) != 0 {
		t.Fatalf("non-doc/spoofed URLs extracted keys %v, want empty", keys)
	}

	valid := "See https://team.feishu.cn/docx/doxcnValid888 and https://team.notion.so/Proposal-abc " +
		"again https://team.feishu.cn/docx/doxcnValid888"
	keys := ExtractDocRefKeys(valid)
	if len(keys) != 2 || keys[0] != "feishu:docx/doxcnValid888" || keys[1] != "url:team.notion.so/Proposal-abc" {
		t.Fatalf("valid doc URL extraction = %v", keys)
	}
}

func TestHashDocKey32MatchesCore(t *testing.T) {
	// Pinned to Core's HashDocKey32("feishu:docx/DOCTOKEN123") so a Core-produced
	// observe hash and the extension's text-extracted key collide.
	const want = "ae8a3fe21a5a1d24d41538bd30e33b14"
	if got := HashDocKey32("https://open.feishu.cn/open-apis/docx/v1/documents/DOCTOKEN123/blocks"); got != want {
		t.Fatalf("hash = %s, want %s", got, want)
	}
	if HashDocKey32("not-a-doc") != "" {
		t.Fatal("unnormalizable key must hash to empty")
	}
}

func TestWriteLedgerCountsTimestampsAndAnonymousKeys(t *testing.T) {
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	l := newWriteLedger(func() time.Time { return base })

	url := "https://team.feishu.cn/docx/doxcnOrderRace1"
	key1 := l.Record(url, base)
	if key1 == "" || len(key1) != 32 {
		t.Fatalf("anonymous key = %q, want 32 hex chars", key1)
	}
	if key1 == "doxcnOrderRace1" {
		t.Fatal("ledger key must not be the raw token")
	}
	l.Record(url, base.Add(time.Hour))
	// A Core-style 32-hex ref for the same document must collide.
	coreHash := HashDocKey32("feishu:docx/doxcnOrderRace1")
	l.Record(coreHash, base.Add(2*time.Hour))

	if l.Total() != 3 {
		t.Fatalf("total = %d, want 3", l.Total())
	}
	at, count, ok := l.Lookup(url)
	if !ok || count != 3 || !at.Equal(base.Add(2*time.Hour)) {
		t.Fatalf("lookup = %v/%d/%v, want count 3 at +2h", at, count, ok)
	}
	if l.Len() != 1 {
		t.Fatalf("distinct keys = %d, want 1 (normalization collision)", l.Len())
	}
	if _, _, ok := l.Lookup(""); ok {
		t.Fatal("empty ref must not look up")
	}
}

func TestWriteLedgerBoundsDistinctKeys(t *testing.T) {
	l := newWriteLedger(time.Now)
	l.maxCap = 128
	for i := 0; i < 200; i++ {
		l.Record("https://team.feishu.cn/docx/TOKEN"+itoa(i), time.Now())
	}
	if l.Len() > 128 {
		t.Fatalf("keys = %d, bound 128", l.Len())
	}
	if l.Total() != 200 {
		t.Fatalf("total = %d, want every event counted", l.Total())
	}
}

func TestWriteLedgerConcurrent(t *testing.T) {
	l := newWriteLedger(time.Now)
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l.Record("https://team.feishu.cn/docx/shared", time.Now())
		}()
	}
	wg.Wait()
	if l.Total() != 32 {
		t.Fatalf("total = %d, want 32", l.Total())
	}
	if _, count, ok := l.Lookup("feishu:docx/shared"); !ok || count != 32 {
		t.Fatalf("shared count = %d ok=%v", count, ok)
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b [20]byte
	n := len(b)
	for i > 0 {
		n--
		b[n] = byte('0' + i%10)
		i /= 10
	}
	return string(b[n:])
}
