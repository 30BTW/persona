package todohandoff

import (
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	handoffArtifactRefMax    = 2048
	handoffContractItems     = 8
	handoffContractItemRunes = 300
)

// CheckEvidence keeps the commit-head contract and opens the gate to verifiable
// non-code artifacts. A handoff without either evidence is refused so the
// receiver always knows what to verify.
func CheckEvidence(head, artifactRef string) error {
	if head != "" {
		if _, err := hex.DecodeString(head); err != nil || len(head) != 40 && len(head) != 64 {
			return fmt.Errorf("handoff head must be a full commit ID")
		}
	}
	if artifactRef == "" {
		if head == "" {
			return fmt.Errorf("handoff requires a full commit ID in head, or a verifiable artifact_ref")
		}
		return nil
	}
	if len(artifactRef) > handoffArtifactRefMax || strings.ContainsAny(artifactRef, "\r\n\t") {
		return fmt.Errorf("handoff artifact_ref must be one reference of up to %d bytes", handoffArtifactRefMax)
	}
	lower := strings.ToLower(artifactRef)
	if u, err := url.Parse(artifactRef); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
		return nil
	}
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return fmt.Errorf("handoff artifact_ref URL is not verifiable")
	}
	if strings.HasPrefix(artifactRef, "/") || strings.HasPrefix(artifactRef, "~/") || strings.ContainsAny(artifactRef, `/\`) {
		return nil
	}
	return fmt.Errorf("handoff artifact_ref must be an http(s) URL or a file path")
}

// ContractList normalizes and bounds handoff contract list items (deliverables,
// open risks) to at most 8 single-line entries.
func ContractList(items []string) []string {
	out := make([]string, 0, min(len(items), handoffContractItems))
	for _, item := range items {
		if len(out) == handoffContractItems {
			break
		}
		if item = textfmt.Clip(textfmt.OneLine(item), handoffContractItemRunes); item != "" {
			out = append(out, item)
		}
	}
	return out
}

// FormatResultDetail renders the supervisor wake message for a completed or
// failed task handoff.
func FormatResultDetail(todoID, title, head, artifactRef, check, result, detail string) string {
	return prompts.RenderTodoHandoffResult(prompts.TodoHandoffResult{
		Todo: todoID, Title: title, Head: head, ArtifactRef: artifactRef,
		Check: check, Result: result, Detail: detail,
	})
}

const (
	handoffStageRunes   = 40
	handoffSummaryRunes = 2000
)

// NormalizeRequest validates and normalizes the incoming task handoff request fields.
func NormalizeRequest(todoID, receivingTodoID, head, artifactRef, stage, summary string, deliverables, openRisks []string, check, until string) (
	normTodo, normRecv, normHead, normArtifact, normStage, normSummary string, normDeliverables, normOpenRisks []string, normCheck, normUntil string, err error,
) {
	normTodo, normRecv = strings.TrimSpace(todoID), strings.TrimSpace(receivingTodoID)
	normHead, normCheck = strings.ToLower(strings.TrimSpace(head)), strings.TrimSpace(check)
	normArtifact, normUntil = strings.TrimSpace(artifactRef), strings.TrimSpace(until)
	if err = CheckEvidence(normHead, normArtifact); err != nil {
		return
	}
	normStage = textfmt.Clip(textfmt.OneLine(stage), handoffStageRunes)
	normSummary = textfmt.Clip(strings.TrimSpace(summary), handoffSummaryRunes)
	normDeliverables, normOpenRisks = ContractList(deliverables), ContractList(openRisks)
	if normTodo == "" || normRecv == "" || normTodo == normRecv || normCheck == "" || len([]rune(normCheck)) > 200 || normUntil == "" {
		err = fmt.Errorf("handoff requires two distinct to-dos, a check of up to 200 characters and a deadline")
	}
	return
}
