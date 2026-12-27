package reportindex

import (
	"encoding/json"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestBuildInlineTripleBacktickDoesNotSwallowDocument(t *testing.T) {
	body := "## First\n```inline code```\n## Second\n42% TODO\n"
	var m manifest
	raw := Build(body)
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("invalid json: %v (%s)", err, raw)
	}
	if len(m.Sections) != 2 {
		t.Fatalf("sections = %+v, want 2 sections (First, Second)", m.Sections)
	}
	if m.Sections[0].Title != "First" || m.Sections[0].Empty {
		t.Fatalf("first section = %+v, want non-empty First", m.Sections[0])
	}
	if m.Sections[1].Title != "Second" || !m.Sections[1].Unverified || !m.Unverified {
		t.Fatalf("second section / manifest = %+v, want unverified Second", m)
	}
	if len(m.Numbers) != 1 || m.Numbers[0].Value != "42%" || m.Numbers[0].Line != 4 {
		t.Fatalf("numbers = %+v, want [{42%% 4}]", m.Numbers)
	}
}

func TestBuildUTF8BOMPreservesFirstHeading(t *testing.T) {
	body := "\xef\xbb\xbf## Summary\nok"
	var m manifest
	raw := Build(body)
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("invalid json: %v (%s)", err, raw)
	}
	if len(m.Sections) != 1 || m.Sections[0].Title != "Summary" || m.Sections[0].Start != 1 || m.Sections[0].End != 2 || m.Sections[0].Empty {
		t.Fatalf("BOM manifest = %+v, want single non-empty Summary [1..2]", m)
	}
}

func TestBuildTabSeparatedHeading(t *testing.T) {
	body := "##\tOverview\n###\tDetails\nbody\n"
	var m manifest
	raw := Build(body)
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("invalid json: %v (%s)", err, raw)
	}
	if len(m.Sections) != 2 || m.Sections[0].Title != "Overview" || !m.Sections[0].Empty || m.Sections[1].Title != "Details" || m.Sections[1].Empty {
		t.Fatalf("tab headings manifest = %+v, want Overview (empty) and Details (non-empty)", m)
	}
}

func TestBuildLongNumericTokensDoNotStarveValidNumbers(t *testing.T) {
	longTok := strings.Repeat("9", 30)
	line := strings.Repeat(longTok+" ", 6) + "42% and 99"
	body := "## Metrics\n" + line + "\n"
	var m manifest
	raw := Build(body)
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("invalid json: %v (%s)", err, raw)
	}
	if len(m.Numbers) != 2 || m.Numbers[0].Value != "42%" || m.Numbers[1].Value != "99" {
		t.Fatalf("numbers = %+v, want [42%% 99]", m.Numbers)
	}
}

func TestRapidBuildBudgetAndBOMInvariance(t *testing.T) {
	lineGen := rapid.SampledFrom([]string{
		"",
		"# Top",
		"## Section",
		"##\tTabbed",
		"### Sub " + strings.Repeat("🌐<&", 30),
		"```inline```",
		"```go",
		"```",
		"~~~",
		"42% TODO",
		strings.Repeat("1", 30) + " 7.5%",
		"plain text",
	})
	rapid.Check(t, func(rt *rapid.T) {
		lines := rapid.SliceOfN(lineGen, 0, 40).Draw(rt, "lines")
		body := strings.Join(lines, "\n")
		b1 := Build(body)
		b2 := Build("\xef\xbb\xbf" + body)
		if len(b1) > budget || !json.Valid(b1) {
			rt.Fatalf("invalid/oversized manifest: len=%d body=%s", len(b1), b1)
		}
		if string(b1) != string(b2) {
			rt.Fatalf("BOM changed manifest:\nplain=%s\nbom  =%s", b1, b2)
		}
		var m manifest
		if err := json.Unmarshal(b1, &m); err != nil {
			rt.Fatalf("unmarshal failed: %v", err)
		}
		if len(m.Numbers) > 6 {
			rt.Fatalf("too many numbers: %d", len(m.Numbers))
		}
		for _, n := range m.Numbers {
			if len(n.Value) > 24 {
				rt.Fatalf("number exceeds 24 chars: %+v", n)
			}
		}
	})
}
