// Component and workflow tests for ExtensionWebRiskCard, ExtensionWebBundleHost, and ExtensionWebBundleView (#22675):
// covers all 3 server states (unreviewed -> reviewed_pending_owner -> enabled), reviewing progress, HIGH_RISK and
// INCOMPLETE hard blocks, plain-text risk report isolation, unforgeable native host chrome, immediate worker & frame
// teardown on revoke, digest mismatch refusal, and declarative fallback switching.
// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { ApiError } from "../../lib/api";
import {
  reviewOptionKey,
  WEB_BUNDLE_GRANT_REVOKED,
  type ExtensionWebBundleClient,
  type WebBundlePageStatus,
  type WebBundlePayload,
  type WebBundleReviewOption,
} from "../../lib/extension-web-bundle";
import { FRAME_SANDBOX } from "../../lib/html-runtime/sanitize";

// Stub runCard so tests exercise host chrome, digest checks, and worker teardown synchronously in jsdom without WASM.
vi.mock("../../lib/html-runtime/host", async (orig) => {
  const actual = await orig<typeof import("../../lib/html-runtime/host")>();
  return {
    ...actual,
    runCard: vi.fn(),
  };
});
const hubEvents = vi.hoisted(() => new Map<string, Set<(msg: Record<string, unknown>) => void>>());
vi.mock("../../lib/store", async (orig) => ({
  ...await orig<typeof import("../../lib/store")>(),
  onHubEvent(type: string, f: (msg: Record<string, unknown>) => void) {
    if (!hubEvents.has(type)) hubEvents.set(type, new Set());
    hubEvents.get(type)!.add(f);
    return () => hubEvents.get(type)?.delete(f);
  },
}));

import { runCard, type RunOptions } from "../../lib/html-runtime/host";
import { ExtensionWebBundleHost, ExtensionWebBundleView } from "./ExtensionWebBundleHost";
import { ExtensionWebRiskCard } from "./ExtensionWebRiskCard";

const DIGEST_V1 = "sha256:1111222233334444555566667777888899990000aaaabbbbccccddddeeeeffff";
const DIGEST_V2 = "sha256:ffff222233334444555566667777888899990000aaaabbbbccccddddeeee1111";

function baseStatus(overrides: Partial<WebBundlePageStatus> = {}): WebBundlePageStatus {
  return {
    extension_id: "steam",
    extension_name: "Steam",
    page_id: "mahjong-table",
    page_title: "Mahjong Soul Table",
    publisher: { verified: true, name: "Persona Official" },
    tier: "static",
    entry: "index.html",
    state: "unreviewed",
    digest: DIGEST_V1,
    revision: "fixture-revision-1",
    allowed_actions: [],
    fallback_ui: "mahjong-declarative",
    files: [
      { path: "index.html", sha256: "aaaa1111bbbb2222", bytes: 4096, diff: "unchanged" },
      { path: "assets/tiles/5m.png", sha256: "cccc3333dddd4444", bytes: 2048, diff: "added" },
    ],
    static_findings: [
      { id: "f1", code: "INLINE_SCRIPT", severity: "info", path: "index.html", line: 12, summary: "Local script runs inside offline QuickJS sandbox." },
    ],
    ...overrides,
  };
}

function makePayload(overrides: Partial<WebBundlePayload> = {}): WebBundlePayload {
  return {
    digest: DIGEST_V1,
    revision: "fixture-revision-1",
    entry: "index.html",
    html: `<button data-tile="5m">5m</button>`,
    assets: {},
    ...overrides,
  };
}

function enabledStatus(overrides: Partial<WebBundlePageStatus> = {}): WebBundlePageStatus {
  return baseStatus({
    state: "enabled",
    activation_id: "active-page",
    grant_id: "active-grant",
    authorized_at: "2026-12-04T12:05:00Z",
    receipt: {
      receipt_id: "r-pass", digest: DIGEST_V1, revision: "fixture-revision-1",
      verdict: "PASS", report: "Reviewed the example bundle.", reviewed_at: "2026-12-04T12:00:00Z",
    },
    ...overrides,
  });
}

function clientFor(status: WebBundlePageStatus): ExtensionWebBundleClient {
  return {
    getStatus: vi.fn(async () => status), startReview: vi.fn(async () => status),
    authorize: vi.fn(async () => status), revoke: vi.fn(async () => status),
    loadBundle: vi.fn(async () => makePayload()),
    invokeAction: vi.fn(async () => ({ state: "complete" })),
  };
}

let container: HTMLDivElement;
let root: Root | null = null;

function mount(node: ReactNode) {
  act(() => {
    root ??= createRoot(container);
    root.render(node);
  });
}

function byTestId<T extends HTMLElement = HTMLElement>(id: string): T {
  const el = container.querySelector(`[data-testid="${id}"]`);
  expect(el, `missing [data-testid="${id}"]`).toBeTruthy();
  return el as T;
}

function click(el: HTMLElement) {
  act(() => {
    el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
  });
}

function selectValue(el: HTMLSelectElement, value: string) {
  act(() => {
    const setter = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!;
    setter.call(el, value);
    el.dispatchEvent(new Event("change", { bubbles: true }));
  });
}

const REVIEW_OPTIONS: WebBundleReviewOption[] = [
  { provider: "openai", model: "gpt-5", label: "OpenAI · GPT-5" },
  { provider: "launcher.codex", model: "codex-mini", effort: "high", label: "Codex Local", default: true },
  { provider: "anthropic", label: "Claude Direct" },
];

beforeAll(async () => {
  (globalThis as Record<string, unknown>).IS_REACT_ACT_ENVIRONMENT = true;
  await initI18n("en");
});

beforeEach(() => {
  vi.clearAllMocks();
  vi.mocked(runCard).mockImplementation((opts: RunOptions) => {
    const worker = opts.worker?.();
    opts.onState({ kind: "loading" });
    opts.onState({ kind: "running" });
    return {
      stop: () => {
        worker?.terminate();
        opts.onState({ kind: "stopped", reason: "user" });
      },
    };
  });
  container = document.createElement("div");
  document.body.appendChild(container);
  root = null;
});

afterEach(() => {
  if (root) {
    act(() => root!.unmount());
    root = null;
  }
  container.remove();
  vi.restoreAllMocks();
});

describe("ExtensionWebRiskCard", () => {
  it("locks Authorize & Enable in unreviewed state and launches owner Agent review", () => {
    const onStartReview = vi.fn();
    const onAuthorize = vi.fn();
    const onFallback = vi.fn();
    mount(
      <ExtensionWebRiskCard
        status={baseStatus({ publisher: { verified: false } })}
        onStartReview={onStartReview}
        onAuthorize={onAuthorize}
        onSwitchToFallback={onFallback}
      />,
    );

    // Anti-phishing notice and prominent Unsigned / Local publisher badge
    expect(container.textContent).toContain("Never enter passwords or Persona secrets");
    expect(container.textContent).toContain("Unsigned / Local");

    // Authorize CTA strictly disabled before PASS receipt
    const authBtn = byTestId<HTMLButtonElement>("ext-web-authorize-btn");
    expect(authBtn.disabled).toBe(true);
    click(authBtn);
    expect(onAuthorize).not.toHaveBeenCalled();

    // Primary Review CTA starts the restricted Agent review
    const reviewBtn = byTestId<HTMLButtonElement>("ext-web-review-btn");
    expect(reviewBtn.textContent).toContain("Review Code Risk with My Agent");
    click(reviewBtn);
    expect(onStartReview).toHaveBeenCalledTimes(1);

    // Declarative fallback link works anytime
    click(byTestId("ext-web-fallback-btn"));
    expect(onFallback).toHaveBeenCalledTimes(1);
  });

  it("hard-blocks Authorize & Enable on HIGH_RISK and INCOMPLETE verdicts", () => {
    const onAuthorize = vi.fn();
    mount(
      <ExtensionWebRiskCard
        status={baseStatus({
          state: "reviewed_pending_owner",
          receipt: {
            receipt_id: "r-high",
            digest: DIGEST_V1,
            revision: "fixture-revision-1",
            verdict: "HIGH_RISK",
            report: "Detected credential phishing form.",
            block_reason: "Credential phishing pattern detected.",
            reviewed_at: "2026-12-04T12:00:00Z",
          },
        })}
        onStartReview={vi.fn()}
        onAuthorize={onAuthorize}
      />,
    );

    expect(container.textContent).toContain("Authorization blocked by high-risk findings");
    expect(container.textContent).toContain("Credential phishing pattern detected.");
    const authHigh = byTestId<HTMLButtonElement>("ext-web-authorize-btn");
    expect(authHigh.disabled).toBe(true);
    click(authHigh);
    expect(onAuthorize).not.toHaveBeenCalled();

    mount(
      <ExtensionWebRiskCard
        status={baseStatus({
          state: "reviewed_pending_owner",
          receipt: {
            receipt_id: "r-inc",
            digest: DIGEST_V1,
            revision: "fixture-revision-1",
            verdict: "INCOMPLETE",
            report: "Agent session timed out.",
            reviewed_at: "2026-12-04T12:00:00Z",
          },
        })}
        onStartReview={vi.fn()}
        onAuthorize={onAuthorize}
      />,
    );
    expect(container.textContent).toContain("Agent review did not complete");
    expect(byTestId<HTMLButtonElement>("ext-web-authorize-btn").disabled).toBe(true);
  });

  it("renders PASS report strictly as plain text and unlocks Authorize & Enable", () => {
    const onAuthorize = vi.fn();
    const rawReport = `Summary: Safe offline trainer.\nSuspicious literal: <img src=x onerror=alert(1)>`;
    mount(
      <ExtensionWebRiskCard
        status={baseStatus({
          state: "reviewed_pending_owner",
          upgraded: true,
          files: [
            { path: "index.html", sha256: "newsha1", previous_sha256: "oldsha1", bytes: 5120, diff: "modified" },
            { path: "assets/new.png", sha256: "newsha2", bytes: 1024, diff: "added" },
            { path: "assets/old.png", sha256: "oldsha3", bytes: 900, diff: "removed" },
          ],
          receipt: {
            receipt_id: "r-pass",
            digest: DIGEST_V1,
            revision: "fixture-revision-1",
            verdict: "PASS",
            report: rawReport,
            reviewed_at: "2026-12-04T12:00:00Z",
          },
        })}
        onStartReview={vi.fn()}
        onAuthorize={onAuthorize}
      />,
    );

    // Report rendered strictly as plain text (no injected <img> element!)
    const reportEl = container.querySelector("[data-agent-risk-report]");
    expect(reportEl?.textContent).toBe(rawReport);
    expect(container.querySelector("img[src='x']")).toBeNull();

    // Upgrade notice and expandable file diff list
    expect(container.querySelector("[data-upgrade-banner]")).toBeTruthy();
    click(byTestId("ext-web-files-toggle"));
    expect(container.querySelector("[data-file-diff='modified']")?.textContent).toContain("newsha1");
    expect(container.querySelector("[data-file-diff='added']")).toBeTruthy();
    expect(container.querySelector("[data-file-diff='removed']")).toBeTruthy();

    // Static scan panel expands cleanly
    click(byTestId("ext-web-scan-toggle"));
    expect(container.querySelector("[data-scan-finding='INLINE_SCRIPT']")).toBeTruthy();

    // Authorize CTA unlocked and fires callback
    const authBtn = byTestId<HTMLButtonElement>("ext-web-authorize-btn");
    expect(authBtn.disabled).toBe(false);
    click(authBtn);
    expect(onAuthorize).toHaveBeenCalledTimes(1);
  });

  it("hides the review-model picker when options are empty/omitted and renders a read-only pill for a single option", () => {
    const onStartReview = vi.fn();
    mount(<ExtensionWebRiskCard status={baseStatus()} onStartReview={onStartReview} onAuthorize={vi.fn()} />);
    expect(container.querySelector("[data-review-model-row]")).toBeNull();
    click(byTestId("ext-web-review-btn"));
    expect(onStartReview).toHaveBeenCalledWith();

    onStartReview.mockClear();
    mount(
      <ExtensionWebRiskCard
        status={baseStatus({ review_options: [REVIEW_OPTIONS[1]] })}
        onStartReview={onStartReview}
        onAuthorize={vi.fn()}
      />,
    );
    expect(container.querySelector('[data-testid="ext-web-review-model-select"]')).toBeNull();
    const readonly = byTestId("ext-web-review-model-readonly");
    expect(readonly.textContent).toContain("Review model");
    expect(readonly.textContent).toContain("Codex Local");
    click(byTestId("ext-web-review-btn"));
    expect(onStartReview).toHaveBeenCalledWith({
      provider: "launcher.codex",
      model: "codex-mini",
      effort: "high",
    });
  });

  it("defaults to the server-marked default option, switches models cleanly, disables while reviewing, and works for retry/re-run", () => {
    const onStartReview = vi.fn();
    mount(
      <ExtensionWebRiskCard
        status={baseStatus({ review_options: REVIEW_OPTIONS })}
        onStartReview={onStartReview}
        onAuthorize={vi.fn()}
      />,
    );

    const select = byTestId<HTMLSelectElement>("ext-web-review-model-select");
    expect(select.disabled).toBe(false);
    expect(select.value).toBe(reviewOptionKey(REVIEW_OPTIONS[1]));
    expect(Array.from(select.options).map((o) => o.textContent)).toEqual([
      "OpenAI · GPT-5",
      "Codex Local (Default)",
      "Claude Direct",
    ]);

    // Switch to an option without model/effort and start review
    selectValue(select, reviewOptionKey(REVIEW_OPTIONS[2]));
    click(byTestId("ext-web-review-btn"));
    expect(onStartReview).toHaveBeenLastCalledWith({ provider: "anthropic" });

    // Disabled while busyAction === "review" or gateState === "reviewing"
    mount(
      <ExtensionWebRiskCard
        status={baseStatus({ review_options: REVIEW_OPTIONS })}
        busyAction="review"
        onStartReview={onStartReview}
        onAuthorize={vi.fn()}
      />,
    );
    expect(byTestId<HTMLSelectElement>("ext-web-review-model-select").disabled).toBe(true);

    mount(
      <ExtensionWebRiskCard
        status={baseStatus({
          review_options: REVIEW_OPTIONS,
          review_job: { job_id: "j-1", status: "running", digest: DIGEST_V1 },
        })}
        onStartReview={onStartReview}
        onAuthorize={vi.fn()}
      />,
    );
    expect(byTestId<HTMLSelectElement>("ext-web-review-model-select").disabled).toBe(true);

    // Re-run after PASS and Retry after INCOMPLETE can both switch models and re-submit
    for (const verdict of ["INCOMPLETE", "PASS", "HIGH_RISK"] as const) {
      mount(
        <ExtensionWebRiskCard
          status={baseStatus({
            state: "reviewed_pending_owner",
            review_options: REVIEW_OPTIONS,
            receipt: {
              receipt_id: `r-${verdict}`,
              digest: DIGEST_V1,
              revision: "fixture-revision-1",
              verdict,
              report: `Report for ${verdict}`,
              reviewed_at: "2026-12-05T10:00:00Z",
            },
          })}
          onStartReview={onStartReview}
          onAuthorize={vi.fn()}
        />,
      );
      const rerunSelect = byTestId<HTMLSelectElement>("ext-web-review-model-select");
      expect(rerunSelect.disabled).toBe(false);
      selectValue(rerunSelect, reviewOptionKey(REVIEW_OPTIONS[0]));
      click(byTestId("ext-web-review-btn"));
      expect(onStartReview).toHaveBeenLastCalledWith({ provider: "openai", model: "gpt-5" });
    }
  });
});

describe("ExtensionWebBundleHost and ExtensionWebBundleView", () => {
  it("opens a Persona confirmation outside the iframe and forwards only allowlisted, confirmed actions", async () => {
    const status = enabledStatus({ tier: "privileged", backend_artifact_digest: "backend",
      allowed_actions: ["solve", "reset"], destructive_actions: ["reset"] });
    const client = clientFor(status);
    const signal = new AbortController().signal;
    mount(<ExtensionWebBundleHost status={status} payload={makePayload()} client={client} onRevoke={vi.fn()} />);
    const options = vi.mocked(runCard).mock.lastCall![0];
    expect(options.info.bridge).toBe("extension_action");
    expect(await options.onAction!("unlisted", {}, signal)).toBe(false);
    expect(client.invokeAction).not.toHaveBeenCalled();
    expect(await options.onAction!("solve", { input: "example" }, signal)).toEqual({ state: "complete" });
    expect(client.invokeAction).toHaveBeenLastCalledWith("steam", "mahjong-table", "solve", expect.objectContaining({
      grant_id: status.grant_id, activation_id: status.activation_id, backend_artifact_digest: "backend", confirmed: false,
    }));
    let result: ReturnType<NonNullable<RunOptions["onAction"]>>;
    act(() => { result = options.onAction!("reset", {}, signal); });
    const dialog = document.querySelector('[role="dialog"]')!;
    expect(dialog.textContent).toContain("This action can change or remove data.");
    expect(container.querySelector("iframe")!.contains(dialog)).toBe(false);
    expect(client.invokeAction).toHaveBeenCalledTimes(1);
    await act(async () => {
      (dialog.querySelector('[data-testid="ext-web-confirm-action"]') as HTMLButtonElement).click();
      expect(await result).toEqual({ state: "complete" });
    });
    expect(client.invokeAction).toHaveBeenLastCalledWith("steam", "mahjong-table", "reset", expect.objectContaining({ confirmed: true }));
  });

  it("synchronously clears the live frame on its Hub grant revocation and rejects a stale enabled status", async () => {
    const status = enabledStatus();
    const client = clientFor(status);
    const terminate = vi.fn();
    mount(<ExtensionWebBundleView extensionId="steam" pageId="mahjong-table" manager="manager-example"
      initialStatus={status} client={client} worker={() => ({ terminate }) as unknown as Worker} />);
    await act(async () => {});
    const frame = container.querySelector("iframe")!;
    expect(frame).toBeTruthy();
    frame.srcdoc = "<p>Previous drawing</p>";
    const emit = (manager: string, grant: string) => hubEvents.get(WEB_BUNDLE_GRANT_REVOKED)?.forEach(
      (receive) => receive({ manager, grant_id: grant }),
    );
    act(() => { emit("manager-other", "active-grant"); emit("manager-example", "old-grant"); });
    expect(terminate).not.toHaveBeenCalled();
    await act(async () => {
      emit("manager-example", "active-grant");
      expect(terminate).toHaveBeenCalledTimes(1);
      expect(frame.srcdoc).toBe("");
      expect(container.querySelector("iframe")).toBeNull();
      expect(container.querySelector("[data-extension-web-risk-card]")).toBeTruthy();
    });
    expect(client.getStatus).toHaveBeenCalledTimes(1);
    expect(client.loadBundle).toHaveBeenCalledTimes(1);
    expect(container.querySelector("iframe")).toBeNull();
  });

  it("never loads an initial status whose grant was revoked before the queued render", async () => {
    const status = enabledStatus();
    const client = clientFor(status);
    let reply!: (status: WebBundlePageStatus) => void;
    vi.mocked(client.getStatus).mockReturnValueOnce(new Promise((resolve) => { reply = resolve; }));
    mount(<ExtensionWebBundleView extensionId="steam" pageId="mahjong-table" manager="manager-example" client={client} />);
    await act(async () => {
      reply(status);
      await Promise.resolve();
      for (const receive of hubEvents.get(WEB_BUNDLE_GRANT_REVOKED) ?? []) {
        receive({ manager: "manager-example", grant_id: status.grant_id });
      }
    });
    expect(container.querySelector("[data-extension-web-risk-card]")).toBeTruthy();
    expect(client.loadBundle).not.toHaveBeenCalled();
  });

  it("renders unforgeable host chrome outside sandbox iframe and terminates worker immediately on revoke", () => {
    const terminate = vi.fn();
    const fakeWorker = () => ({ terminate, postMessage: vi.fn() }) as unknown as Worker;
    const onRevoke = vi.fn();
    const enabledStatus = baseStatus({
      state: "enabled",
      authorized_at: "2026-12-04T12:05:00Z",
      receipt: {
        receipt_id: "r-pass",
        digest: DIGEST_V1,
        revision: "fixture-revision-1",
        verdict: "PASS",
        report: "Clean offline bundle.",
        reviewed_at: "2026-12-04T12:00:00Z",
      },
    });

    mount(
      <ExtensionWebBundleHost
        status={enabledStatus}
        payload={makePayload()}
        onRevoke={onRevoke}
        worker={fakeWorker}
      />,
    );

    // Unforgeable chrome sits OUTSIDE the sandbox viewport
    const chrome = container.querySelector("[data-extension-web-chrome]");
    const sandbox = container.querySelector("[data-extension-web-sandbox]");
    const iframe = sandbox?.querySelector("iframe");
    expect(chrome).toBeTruthy();
    expect(sandbox).toBeTruthy();
    expect(iframe).toBeTruthy();
    expect(chrome?.contains(iframe!)).toBe(false);
    expect(iframe?.getAttribute("sandbox")).toBe(FRAME_SANDBOX);
    expect(chrome?.textContent).toContain("Steam");
    expect(chrome?.textContent).toContain("Verified · Persona Official");
    expect(chrome?.textContent).toContain("Sandboxed Web View · Offline");

    // Clicking Disable / Revoke immediately terminates worker and tears down the iframe
    click(byTestId("ext-web-revoke-btn"));
    expect(terminate).toHaveBeenCalledTimes(1);
    expect(onRevoke).toHaveBeenCalledTimes(1);
    expect(container.querySelector("iframe")).toBeNull();
    expect(container.querySelector("[data-extension-web-host]")?.getAttribute("data-sandbox-reason")).toBe("revoked");
  });

  it("refuses to mount sandbox when payload digest mismatches status digest", () => {
    const enabledStatus = baseStatus({
      state: "enabled",
      receipt: {
        receipt_id: "r-pass",
        digest: DIGEST_V1,
        revision: "fixture-revision-1",
        verdict: "PASS",
        report: "Clean.",
        reviewed_at: "2026-12-04T12:00:00Z",
      },
    });
    mount(
      <ExtensionWebBundleHost
        status={enabledStatus}
        payload={makePayload({ digest: DIGEST_V2 })}
        onRevoke={vi.fn()}
      />,
    );
    expect(container.querySelector("iframe")).toBeNull();
    expect(container.querySelector("[data-extension-web-host]")?.getAttribute("data-sandbox-reason")).toBe("digest_mismatch");
  });

  it("restarts the sandbox cleanly when Run again is clicked after a runtime stop", () => {
    const enabledStatus = baseStatus({
      state: "enabled",
      authorized_at: "2026-12-04T12:05:00Z",
      receipt: {
        receipt_id: "r-pass",
        digest: DIGEST_V1,
        revision: "fixture-revision-1",
        verdict: "PASS",
        report: "Clean.",
        reviewed_at: "2026-12-04T12:00:00Z",
      },
    });
    const mockedRunCard = vi.mocked(runCard);
    let capturedOnState: RunOptions["onState"] | null = null;
    mockedRunCard.mockImplementation((opts) => {
      capturedOnState = opts.onState;
      opts.onState({ kind: "loading" });
      opts.onState({ kind: "running" });
      return { stop: vi.fn() };
    });

    mount(
      <ExtensionWebBundleHost
        status={enabledStatus}
        payload={makePayload()}
        onRevoke={vi.fn()}
      />,
    );
    expect(mockedRunCard).toHaveBeenCalledTimes(1);
    expect(container.querySelector("iframe")).toBeTruthy();
    expect(container.querySelector("[data-extension-web-host]")?.getAttribute("data-sandbox-state")).toBe("running");

    // Simulate runtime self-stop (e.g. QuickJS time limit).
    act(() => {
      capturedOnState?.({ kind: "stopped", reason: "time" });
    });
    expect(container.querySelector("iframe")).toBeNull();
    expect(container.querySelector("[data-extension-web-host]")?.getAttribute("data-sandbox-state")).toBe("stopped");
    expect(container.querySelector("[data-extension-web-host]")?.getAttribute("data-sandbox-reason")).toBe("time");

    // Clicking Run again remounts the iframe and starts a new sandbox run.
    click(byTestId("ext-web-retry-btn"));
    expect(mockedRunCard).toHaveBeenCalledTimes(2);
    expect(container.querySelector("iframe")).toBeTruthy();
    expect(container.querySelector("[data-extension-web-host]")?.getAttribute("data-sandbox-state")).toBe("running");
  });

  it("recovers automatically when a matching digest payload arrives after a digest mismatch", () => {
    const statusV1 = baseStatus({
      state: "enabled",
      digest: DIGEST_V1,
      revision: "fixture-revision-1",
      receipt: {
        receipt_id: "r-pass-1",
        digest: DIGEST_V1,
        revision: "fixture-revision-1",
        verdict: "PASS",
        report: "Clean v1.",
        reviewed_at: "2026-12-04T12:00:00Z",
      },
    });
    const statusV2 = baseStatus({
      state: "enabled",
      digest: DIGEST_V2,
      revision: "fixture-revision-2",
      receipt: {
        receipt_id: "r-pass-2",
        digest: DIGEST_V2,
        revision: "fixture-revision-2",
        verdict: "PASS",
        report: "Clean v2.",
        reviewed_at: "2026-12-04T12:10:00Z",
      },
    });
    const mockedRunCard = vi.mocked(runCard);
    mockedRunCard.mockImplementation((opts) => {
      opts.onState({ kind: "loading" });
      opts.onState({ kind: "running" });
      return { stop: vi.fn() };
    });

    // 1. Mount running with matching v1 payload
    mount(
      <ExtensionWebBundleHost
        status={statusV1}
        payload={makePayload({ digest: DIGEST_V1, revision: "fixture-revision-1" })}
        onRevoke={vi.fn()}
      />,
    );
    expect(mockedRunCard).toHaveBeenCalledTimes(1);
    expect(container.querySelector("iframe")).toBeTruthy();

    // 2. Status upgrades to v2 while payload is still v1 -> immediate teardown
    mount(
      <ExtensionWebBundleHost
        status={statusV2}
        payload={makePayload({ digest: DIGEST_V1, revision: "fixture-revision-1" })}
        onRevoke={vi.fn()}
      />,
    );
    expect(container.querySelector("iframe")).toBeNull();
    expect(container.querySelector("[data-extension-web-host]")?.getAttribute("data-sandbox-reason")).toBe("digest_mismatch");

    // 3. Matching v2 payload arrives -> automatically remounts and starts v2
    mount(
      <ExtensionWebBundleHost
        status={statusV2}
        payload={makePayload({ digest: DIGEST_V2, revision: "fixture-revision-2", html: `<button data-tile="6m">6m</button>` })}
        onRevoke={vi.fn()}
      />,
    );
    expect(mockedRunCard).toHaveBeenCalledTimes(2);
    expect(container.querySelector("iframe")).toBeTruthy();
    expect(container.querySelector("[data-extension-web-host]")?.getAttribute("data-sandbox-state")).toBe("running");
  });

  it("drives the full 3-state flow: unreviewed -> reviewing -> reviewed_pending_owner -> enabled -> revoked", async () => {
    const passReceipt = {
      receipt_id: "r-pass-1",
      digest: DIGEST_V1,
      revision: "fixture-revision-1",
      verdict: "PASS" as const,
      report: "Verified safe offline Mahjong table.",
      reviewed_at: "2026-12-04T12:00:00Z",
    };

    let currentStatus = baseStatus({ state: "unreviewed" });
    const terminate = vi.fn();
    let acknowledgeRevoke: (status: WebBundlePageStatus) => void = () => undefined;
    const client: ExtensionWebBundleClient = {
      getStatus: vi.fn(async () => currentStatus),
      startReview: vi.fn(async () => {
        const job = { job_id: "j-1", status: "running" as const, digest: DIGEST_V1, session_id: "s-review" };
        // Next poll returns PASS receipt in reviewed_pending_owner
        currentStatus = baseStatus({ state: "reviewed_pending_owner", receipt: passReceipt });
        return baseStatus({ review_job: job });
      }),
      authorize: vi.fn(async () => {
        currentStatus = baseStatus({ state: "enabled", receipt: passReceipt, authorized_at: "2026-12-04T12:05:00Z" });
        return currentStatus;
      }),
      revoke: vi.fn(() => new Promise<WebBundlePageStatus>((resolve) => { acknowledgeRevoke = resolve; })),
      loadBundle: vi.fn(async () => makePayload()),
      invokeAction: vi.fn(),
    };

    mount(
      <ExtensionWebBundleView
        extensionId="steam"
        pageId="mahjong-table"
        client={client}
        worker={() => ({ terminate, postMessage: vi.fn() }) as unknown as Worker}
      />,
    );

    // 1. Starts in unreviewed state with Authorize locked
    await act(async () => {
      await Promise.resolve();
    });
    await vi.waitFor(() => expect(container.querySelector('[data-testid="ext-web-review-btn"]')).toBeTruthy());
    expect(byTestId<HTMLButtonElement>("ext-web-authorize-btn").disabled).toBe(true);

    // 2. Click Review -> transitions to reviewing -> poll transitions to reviewed_pending_owner
    vi.useFakeTimers();
    try {
      await act(async () => {
        byTestId("ext-web-review-btn").dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
        await Promise.resolve();
      });
      expect(client.startReview).toHaveBeenCalledWith("steam", "mahjong-table", { digest: DIGEST_V1, revision: "fixture-revision-1", manager: undefined });
      expect(container.textContent).toContain("Your Agent is reviewing");

      await act(async () => {
        await vi.advanceTimersByTimeAsync(2100);
      });
    } finally {
      vi.useRealTimers();
    }

    // 3. PASS receipt shown above the fold, Authorize now unlocked
    await act(async () => {
      await Promise.resolve();
    });
    await vi.waitFor(() => expect(byTestId<HTMLButtonElement>("ext-web-authorize-btn").disabled).toBe(false));
    expect(container.textContent).toContain("Verified safe offline Mahjong table.");

    // 4. Authorize & Enable -> loads bundle payload and mounts sandbox host
    await act(async () => {
      byTestId("ext-web-authorize-btn").dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
      await Promise.resolve();
      await Promise.resolve();
    });
    await vi.waitFor(() => expect(container.querySelector('[data-testid="ext-web-revoke-btn"]')).toBeTruthy());
    expect(client.authorize).toHaveBeenCalledWith("steam", "mahjong-table", {
      digest: DIGEST_V1,
      revision: "fixture-revision-1",
      manager: undefined,
    });
    expect(client.loadBundle).toHaveBeenCalledWith("steam", "mahjong-table", {
      digest: DIGEST_V1, manager: undefined, signal: expect.any(AbortSignal),
    });

    // 5. Revoke -> immediately terminates worker and returns to locked Risk Card
    await act(async () => {
      byTestId("ext-web-revoke-btn").dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
      await Promise.resolve();
    });
    expect(terminate).toHaveBeenCalledTimes(1);
    expect(client.loadBundle).toHaveBeenCalledTimes(1);
    expect(client.revoke).toHaveBeenCalledWith("steam", "mahjong-table", {
      digest: DIGEST_V1,
      revision: "fixture-revision-1",
      manager: undefined,
    });
    await act(async () => acknowledgeRevoke(baseStatus({ state: "reviewed_pending_owner", revision: "fixture-revision-2" })));
    await vi.waitFor(() => expect(byTestId<HTMLButtonElement>("ext-web-authorize-btn").disabled).toBe(true));
    expect(client.revoke).toHaveBeenCalledTimes(1);
  });

  it("preserves manual reviewer selection across polls and resets when options disappear or digest changes", async () => {
    const optionsV1 = REVIEW_OPTIONS;
    const optionsWithoutAnthropic = REVIEW_OPTIONS.slice(0, 2);
    let pollStatus = baseStatus({
      review_options: optionsV1,
      review_job: { job_id: "j-poll", status: "running", digest: DIGEST_V1 },
    });
    const client: ExtensionWebBundleClient = {
      getStatus: vi.fn(async () => pollStatus),
      // Mirrors the server's POST /review reply which omits review_options.
      startReview: vi.fn(async () => baseStatus({ review_job: { job_id: "j-poll", status: "running", digest: DIGEST_V1 } })),
      authorize: vi.fn(async () => baseStatus()),
      revoke: vi.fn(async () => baseStatus()),
      loadBundle: vi.fn(async () => makePayload()),
      invokeAction: vi.fn(async () => ({ state: "complete" })),
    };

    mount(
      <ExtensionWebBundleView
        extensionId="steam"
        pageId="mahjong-table"
        initialStatus={baseStatus({ review_options: optionsV1 })}
        client={client}
      />,
    );

    const select = byTestId<HTMLSelectElement>("ext-web-review-model-select");
    expect(select.value).toBe(reviewOptionKey(optionsV1[1]));

    // Manually select Claude Direct and start review
    selectValue(select, reviewOptionKey(optionsV1[2]));
    expect(select.value).toBe(reviewOptionKey(optionsV1[2]));

    vi.useFakeTimers();
    try {
      await act(async () => {
        byTestId("ext-web-review-btn").dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
        await Promise.resolve();
      });
      expect(client.startReview).toHaveBeenCalledWith("steam", "mahjong-table", {
        digest: DIGEST_V1,
        revision: "fixture-revision-1",
        manager: undefined,
        reviewer: { provider: "anthropic" },
      });
      // Picker stays visible, disabled, and keeps the user's pick even though POST /review omitted review_options
      const duringReview = byTestId<HTMLSelectElement>("ext-web-review-model-select");
      expect(duringReview.disabled).toBe(true);
      expect(duringReview.value).toBe(reviewOptionKey(optionsV1[2]));

      // First poll still includes Claude Direct -> manual selection preserved
      await act(async () => {
        await vi.advanceTimersByTimeAsync(2100);
      });
      expect(byTestId<HTMLSelectElement>("ext-web-review-model-select").value).toBe(reviewOptionKey(optionsV1[2]));

      // Next poll drops Claude Direct and completes review -> resets cleanly to server default (Codex Local)
      pollStatus = baseStatus({
        state: "reviewed_pending_owner",
        review_options: optionsWithoutAnthropic,
        receipt: {
          receipt_id: "r-pass-2",
          digest: DIGEST_V1,
          revision: "fixture-revision-1",
          verdict: "PASS",
          report: "Looks safe.",
          reviewed_at: "2026-12-05T10:05:00Z",
        },
      });
      await act(async () => {
        await vi.advanceTimersByTimeAsync(2100);
      });
    } finally {
      vi.useRealTimers();
    }

    expect(byTestId<HTMLSelectElement>("ext-web-review-model-select").value).toBe(reviewOptionKey(optionsWithoutAnthropic[1]));
    expect(byTestId<HTMLSelectElement>("ext-web-review-model-select").disabled).toBe(false);

    // Selecting another option then upgrading to a new digest resets cleanly to the default
    selectValue(byTestId<HTMLSelectElement>("ext-web-review-model-select"), reviewOptionKey(optionsWithoutAnthropic[0]));
    expect(byTestId<HTMLSelectElement>("ext-web-review-model-select").value).toBe(reviewOptionKey(optionsWithoutAnthropic[0]));
    mount(
      <ExtensionWebBundleView
        extensionId="steam"
        pageId="mahjong-table"
        initialStatus={baseStatus({ digest: DIGEST_V2, revision: "fixture-revision-2", review_options: optionsWithoutAnthropic })}
        client={client}
      />,
    );
    expect(byTestId<HTMLSelectElement>("ext-web-review-model-select").value).toBe(reviewOptionKey(optionsWithoutAnthropic[1]));
  });

  it("shows a localized inline error and refreshes stale options on 400 web_bundle_invalid_reviewer", async () => {
    const staleOptions: WebBundleReviewOption[] = [
      { provider: "launcher.codex", model: "codex-old", label: "Codex Old", default: true },
      { provider: "openai", model: "gpt-5", label: "OpenAI · GPT-5" },
    ];
    const freshOptions: WebBundleReviewOption[] = [
      { provider: "openai", model: "gpt-5", label: "OpenAI · GPT-5", default: true },
      { provider: "anthropic", model: "claude-sonnet", label: "Claude Direct" },
    ];
    const client: ExtensionWebBundleClient = {
      getStatus: vi.fn(async () => baseStatus({ review_options: freshOptions })),
      startReview: vi.fn()
        .mockRejectedValueOnce(new ApiError(400, "invalid request", { code: "web_bundle_invalid_reviewer" }))
        .mockResolvedValueOnce(baseStatus({ review_job: { job_id: "j-fresh", status: "running", digest: DIGEST_V1 } })),
      authorize: vi.fn(async () => baseStatus()),
      revoke: vi.fn(async () => baseStatus()),
      loadBundle: vi.fn(async () => makePayload()),
      invokeAction: vi.fn(async () => ({ state: "complete" })),
    };

    mount(
      <ExtensionWebBundleView
        extensionId="steam"
        pageId="mahjong-table"
        initialStatus={baseStatus({ review_options: staleOptions })}
        client={client}
      />,
    );

    const select = byTestId<HTMLSelectElement>("ext-web-review-model-select");
    expect(select.value).toBe(reviewOptionKey(staleOptions[0]));

    await act(async () => {
      byTestId("ext-web-review-btn").dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
      await Promise.resolve();
      await Promise.resolve();
    });

    await vi.waitFor(() => {
      expect(container.querySelector('[role="alert"]')?.textContent).toContain("no longer available");
    });
    expect(client.getStatus).toHaveBeenCalledTimes(1);
    const refreshedSelect = byTestId<HTMLSelectElement>("ext-web-review-model-select");
    expect(Array.from(refreshedSelect.options).map((o) => o.textContent)).toEqual([
      "OpenAI · GPT-5 (Default)",
      "Claude Direct",
    ]);
    expect(refreshedSelect.value).toBe(reviewOptionKey(freshOptions[0]));

    // User can immediately start review with the refreshed default model
    await act(async () => {
      byTestId("ext-web-review-btn").dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
      await Promise.resolve();
    });
    expect(client.startReview).toHaveBeenLastCalledWith("steam", "mahjong-table", {
      digest: DIGEST_V1,
      revision: "fixture-revision-1",
      manager: undefined,
      reviewer: { provider: "openai", model: "gpt-5" },
    });
  });
});
