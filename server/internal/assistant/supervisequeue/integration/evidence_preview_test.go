package integration_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestReviewDigestKeepsMiddleEvidenceFromSavedReview(t *testing.T) {
	now := time.Now().UTC()
	const finding = "P1: candidate version mismatch at checks/export.txt:37"
	var rows []string
	for i := range 120 {
		if i == 60 {
			rows = append(rows, finding)
		}
		rows = append(rows, fmt.Sprintf("Synthetic sample %03d contains an ordinary observation about the export.", i))
	}
	findings := strings.Join(rows, "\n")
	legacy := agentdelivery.BoundDiagnosticExcerpt(findings, "", "review findings", 4000)
	if strings.Contains(legacy, finding) {
		t.Fatal("fixture must put the finding outside the old excerpt")
	}

	saved, err := json.Marshal(map[string]any{
		"id": "review_sample", "state": "blocking", "round": 0, "work": now.Format(time.RFC3339Nano),
		"started_at": now.Add(-time.Minute), "ended_at": now, "findings": findings, "count": 1, "blocking": 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	worker := proto.Session{SessionID: arWorkerSess, MachineID: "box", Agent: "codex", Launcher: "codex",
		Status: proto.StatusIdle, UpdatedAt: now}
	service, store, hub := newAutoReviewEnv(t, worker, nil, saved)
	defer service.Close()
	digest := flushQueuedReviewDigest(t, store, hub, arTodoID, true)
	if !strings.Contains(digest, finding) || !strings.Contains(digest, "For saved review findings") ||
		strings.Contains(digest, "review findings truncated: kept head+tail") {
		t.Fatalf("the routed digest should preserve the middle finding and point to the saved review:\n%s", digest)
	}
}

func TestReportDigestKeepsMiddleEvidenceWithoutInventingASource(t *testing.T) {
	scopeTest(t, func(t *testing.T, w *scopeWorld) {
		const finding = "Skipped: release candidate check at checks/sample.txt:19"
		report := w.kept(stopAgent, "question", w.born)
		report.words = strings.Repeat("The sample recorded an ordinary observation about the export.\n", 75) +
			finding + "\n" + strings.Repeat("The sample recorded an ordinary observation about the export.\n", 75)
		legacy := agentdelivery.BoundDiagnosticExcerpt(report.words, "", "agent report", 3000)
		if strings.Contains(legacy, finding) {
			t.Fatal("fixture must put the finding outside the old excerpt")
		}
		w.raise(report.copy())
		w.life(func(service *assistant.Service) { w.passes(service) })
		sends := w.hub.snapshotSends()
		if len(sends) != 1 {
			t.Fatalf("expected one forwarded report, got %d", len(sends))
		}
		digest := sends[0].Text
		if !strings.Contains(digest, finding) || !strings.Contains(digest, "Evidence preview shortened.") ||
			strings.Contains(digest, "saved review findings") || strings.Contains(digest, "handed-over file") {
			t.Fatalf("the routed report should retain the finding with an honest omission count:\n%s", digest)
		}
	})
}
