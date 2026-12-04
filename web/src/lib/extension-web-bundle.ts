// Client contract, state derivation, and Hub HTTP adapter for Agent-reviewed sandboxed extension Web bundles (#22675).
//
// Matches the server-derived 3-state authorization model (PR 2 snapshots/static scanner + PR 3 restricted Agent review
// & owner-device authorization):
//   unreviewed -> reviewed_pending_owner -> enabled
//
// Every authorization gate in this module fails closed:
//   - Only a matching PASS receipt for the exact (digest, revision) unlocks owner authorization;
//   - HIGH_RISK and INCOMPLETE receipts hard-block authorization (no bypass);
//   - Any digest/revision mismatch (such as an extension upgrade) drops authorization back to unreviewed.
import { api, enc } from "./api";
import { extRoot } from "./extension-api";
import { stampedHeaders } from "./manager-choice";

/** Server-derived 3-state authorization model for custom extension Web pages (PR 3). */
export type WebBundleAuthState = "unreviewed" | "reviewed_pending_owner" | "enabled";

/** Tier 1 static (offline QuickJS only, zero backend bridge) vs Tier 2 privileged (explicit allowed_actions allowlist). */
export type WebBundleTier = "static" | "privileged";

/** Verifiable verdict persisted only by the Hub's bound restricted review job completion event. */
export type WebBundleReviewVerdict = "PASS" | "HIGH_RISK" | "INCOMPLETE";

/** Live status of the restricted owner-Agent review job. */
export type WebBundleReviewJobStatus = "idle" | "queued" | "running" | "completed" | "failed" | "timed_out";

/** File change kind relative to the previously authorized snapshot on upgrade (PR 2). */
export type WebBundleFileDiffKind = "unchanged" | "added" | "modified" | "removed";

/** Deterministic static scan finding severity (PR 2). */
export type StaticScanSeverity = "info" | "warning" | "high" | "critical";

export interface WebBundleFileEntry {
  /** Normalized relative path inside web/static/<page_id>/ or web/privileged/<page_id>/. */
  path: string;
  /** Hex-encoded SHA-256 of the sealed immutable snapshot bytes. */
  sha256: string;
  /** Exact file size in bytes. */
  bytes: number;
  /** Verified media type (for example "text/html", "application/javascript", "image/png"). */
  media_type?: string;
  /** Upgrade diff kind compared against the previously authorized snapshot. */
  diff?: WebBundleFileDiffKind;
  /** Prior SHA-256 when `diff` is "modified" or "removed". */
  previous_sha256?: string;
}

export interface StaticScanFinding {
  id: string;
  code: string;
  severity: StaticScanSeverity;
  path?: string;
  line?: number;
  summary: string;
}

export interface WebBundlePublisher {
  /** True only when verified against the signed Persona market catalog. */
  verified: boolean;
  /** Verified publisher name, or local source label when unverified. */
  name?: string;
  market_id?: string;
}

export interface WebBundleReviewReceipt {
  receipt_id: string;
  /** Bound page digest D = sha256(owner, manager, install, extension_id, page_id, tier, entry, sorted files, contract[, backend_digest]). */
  digest: string;
  revision: number;
  verdict: WebBundleReviewVerdict;
  /** Plain-text risk report produced by the owner's restricted Agent. Rendered strictly as plain text, never HTML/Markdown. */
  report: string;
  /** Concise hard-block explanation when verdict is HIGH_RISK or INCOMPLETE. */
  block_reason?: string;
  review_session_id?: string;
  review_machine_id?: string;
  reviewed_at: string;
  /** Bound backend executable digest for Tier 2 privileged pages. */
  backend_artifact_digest?: string;
}

export interface WebBundleReviewJob {
  job_id: string;
  status: WebBundleReviewJobStatus;
  digest: string;
  session_id?: string;
  machine_id?: string;
  message?: string;
  started_at?: string;
  updated_at?: string;
}

export interface WebBundlePageStatus {
  extension_id: string;
  extension_name: string;
  page_id: string;
  page_title: string;
  icon?: string;
  nav_icon_url?: string;
  publisher: WebBundlePublisher;
  tier: WebBundleTier;
  entry: string;
  /** Server-derived 3-state status: unreviewed | reviewed_pending_owner | enabled. */
  state: WebBundleAuthState;
  digest: string;
  revision: number;
  previous_digest?: string;
  upgraded?: boolean;
  /** Explicit allowlisted backend action names (empty for Tier 1 static pages). */
  allowed_actions: string[];
  /** Declarative fallback UI page id in the same extension, when declared. */
  fallback_ui?: string;
  files: WebBundleFileEntry[];
  static_findings: StaticScanFinding[];
  receipt?: WebBundleReviewReceipt;
  review_job?: WebBundleReviewJob;
  authorized_at?: string;
}

export interface WebBundlePayload {
  digest: string;
  revision: number;
  entry: string;
  /** Entry HTML bytes decoded as UTF-8. */
  html: string;
  /** Host-served allowlisted local image assets: normalized relative path -> data:image/(png|webp|jpeg);base64,... */
  assets: Record<string, string>;
}

/** UI gate state derived strictly from the server snapshot, receipt, and active review job. */
export type RiskGateViewState =
  | "unreviewed"
  | "reviewing"
  | "high_risk_blocked"
  | "incomplete_blocked"
  | "reviewed_pending_owner"
  | "enabled";

/** Returns the receipt only when it is cryptographically bound to the current page digest and revision. */
export function matchingReceipt(status: WebBundlePageStatus): WebBundleReviewReceipt | undefined {
  const r = status.receipt;
  if (!r) return undefined;
  if (!status.digest || r.digest !== status.digest || r.revision !== status.revision) return undefined;
  return r;
}

/** True only when a matching PASS receipt exists for the exact current digest and revision. */
export function hasValidPassReceipt(status: WebBundlePageStatus): boolean {
  const r = matchingReceipt(status);
  return !!r && r.verdict === "PASS";
}

/** True when a restricted review job is actively queued or running for the current digest. */
export function hasActiveReviewJob(status: WebBundlePageStatus): boolean {
  const j = status.review_job;
  if (!j) return false;
  if (j.digest && status.digest && j.digest !== status.digest) return false;
  return j.status === "queued" || j.status === "running";
}

/**
 * Derives the fail-closed UI gate state from a server status snapshot:
 * - Never enables a bundle without a matching PASS receipt for the exact digest & revision.
 * - Never unlocks owner authorization when HIGH_RISK, INCOMPLETE, reviewing, or unreviewed.
 */
export function deriveRiskGateState(status: WebBundlePageStatus): RiskGateViewState {
  if (status.state === "enabled" && hasValidPassReceipt(status)) return "enabled";
  if (hasActiveReviewJob(status)) return "reviewing";
  const receipt = matchingReceipt(status);
  if (receipt) {
    if (receipt.verdict === "HIGH_RISK") return "high_risk_blocked";
    if (receipt.verdict === "INCOMPLETE") return "incomplete_blocked";
    if (receipt.verdict === "PASS" && status.state === "reviewed_pending_owner") return "reviewed_pending_owner";
  }
  return "unreviewed";
}

/**
 * Strictly gates the explicit owner "Authorize & Enable" action.
 * Unlocked ONLY when server state is `reviewed_pending_owner` with a matching `PASS` receipt and no active review job.
 */
export function canOwnerAuthorize(status: WebBundlePageStatus): boolean {
  return deriveRiskGateState(status) === "reviewed_pending_owner" && hasValidPassReceipt(status);
}

/** Summarizes per-file upgrade diff counts and total byte size. */
export function summarizeBundleFiles(files: readonly WebBundleFileEntry[]): {
  totalFiles: number;
  totalBytes: number;
  added: number;
  modified: number;
  removed: number;
} {
  let totalBytes = 0;
  let added = 0;
  let modified = 0;
  let removed = 0;
  for (const f of files) {
    if (f.diff !== "removed") totalBytes += Math.max(0, f.bytes || 0);
    if (f.diff === "added") added++;
    else if (f.diff === "modified") modified++;
    else if (f.diff === "removed") removed++;
  }
  return { totalFiles: files.filter((f) => f.diff !== "removed").length, totalBytes, added, modified, removed };
}

const SEVERITY_RANK: Record<StaticScanSeverity, number> = { critical: 4, high: 3, warning: 2, info: 1 };

/** Returns the highest severity present in deterministic static scan findings, or null when clean. */
export function highestFindingSeverity(findings: readonly StaticScanFinding[]): StaticScanSeverity | null {
  let best: StaticScanSeverity | null = null;
  for (const f of findings) {
    if (!best || SEVERITY_RANK[f.severity] > SEVERITY_RANK[best]) best = f.severity;
  }
  return best;
}

/** Formats a SHA-256 digest compactly for badges while keeping the full value inspectable. */
export function shortDigest(digest: string, keep = 12): string {
  const clean = digest.replace(/^sha256:/i, "");
  return clean.length > keep ? clean.slice(0, keep) : clean;
}

/** Formats byte counts into readable B / KB / MB strings. */
export function formatByteSize(bytes: number): string {
  const n = Math.max(0, Math.round(bytes));
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(n < 10 * 1024 ? 1 : 0)} KB`;
  return `${(n / (1024 * 1024)).toFixed(2)} MB`;
}

// ── Mockable Hub API Client Adapter ──

export interface ExtensionWebBundleClient {
  getStatus(extensionId: string, pageId: string, manager?: string): Promise<WebBundlePageStatus>;
  startReview(extensionId: string, pageId: string, opts: { digest: string; revision: number; manager?: string }): Promise<WebBundleReviewJob>;
  authorize(extensionId: string, pageId: string, opts: { digest: string; revision: number; receiptId: string; manager?: string }): Promise<WebBundlePageStatus>;
  revoke(extensionId: string, pageId: string, opts?: { manager?: string }): Promise<WebBundlePageStatus>;
  loadBundle(extensionId: string, pageId: string, opts: { digest: string; manager?: string }): Promise<WebBundlePayload>;
}

export const webBundleRoot = (extensionId: string, pageId: string) =>
  `${extRoot()}/${enc(extensionId)}/-/web-bundles/${enc(pageId)}`;

/** Default Hub HTTP adapter wired to PR 2/3 extension Web bundle endpoints. */
export function createHubWebBundleClient(): ExtensionWebBundleClient {
  return {
    getStatus(extensionId, pageId, manager) {
      return api<WebBundlePageStatus>(`${webBundleRoot(extensionId, pageId)}/status`, {
        headers: stampedHeaders(manager),
      });
    },
    startReview(extensionId, pageId, opts) {
      return api<WebBundleReviewJob>(`${webBundleRoot(extensionId, pageId)}/review`, {
        method: "POST",
        json: { digest: opts.digest, revision: opts.revision },
        headers: stampedHeaders(opts.manager),
      });
    },
    authorize(extensionId, pageId, opts) {
      return api<WebBundlePageStatus>(`${webBundleRoot(extensionId, pageId)}/authorize`, {
        method: "POST",
        json: { digest: opts.digest, revision: opts.revision, receipt_id: opts.receiptId, confirmed: true },
        headers: stampedHeaders(opts.manager),
      });
    },
    revoke(extensionId, pageId, opts) {
      return api<WebBundlePageStatus>(`${webBundleRoot(extensionId, pageId)}/revoke`, {
        method: "POST",
        json: {},
        headers: stampedHeaders(opts?.manager),
      });
    },
    loadBundle(extensionId, pageId, opts) {
      const q = new URLSearchParams({ digest: opts.digest });
      return api<WebBundlePayload>(`${webBundleRoot(extensionId, pageId)}/payload?${q}`, {
        headers: stampedHeaders(opts.manager),
      });
    },
  };
}

export const defaultWebBundleClient: ExtensionWebBundleClient = createHubWebBundleClient();
