package closeout

import (
	"strings"
	"testing"
)

func TestGapsKeepsEveryMissingAndWaitingLine(t *testing.T) {
	report := "Done.\n\n### Persona work report\n\n- Status: done\n- Merged: n/a\n- Deployed: n/a\n- Missing: First gap\n- Missing: Second gap\n- Waiting: Platform approval\n\n---"
	missing, waiting, ok := Gaps(report)
	if !ok || len(missing) != 2 || missing[0] != "First gap" || missing[1] != "Second gap" || len(waiting) != 1 || waiting[0] != "Platform approval" {
		t.Fatalf("Gaps = %q, %q, %v", missing, waiting, ok)
	}
	block := "<closeout status=\"blocked\" merged=\"no\" deployed=\"n/a\">\nmissing: First gap\nmissing: Second gap\nwaiting: Review click\n</closeout>"
	missing, waiting, ok = Gaps(block)
	if !ok || len(missing) != 2 || len(waiting) != 1 {
		t.Fatalf("block Gaps = %q, %q, %v", missing, waiting, ok)
	}
	if _, _, ok := Gaps("no closeout here"); ok {
		t.Fatal("text without a closeout must not report gaps")
	}
}

func TestGapsKeepsFullUntruncatedMatchingText(t *testing.T) {
	prefix := strings.Repeat("production validation pending release cluster ", 10)
	first, second := prefix+"alpha tail", prefix+"beta tail"
	report := "Done.\n\n### Persona work report\n\n- Status: done\n- Merged: n/a\n- Deployed: n/a\n- Missing: " + first + "\n- Missing: " + second + "\n- Waiting: " + first + "\n- Waiting: " + second + "\n\n---"
	missing, waiting, ok := Gaps(report)
	if !ok || len(missing) != 2 || len(waiting) != 2 {
		t.Fatalf("Gaps = %q, %q, %v", missing, waiting, ok)
	}
	if missing[0] != first || missing[1] != second || waiting[0] != first || waiting[1] != second {
		t.Fatalf("same-prefix gaps were clipped or collapsed: missing=%q waiting=%q", missing, waiting)
	}
	if missing[0] == missing[1] || waiting[0] == waiting[1] {
		t.Fatal("distinct long gaps with a shared prefix must remain distinct")
	}
}

func TestDeliveryBlockOwnFinalRecord(t *testing.T) {
	reply := "Draft.\n\n<closeout status=\"done\" merged=\"yes\" deployed=\"yes\">\ndid: Fixed the bug.\n</closeout>\n"
	if got := DeliveryBlock(reply); got == "" {
		t.Fatal("final closeout block was not returned")
	}
	if got := DeliveryBlock("Example only:\n\n```\n<closeout status=\"done\" merged=\"n/a\" deployed=\"n/a\">\ndid: x\n</closeout>\n```"); got != "" {
		t.Fatalf("quoted example returned %q", got)
	}
}
