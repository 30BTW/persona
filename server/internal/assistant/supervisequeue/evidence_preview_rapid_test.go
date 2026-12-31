package supervisequeue

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/prompts"
	"pgregory.net/rapid"
)

func TestEvidencePreviewProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		group := rapid.Bool().Draw(t, "group")
		newline := rapid.SampledFrom([]string{"\n", "\r\n"}).Draw(t, "newline")
		n := rapid.IntRange(1, 4).Draw(t, "signals")
		input := make([]prompts.SuperviseEntry, 0, n)
		fence := strings.Repeat(string(rune(0x60)), 3)
		for i := range n {
			prefix := rapid.SampledFrom([]string{"Observed output", "\u6e2c\u8a66 \U0001f9ea", "The check was skipped"}).Draw(t, "prefix")
			lines := rapid.IntRange(1, 130).Draw(t, "lines")
			text := strings.ReplaceAll(samplePreviewLines(prefix, lines), "\n", newline)
			if rapid.Bool().Draw(t, "fenced") {
				text = strings.Join([]string{fence + "go", "return err", "}", "return err", "}", fence, "", text}, newline)
			}
			input = append(input, prompts.SuperviseEntry{
				ID: "todo_sample", Kind: SigReview, Round: 2, Said: text,
				Evidence: []string{"criterion 1 [pending] Verify export", "file: /samples/report.txt"},
				Files:    []prompts.TaskFile{{Path: "/handover/report.txt", OriginalPath: "/samples/report.txt"}},
				Review:   &prompts.SuperviseReviewed{State: "blocking", Findings: text, Blocking: i + 1},
				Closeout: &prompts.SuperviseCloseout{Did: []string{"Checked the sample", "Checked the sample"}},
			})
		}
		before := make([]prompts.SuperviseEntry, len(input))
		for i, raw := range input {
			before[i] = raw
			before[i].Evidence = slices.Clone(raw.Evidence)
			before[i].Files = slices.Clone(raw.Files)
			review, closeout := *raw.Review, *raw.Closeout
			closeout.Did = slices.Clone(closeout.Did)
			before[i].Review, before[i].Closeout = &review, &closeout
		}
		raw := previewBaseline(input, false, group)
		legacy := previewBaseline(legacyEvidencePreviews(input), false, group)
		got := previewDigest(input, false, group)
		if len(got) > min(len(raw), len(legacy)) || !utf8.ValidString(got) {
			t.Fatalf("invalid preview or output grew: raw %d, legacy %d, preview %d bytes", len(raw), len(legacy), len(got))
		}
		if strings.Count(got, fence)%2 != 0 {
			t.Fatal("the rendered preview lost a matching Markdown fence")
		}
		if strings.Count(got, "Evidence preview shortened.") > 1 {
			t.Fatal("one task produced multiple omission notes")
		}
		if preview := compactEvidencePreview(input, false); preview != nil {
			for i, e := range preview {
				raw := input[i]
				if len(e.Said) > len(raw.Said) || len(e.Review.Findings) > len(raw.Review.Findings) ||
					entryEvidenceBytes(e) > entryEvidenceBytes(raw) {
					t.Fatal("a section or entry grew while shortening the task")
				}
			}
		}
		if !reflect.DeepEqual(before, input) || got != previewDigest(input, false, group) {
			t.Fatal("the renderer mutated shared input or returned different bytes")
		}
	})
}

func TestEvidencePreviewFallbackBoundProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		row := rapid.SampledFrom([]string{"Sample observation.\n", "Error: sample export failed.\n", "\u6e2c\u8a66 \U0001f9ea\n"}).Draw(t, "diagnostic row")
		text := strings.Repeat(row, rapid.IntRange(1000, 1900).Draw(t, "rows"))
		fence := strings.Repeat(string(rune(0x60)), 3)
		e := prompts.SuperviseEntry{ID: "todo_sample", Kind: SigReview}
		switch rapid.IntRange(0, 3).Draw(t, "overflow") {
		case 0:
			e.Review = &prompts.SuperviseReviewed{Findings: text + "\n…\n" + text}
		case 1:
			e.Review = &prompts.SuperviseReviewed{Findings: strings.Repeat("Error: sample verification failed.\n", 700) + text}
		case 2:
			e.Review = &prompts.SuperviseReviewed{Findings: fence + "diff\n" + text + "Error: sample verification failed.\n" + fence}
		case 3:
			marker := rapid.SampledFrom([]string{"…", "[TRUNCATED: first page]", "truncated: kept head+tail"}).Draw(t, "cut marker")
			e.Said = text + marker + "\n" + text
		}
		in := []prompts.SuperviseEntry{e}
		group := rapid.Bool().Draw(t, "group")
		legacy := previewBaseline(legacyEvidencePreviews(in), false, group)
		if got := previewDigest(in, false, group); got != legacy || !utf8.ValidString(got) {
			t.Fatalf("fallback did not match the bounded legacy digest: got %d bytes, want %d", len(got), len(legacy))
		}
	})
}

func TestWorkerSuperviseReportRetentionProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var input []prompts.SuperviseEntry
		var tokens []string
		for i := range rapid.IntRange(1, 8).Draw(t, "entries") {
			token := rapid.SampledFrom([]string{"o", "9", "\u6e2c", "\U0001f9ea"}).Draw(t, "content")
			separator := rapid.SampledFrom([]string{"", " ", "\n", "\r\n"}).Draw(t, "separator")
			lines := rapid.IntRange(1, 2500).Draw(t, "repetitions")
			report := rapid.SampledFrom([]string{"question", "blocked", "done"}).Draw(t, "report")
			input = append(input, prompts.SuperviseEntry{
				ID: fmt.Sprintf("todo_sample_%d", i), Kind: "report", Report: report,
				Evidence: []string{"Synthetic verification"},
			})
			if i == 0 || rapid.Bool().Draw(t, "has report") {
				input[i].Said = strings.Repeat(token+separator, lines)
				tokens = append(tokens, token)
			}
		}
		before := slices.Clone(input)
		for i := range before {
			before[i].Evidence = slices.Clone(before[i].Evidence)
		}
		legacy := prompts.RenderWorkerSupervise(legacyEvidencePreviews(input))
		fixed := len(workerSuperviseWithoutReports(input))
		var limit int
		switch rapid.IntRange(0, 3).Draw(t, "budget category") {
		case 0:
			limit = rapid.IntRange(-25, 0).Draw(t, "disabled budget")
		case 1:
			limit = fixed + rapid.IntRange(1, 25).Draw(t, "tight budget")
		case 2:
			limit = fixed + rapid.IntRange(26, 8192).Draw(t, "inline budget")
		case 3:
			limit = len(legacy) + rapid.IntRange(0, 256).Draw(t, "ample budget")
		}
		got := RenderWorkerSupervise(input, limit)
		if len(got) > len(legacy) || got != legacy && (limit <= 0 || len(got) > limit) || !utf8.ValidString(got) {
			t.Fatalf("invalid worker preview: got %d bytes, budget %d, legacy %d", len(got), limit, len(legacy))
		}
		bodies := strings.Split(got, "\n   It said:\n")[1:]
		if len(bodies) != len(tokens) {
			t.Fatalf("lost worker reports: got %d, want %d", len(bodies), len(tokens))
		}
		for i, body := range bodies {
			text, _, found := strings.Cut(body, "\n   Its evidence:")
			if !found || !strings.Contains(text, tokens[i]) {
				t.Fatalf("report %d has no recognizable worker content", i+1)
			}
		}
		if !reflect.DeepEqual(input, before) || got != RenderWorkerSupervise(input, limit) {
			t.Fatal("worker supervision mutated its input or returned different bytes")
		}
	})
}

func TestCriticalEvidenceOutranksPathRowsProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(100, 250).Draw(t, "ordinary rows")
		line := rapid.SampledFrom([]string{
			"P1: candidate mismatch at review/export.txt:7",
			"Skipped: verification at review/export.txt:8",
			"Failed: final check at review/export.txt:9",
		}).Draw(t, "critical row")
		var rows []string
		for i := range n {
			rows = append(rows, fmt.Sprintf("Passed at checks/output.txt:%d with expected sample output.", i+1))
		}
		rows = append(rows, line)
		in := []prompts.SuperviseEntry{{ID: "todo_sample", Kind: SigReview,
			Review: &prompts.SuperviseReviewed{Findings: strings.Join(rows, "\n")}}}
		got := previewDigest(in, true, true)
		if !strings.Contains(got, line) || len(got) >= len(previewBaseline(in, true, true)) {
			t.Fatal("ordinary locations prevented a shorter preview with the full critical row")
		}
	})
}
