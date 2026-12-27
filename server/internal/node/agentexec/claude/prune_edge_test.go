package claude

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestRefusalTailPeekEscapedSyntheticSidechainAndQuotedText(t *testing.T) {
	clean := strings.Join(cleanTurn("first"), "\n") + "\n"

	// Case A: HTML-escaped \u003csynthetic\u003e (standard encoding/json output) must be detected and pruned.
	escapedRefusal := strings.Join([]string{
		prunePrompt("u-esc", "ask"),
		`{"type":"assistant","uuid":"a-esc","error":"invalid_request","message":{"role":"assistant","model":"\u003csynthetic\u003e","stop_reason":"refusal","content":[{"type":"text","text":"blocked"}]}}`,
	}, "\n") + "\n"
	pEsc := filepath.Join(t.TempDir(), "escaped.jsonl")
	if err := os.WriteFile(pEsc, []byte(clean+escapedRefusal), 0o600); err != nil {
		t.Fatal(err)
	}
	if !HasTrailingClaudeRefusalFile(pEsc) {
		t.Fatal("HasTrailingClaudeRefusalFile missed HTML-escaped \\u003csynthetic\\u003e")
	}
	if pruned, hasClean, err := PruneClaudeRefusalFile(pEsc); err != nil || !pruned || !hasClean {
		t.Fatalf("PruneClaudeRefusalFile(escaped) = (%v, %v, %v), want (true, true, nil)", pruned, hasClean, err)
	}
	if got := readPruneFile(t, pEsc); got != clean {
		t.Fatalf("escaped prune left %q, want %q", got, clean)
	}

	// Case B: Sidechain assistant entries filling >512 KiB tail after a main-chain refusal must not suppress pruning.
	refused := strings.Join(refusalTurnLines("tail-sidechain"), "\n") + "\n"
	sidechainLine := `{"type":"assistant","isSidechain":true,"uuid":"sc","message":{"role":"assistant","model":"subagent","content":[{"type":"text","text":"` + strings.Repeat("x", 8192) + `"}]}}` + "\n"
	var sideTail strings.Builder
	for sideTail.Len() <= refusalTailPeekBytes+16*1024 {
		sideTail.WriteString(sidechainLine)
	}
	pSide := filepath.Join(t.TempDir(), "sidechain-tail.jsonl")
	if err := os.WriteFile(pSide, []byte(clean+refused+sideTail.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if !HasTrailingClaudeRefusalFile(pSide) {
		t.Fatal("HasTrailingClaudeRefusalFile falsely skipped refusal behind >512 KiB sidechain assistant tail")
	}
	if pruned, hasClean, err := PruneClaudeRefusalFile(pSide); err != nil || !pruned || !hasClean {
		t.Fatalf("PruneClaudeRefusalFile(sidechain tail) = (%v, %v, %v), want (true, true, nil)", pruned, hasClean, err)
	}
	if got := readPruneFile(t, pSide); got != clean {
		t.Fatalf("sidechain tail prune left %d bytes, want %d", len(got), len(clean))
	}

	// Case C: Quoted `"type":"assistant"` inside a >512 KiB tool_result tail after a main-chain refusal must not suppress pruning.
	quotedPayload := strings.Repeat(`log snippet \"type\":\"assistant\" `, 256)
	toolLine := `{"type":"user","uuid":"tr-big","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"` + quotedPayload + `"}]}}` + "\n"
	var quotedTail strings.Builder
	for quotedTail.Len() <= refusalTailPeekBytes+16*1024 {
		quotedTail.WriteString(toolLine)
	}
	pQuoted := filepath.Join(t.TempDir(), "quoted-tail.jsonl")
	if err := os.WriteFile(pQuoted, []byte(clean+refused+quotedTail.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if !HasTrailingClaudeRefusalFile(pQuoted) {
		t.Fatal("HasTrailingClaudeRefusalFile falsely skipped refusal behind >512 KiB tool_result mentioning assistant")
	}
	if pruned, hasClean, err := PruneClaudeRefusalFile(pQuoted); err != nil || !pruned || !hasClean {
		t.Fatalf("PruneClaudeRefusalFile(quoted tail) = (%v, %v, %v), want (true, true, nil)", pruned, hasClean, err)
	}
	if got := readPruneFile(t, pQuoted); got != clean {
		t.Fatalf("quoted tail prune left %d bytes, want %d", len(got), len(clean))
	}

	// Case D: A real non-synthetic main-chain assistant in the >512 KiB tail still short-circuits fileMayEndInSyntheticRefusal to false.
	cleanTail := strings.Join([]string{
		prunePrompt("u-clean2", "follow-up"),
		pruneAssistant("a-clean2", `"stop_reason":"end_turn",`, pruneText("all good "+strings.Repeat("y", 64))),
	}, "\n") + "\n"
	pFast := filepath.Join(t.TempDir(), "clean-tail.jsonl")
	if err := os.WriteFile(pFast, []byte(clean+refused+quotedTail.String()+cleanTail), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(pFast)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if may, err := fileMayEndInSyntheticRefusal(f); err != nil || may {
		t.Fatalf("fileMayEndInSyntheticRefusal(clean tail) = (%v, %v), want (false, nil)", may, err)
	}
}

func TestPruneStringAssistantContent(t *testing.T) {
	clean := strings.Join(cleanTurn("first"), "\n") + "\n"

	// Refusal with string-shaped assistant message.content.
	strRefusal := strings.Join([]string{
		prunePrompt("u-str-r", "sensitive"),
		pruneSynthetic("a-str-r", `"error":"invalid_request",`, quote("API Error: Opus 5.5 can't help with this. Start a new session to continue.")),
	}, "\n") + "\n"
	pRef := filepath.Join(t.TempDir(), "str-refusal.jsonl")
	if err := os.WriteFile(pRef, []byte(clean+strRefusal), 0o600); err != nil {
		t.Fatal(err)
	}
	if !HasTrailingClaudeRefusalFile(pRef) {
		t.Fatal("HasTrailingClaudeRefusalFile missed string-shaped assistant content")
	}
	if pruned, hasClean, err := PruneClaudeRefusalFile(pRef); err != nil || !pruned || !hasClean {
		t.Fatalf("PruneClaudeRefusalFile(string content) = (%v, %v, %v), want (true, true, nil)", pruned, hasClean, err)
	}
	if got := readPruneFile(t, pRef); got != clean {
		t.Fatalf("string refusal prune left %q, want %q", got, clean)
	}

	// Overflow with string-shaped assistant message.content.
	strOverflow := strings.Join([]string{
		prunePrompt("u-str-ov", "huge"),
		pruneSynthetic("a-str-ov", `"error":"invalid_request","isApiErrorMessage":true,`, quote(overflowFixtureText)),
	}, "\n") + "\n"
	pOv := filepath.Join(t.TempDir(), "str-overflow.jsonl")
	if err := os.WriteFile(pOv, []byte(clean+strOverflow), 0o600); err != nil {
		t.Fatal(err)
	}
	if !HasTrailingClaudeContextOverflowFile(pOv) {
		t.Fatal("HasTrailingClaudeContextOverflowFile missed string-shaped assistant content")
	}
	if pruned, hasClean, err := PruneClaudeContextOverflowFile(pOv); err != nil || !pruned || !hasClean {
		t.Fatalf("PruneClaudeContextOverflowFile(string content) = (%v, %v, %v), want (true, true, nil)", pruned, hasClean, err)
	}
	if got := readPruneFile(t, pOv); got != clean {
		t.Fatalf("string overflow prune left %q, want %q", got, clean)
	}
}

func TestPruneLine1UTF8BOMPreservesFirstTurnAndBOMLocalCommand(t *testing.T) {
	bomClean := "\xef\xbb\xbf" + strings.Join(cleanTurn("first"), "\n") + "\n"

	// Line-1 UTF-8 BOM + trailing refusal: must keep turn 1, never delete the transcript.
	pRef := filepath.Join(t.TempDir(), "bom-refusal.jsonl")
	if err := os.WriteFile(pRef, []byte(bomClean+strings.Join(refusalTurnLines("second"), "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if pruned, hasClean, err := PruneClaudeRefusalFile(pRef); err != nil || !pruned || !hasClean {
		t.Fatalf("PruneClaudeRefusalFile(BOM) = (%v, %v, %v), want (true, true, nil)", pruned, hasClean, err)
	}
	if got := readPruneFile(t, pRef); got != bomClean {
		t.Fatalf("BOM refusal prune left %q, want %q", got, bomClean)
	}

	// Line-1 UTF-8 BOM + trailing overflow + BOM+whitespace local-command row: must keep turn 1.
	bomLocalCmd := pruningLine("user", `"uuid":"u-bom-cmd"`, `"isMeta":false`, `"message":{"role":"user","content":`+
		quote("\ufeff  <command-name>/compact</command-name>")+`}`)
	pOv := filepath.Join(t.TempDir(), "bom-overflow.jsonl")
	ovLines := append(overflowTurnLines("second", "big", overflowFixtureText, false), bomLocalCmd)
	if err := os.WriteFile(pOv, []byte(bomClean+strings.Join(ovLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !IsLocalCommandRecord("\ufeff  <command-name>/compact</command-name>") {
		t.Fatal("IsLocalCommandRecord missed UTF-8 BOM followed by spaces")
	}
	if !IsLocalCommandRecord(" \ufeff\t<local-command-stderr>err</local-command-stderr>") {
		t.Fatal("IsLocalCommandRecord missed whitespace + UTF-8 BOM + tab")
	}
	if pruned, hasClean, err := PruneClaudeContextOverflowFile(pOv); err != nil || !pruned || !hasClean {
		t.Fatalf("PruneClaudeContextOverflowFile(BOM) = (%v, %v, %v), want (true, true, nil)", pruned, hasClean, err)
	}
	if got := readPruneFile(t, pOv); got != bomClean {
		t.Fatalf("BOM overflow prune left %q, want %q", got, bomClean)
	}
}

func TestRapidRefusalTailPeekSoundnessOracle(t *testing.T) {
	baseDir := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		var lines []string
		hasBOM := rapid.Bool().Draw(rt, "bom")
		n := rapid.IntRange(1, 10).Draw(rt, "n")
		for i := range n {
			kind := rapid.IntRange(0, 6).Draw(rt, "kind")
			switch kind {
			case 0: // clean user prompt
				lines = append(lines, prunePrompt("u"+rapidItoa(i), "hello "+rapidItoa(i)))
			case 1: // clean main-chain assistant
				lines = append(lines, pruneAssistant("a"+rapidItoa(i), `"stop_reason":"end_turn",`, pruneText("ok")))
			case 2: // literal <synthetic> refusal (block or string)
				content := pruneText("API Error: Opus 5.5 can't help with this. Start a new session to continue.")
				if rapid.Bool().Draw(rt, "strContent") {
					content = quote("API Error: Opus 5.5 can't help with this. Start a new session to continue.")
				}
				lines = append(lines, pruneSynthetic("s"+rapidItoa(i), `"error":"invalid_request",`, content))
			case 3: // HTML-escaped \u003csynthetic\u003e refusal via json.Marshal
				raw, _ := json.Marshal(map[string]any{
					"type": "assistant",
					"uuid": "e" + rapidItoa(i),
					"message": map[string]any{
						"role":        "assistant",
						"model":       "<synthetic>",
						"stop_reason": "refusal",
						"content":     "blocked",
					},
				})
				lines = append(lines, string(raw))
			case 4: // sidechain assistant
				lines = append(lines, `{"type":"assistant","isSidechain":true,"uuid":"sc`+rapidItoa(i)+`","message":{"role":"assistant","model":"sub","content":[{"type":"text","text":"sub"}]}}`)
			case 5: // compact barrier
				lines = append(lines, `{"type":"system","subtype":"compact_boundary"}`)
			case 6: // tool_result containing literal "type":"assistant" text
				lines = append(lines, `{"type":"user","uuid":"tr`+rapidItoa(i)+`","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"\"type\":\"assistant\""}]}}`)
			}
		}
		var buf bytes.Buffer
		if hasBOM {
			buf.Write(utf8BOM)
		}
		for _, l := range lines {
			buf.WriteString(l)
			buf.WriteByte('\n')
		}
		path := filepath.Join(baseDir, "oracle.jsonl")
		if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
			rt.Fatal(err)
		}
		f, err := os.Open(path)
		if err != nil {
			rt.Fatal(err)
		}
		defer f.Close()
		may, err := fileMayEndInSyntheticRefusal(f)
		if err != nil {
			rt.Fatal(err)
		}
		if _, err := f.Seek(0, 0); err != nil {
			rt.Fatal(err)
		}
		turns, err := refusalTurns(f)
		if err != nil {
			rt.Fatal(err)
		}
		wantRefusal := len(turns) > 0 && turns[len(turns)-1].terminalRefusal()
		if wantRefusal && !may {
			rt.Fatalf("tail peek returned false for terminal refusal transcript:\n%s", buf.String())
		}
	})
}
