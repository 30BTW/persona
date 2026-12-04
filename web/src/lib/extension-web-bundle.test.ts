// Unit tests for the extension Web bundle 3-state authorization contract and fail-closed gates (#22675).
import { describe, expect, it } from "vitest";
import {
  canOwnerAuthorize,
  deriveRiskGateState,
  formatByteSize,
  hasValidPassReceipt,
  highestFindingSeverity,
  matchingReceipt,
  shortDigest,
  summarizeBundleFiles,
  webBundleRoot,
  type WebBundlePageStatus,
} from "./extension-web-bundle";

function makeStatus(overrides: Partial<WebBundlePageStatus> = {}): WebBundlePageStatus {
  return {
    extension_id: "steam",
    extension_name: "Steam",
    page_id: "mahjong-trainer",
    page_title: "Mahjong Soul Trainer",
    publisher: { verified: true, name: "Persona Extensions" },
    tier: "static",
    entry: "index.html",
    state: "unreviewed",
    digest: "sha256:abcdef1234567890abcdef1234567890",
    revision: 1,
    allowed_actions: [],
    fallback_ui: "mahjong-declarative",
    files: [
      { path: "index.html", sha256: "1111aaaa", bytes: 4200, diff: "unchanged" },
      { path: "assets/tiles/5m.png", sha256: "2222bbbb", bytes: 2800, diff: "added" },
    ],
    static_findings: [],
    ...overrides,
  };
}

describe("extension Web bundle fail-closed authorization gate", () => {
  it("locks authorization when unreviewed or while a review job is actively running", () => {
    const unreviewed = makeStatus();
    expect(deriveRiskGateState(unreviewed)).toBe("unreviewed");
    expect(canOwnerAuthorize(unreviewed)).toBe(false);
    expect(hasValidPassReceipt(unreviewed)).toBe(false);

    const reviewing = makeStatus({
      review_job: { job_id: "job-1", status: "running", digest: unreviewed.digest, session_id: "sess-1" },
    });
    expect(deriveRiskGateState(reviewing)).toBe("reviewing");
    expect(canOwnerAuthorize(reviewing)).toBe(false);
  });

  it("hard-blocks authorization on HIGH_RISK and INCOMPLETE receipts even if state claims reviewed_pending_owner", () => {
    const highRisk = makeStatus({
      state: "reviewed_pending_owner",
      receipt: {
        receipt_id: "rcpt-high",
        digest: "sha256:abcdef1234567890abcdef1234567890",
        revision: 1,
        verdict: "HIGH_RISK",
        report: "Found dynamic eval attempting credential harvesting.",
        block_reason: "High-risk obfuscation detected.",
        reviewed_at: "2026-12-04T12:00:00Z",
      },
    });
    expect(deriveRiskGateState(highRisk)).toBe("high_risk_blocked");
    expect(canOwnerAuthorize(highRisk)).toBe(false);

    const incomplete = makeStatus({
      state: "reviewed_pending_owner",
      receipt: {
        receipt_id: "rcpt-inc",
        digest: "sha256:abcdef1234567890abcdef1234567890",
        revision: 1,
        verdict: "INCOMPLETE",
        report: "Review timed out before finishing.",
        reviewed_at: "2026-12-04T12:00:00Z",
      },
    });
    expect(deriveRiskGateState(incomplete)).toBe("incomplete_blocked");
    expect(canOwnerAuthorize(incomplete)).toBe(false);
  });

  it("unlocks authorization ONLY on reviewed_pending_owner with an exact matching PASS receipt", () => {
    const pass = makeStatus({
      state: "reviewed_pending_owner",
      receipt: {
        receipt_id: "rcpt-pass",
        digest: "sha256:abcdef1234567890abcdef1234567890",
        revision: 1,
        verdict: "PASS",
        report: "Pure local Mahjong tile trainer; zero external calls.",
        reviewed_at: "2026-12-04T12:00:00Z",
      },
    });
    expect(deriveRiskGateState(pass)).toBe("reviewed_pending_owner");
    expect(canOwnerAuthorize(pass)).toBe(true);
    expect(hasValidPassReceipt(pass)).toBe(true);

    // Digest mismatch (upgrade) fails closed back to unreviewed
    const upgraded = makeStatus({
      state: "reviewed_pending_owner",
      digest: "sha256:9999999999999999",
      revision: 2,
      receipt: pass.receipt,
    });
    expect(matchingReceipt(upgraded)).toBeUndefined();
    expect(deriveRiskGateState(upgraded)).toBe("unreviewed");
    expect(canOwnerAuthorize(upgraded)).toBe(false);

    // Enabled without a matching PASS receipt also fails closed
    const forgedEnabled = makeStatus({ state: "enabled" });
    expect(deriveRiskGateState(forgedEnabled)).toBe("unreviewed");

    // Enabled WITH matching PASS receipt transitions cleanly to enabled
    const enabled = makeStatus({ state: "enabled", receipt: pass.receipt, authorized_at: "2026-12-04T12:05:00Z" });
    expect(deriveRiskGateState(enabled)).toBe("enabled");
  });

  it("summarizes bundle files, upgrade diffs, static scan severities, and Hub paths", () => {
    const summary = summarizeBundleFiles([
      { path: "index.html", sha256: "aaa", bytes: 1000, diff: "modified" },
      { path: "assets/new.png", sha256: "bbb", bytes: 500, diff: "added" },
      { path: "assets/old.png", sha256: "ccc", bytes: 9999, diff: "removed" },
      { path: "style.css", sha256: "ddd", bytes: 250, diff: "unchanged" },
    ]);
    expect(summary).toEqual({ totalFiles: 3, totalBytes: 1750, added: 1, modified: 1, removed: 1 });
    expect(highestFindingSeverity([])).toBeNull();
    expect(highestFindingSeverity([
      { id: "1", code: "A", severity: "info", summary: "info" },
      { id: "2", code: "B", severity: "high", summary: "high" },
      { id: "3", code: "C", severity: "warning", summary: "warn" },
    ])).toBe("high");
    expect(shortDigest("sha256:0123456789abcdef0123", 12)).toBe("0123456789ab");
    expect(formatByteSize(512)).toBe("512 B");
    expect(formatByteSize(2048)).toBe("2.0 KB");
    expect(formatByteSize(2 * 1024 * 1024)).toBe("2.00 MB");
    expect(webBundleRoot("steam", "mahjong")).toContain("/steam/-/web-bundles/mahjong");
  });
});
