// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../../i18n";
import { createPrng } from "../../../test/mbt-engine";

interface DeferredPublish {
  title: string;
  html: string;
  ownerAtStart: string;
  resolve: (res: { draft: { draft_id: string } }) => void;
  reject: (err: unknown) => void;
}

const harness = vi.hoisted(() => ({
  currentOwner: "owner-a",
  ownerListeners: new Set<() => void>(),
  publishes: [] as DeferredPublish[],
  navigations: [] as { name: string; draft?: string }[],
  toasts: [] as { text: string; tone?: string }[],
}));

const setOwner = (next: string) => {
  harness.currentOwner = next;
  harness.ownerListeners.forEach((fn) => fn());
};

vi.mock("../../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../../lib/api")>()),
  credentialOwner: () => harness.currentOwner,
  subscribeCredentialOwner: (listener: () => void) => {
    harness.ownerListeners.add(listener);
    return () => harness.ownerListeners.delete(listener);
  },
}));

vi.mock("../../../lib/artifacts-availability", () => ({
  useArtifactsEnabled: () => true,
}));

vi.mock("../../../lib/artifacts", () => ({
  createArtifactDraftJSON: (body: { title: string; html: string }) =>
    new Promise<{ draft: { draft_id: string } }>((resolve, reject) => {
      harness.publishes.push({
        title: body.title,
        html: body.html,
        ownerAtStart: harness.currentOwner,
        resolve,
        reject,
      });
    }),
}));

vi.mock("../../../lib/router", async (orig) => ({
  ...(await orig<typeof import("../../../lib/router")>()),
  navigate: (to: { name: string; draft?: string }) => {
    harness.navigations.push(to);
  },
}));

vi.mock("../../../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../../../ui/atoms")>()),
  toast: (text: string, tone?: string) => {
    harness.toasts.push({ text, tone });
  },
}));

const { HtmlPreview } = await import("./HtmlPreview");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

const chipBtn = (label: string) =>
  [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === label);

const frame = () => host.querySelector<HTMLIFrameElement>("iframe");

beforeEach(async () => {
  await initI18n("en");
  harness.currentOwner = "owner-a";
  harness.ownerListeners.clear();
  harness.publishes.length = 0;
  harness.navigations.length = 0;
  harness.toasts.length = 0;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("HtmlPreview target policy reset and publish fencing", () => {
  it("resets scripts and network permissions synchronously when switching to another HTML file or machine", async () => {
    const trustedHtml = "<html><body><h1>Trusted</h1><script>window.ok=1</script></body></html>";
    const untrustedHtml = "<html><body><h1>Untrusted</h1><script>window.pwn=1</script></body></html>";

    act(() =>
      root.render(<HtmlPreview html={trustedHtml} title="trusted.html" mid="m1" path="/safe/trusted.html" />),
    );
    await flush();

    // Enable scripts and network on the trusted file.
    act(() => chipBtn(t("session-files-htmlpreview.scripts"))!.click());
    act(() => chipBtn(t("session-files-htmlpreview.network"))!.click());
    await flush();
    expect(chipBtn(t("session-files-htmlpreview.scripts"))!.getAttribute("aria-pressed")).toBe("true");
    expect(chipBtn(t("session-files-htmlpreview.network"))!.getAttribute("aria-pressed")).toBe("true");
    expect(frame()!.getAttribute("sandbox")).toContain("allow-scripts");

    // Watch DOM mutations so an untrusted iframe NEVER mounts with allow-scripts even for a single render.
    const observedSandboxes: string[] = [];
    const observer = new MutationObserver((records) => {
      for (const r of records) {
        for (const n of r.addedNodes) {
          if (n instanceof HTMLIFrameElement) {
            observedSandboxes.push(n.getAttribute("sandbox") ?? "");
          }
        }
      }
    });
    observer.observe(host, { childList: true, subtree: true });

    act(() =>
      root.render(<HtmlPreview html={untrustedHtml} title="untrusted.html" mid="m1" path="/tmp/untrusted.html" />),
    );
    await flush();
    observer.disconnect();

    expect(chipBtn(t("session-files-htmlpreview.scripts"))!.getAttribute("aria-pressed")).toBe("false");
    expect(chipBtn(t("session-files-htmlpreview.network"))!.getAttribute("aria-pressed")).toBe("false");
    expect(observedSandboxes.every((sb) => !sb.includes("allow-scripts"))).toBe(true);
    expect(frame()!.getAttribute("sandbox")).not.toContain("allow-scripts");
    expect(frame()!.getAttribute("srcdoc")).toContain("Untrusted");
    expect(frame()!.getAttribute("srcdoc")).not.toContain("Trusted");
  });

  it("blocks duplicate synchronous publish drafts and suppresses stale navigation/toasts across target switch, owner switch, and unmount", async () => {
    const htmlA = "<html><body>File A</body></html>";
    const htmlB = "<html><body>File B</body></html>";

    act(() => root.render(<HtmlPreview html={htmlA} title="a.html" mid="m1" path="/w/a.html" />));
    await flush();

    // Rapid double-click on Publish -> only ONE createArtifactDraftJSON request.
    const pubBtn = chipBtn(t("session-files-htmlpreview.publish"))!;
    act(() => {
      pubBtn.click();
      pubBtn.click();
    });
    await flush();
    expect(harness.publishes).toHaveLength(1);
    const pubA = harness.publishes.shift()!;

    // Switch to File B while pubA is in flight -> pubA resolving must NOT hijack navigation!
    act(() => root.render(<HtmlPreview html={htmlB} title="b.html" mid="m1" path="/w/b.html" />));
    await flush();
    pubA.resolve({ draft: { draft_id: "draft-a-stale" } });
    await flush();
    expect(harness.navigations).toHaveLength(0);

    // Start publish on File B, then unmount -> late rejection must NOT toast and late success must NOT navigate.
    act(() => chipBtn(t("session-files-htmlpreview.publish"))!.click());
    await flush();
    expect(harness.publishes).toHaveLength(1);
    const pubB = harness.publishes.shift()!;
    act(() => root.unmount());
    pubB.reject(new Error("publish failed after unmount"));
    await flush();
    expect(harness.toasts).toHaveLength(0);
    expect(harness.navigations).toHaveLength(0);

    // Remount, start publish, switch owner -> late success must NOT navigate.
    root = createRoot(host);
    act(() => root.render(<HtmlPreview html={htmlB} title="b.html" mid="m1" path="/w/b.html" />));
    await flush();
    act(() => chipBtn(t("session-files-htmlpreview.publish"))!.click());
    await flush();
    const pubOwnerA = harness.publishes.shift()!;
    await act(async () => setOwner("owner-b"));
    await flush();
    pubOwnerA.resolve({ draft: { draft_id: "draft-owner-a" } });
    await flush();
    expect(harness.navigations).toHaveLength(0);
  });

  it("satisfies sandbox reset and single-flight publish invariants across bounded interleavings (16 seeds)", async () => {
    const files = [
      { mid: "m1", path: "/w/one.html", title: "one.html", html: "<html><body>One<script>1</script></body></html>" },
      { mid: "m1", path: "/w/two.html", title: "two.html", html: "<html><body>Two<script>2</script></body></html>" },
      { mid: "m2", path: "/w/one.html", title: "one.html", html: "<html><body>M2One<script>3</script></body></html>" },
    ];
    const hits = {
      dupPublishBlocked: 0,
      liveNavigated: 0,
      stalePublishDropped: 0,
      policyResetOnSwitch: 0,
      ownerSwitch: 0,
      unmountDrop: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 9109);
      harness.currentOwner = "owner-a";
      harness.publishes.length = 0;
      harness.navigations.length = 0;
      harness.toasts.length = 0;

      let activeIdx = 0;
      let mounted = true;
      let scopeGen = 0;
      const pubGen = new WeakMap<DeferredPublish, number>();
      const tag = () => {
        for (const p of harness.publishes) if (!pubGen.has(p)) pubGen.set(p, scopeGen);
      };

      const renderCur = () => {
        const f = files[activeIdx]!;
        act(() => root.render(<HtmlPreview html={f.html} title={f.title} mid={f.mid} path={f.path} />));
      };

      renderCur();
      await flush();

      for (let step = 0; step < 34; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (harness.publishes.length > 0 && rng.bool(0.75)) {
            const [p] = harness.publishes.splice(rng.int(harness.publishes.length), 1);
            const navBefore = harness.navigations.length;
            const toastBefore = harness.toasts.length;
            if (rng.bool(0.4)) p!.reject(new Error("boom"));
            else p!.resolve({ draft: { draft_id: `u-${step}` } });
            await flush();
            expect(harness.navigations.length).toBe(navBefore);
            expect(harness.toasts.length).toBe(toastBefore);
            hits.unmountDrop += 1;
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            scopeGen += 1;
            renderCur();
            await flush();
          }
          continue;
        }

        if (roll < 18) {
          const hadElevated =
            chipBtn(t("session-files-htmlpreview.scripts"))?.getAttribute("aria-pressed") === "true" ||
            chipBtn(t("session-files-htmlpreview.network"))?.getAttribute("aria-pressed") === "true";
          const others = [0, 1, 2].filter((i) => i !== activeIdx);
          activeIdx = rng.pick(others);
          scopeGen += 1;
          renderCur();
          await flush();
          expect(chipBtn(t("session-files-htmlpreview.scripts"))!.getAttribute("aria-pressed")).toBe("false");
          expect(chipBtn(t("session-files-htmlpreview.network"))!.getAttribute("aria-pressed")).toBe("false");
          if (hadElevated) hits.policyResetOnSwitch += 1;
        } else if (roll < 26) {
          const nextOwner = harness.currentOwner === "owner-a" ? "owner-b" : "owner-a";
          scopeGen += 1;
          hits.ownerSwitch += 1;
          await act(async () => setOwner(nextOwner));
          await flush();
          expect(chipBtn(t("session-files-htmlpreview.scripts"))!.getAttribute("aria-pressed")).toBe("false");
          expect(chipBtn(t("session-files-htmlpreview.network"))!.getAttribute("aria-pressed")).toBe("false");
        } else if (roll < 34 || (roll < 42 && harness.publishes.length > 0)) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
          scopeGen += 1;
        } else if (roll < 52) {
          const btn = rng.bool(0.5)
            ? chipBtn(t("session-files-htmlpreview.scripts"))
            : chipBtn(t("session-files-htmlpreview.network"));
          if (btn) {
            act(() => btn.click());
            await flush();
          }
        } else if (roll < 74) {
          const pubBtn = chipBtn(t("session-files-htmlpreview.publish"));
          if (pubBtn && !pubBtn.disabled) {
            const before = harness.publishes.length;
            act(() => {
              pubBtn.click();
              pubBtn.click();
            });
            await flush();
            const added = harness.publishes.length - before;
            expect(added).toBeLessThanOrEqual(1);
            if (added === 1) hits.dupPublishBlocked += 1;
            tag();
          }
        } else if (harness.publishes.length > 0) {
          const [p] = harness.publishes.splice(rng.int(harness.publishes.length), 1);
          const g = pubGen.get(p!) ?? -1;
          const isCur = g === scopeGen && p!.ownerAtStart === harness.currentOwner;
          const navBefore = harness.navigations.length;
          const toastBefore = harness.toasts.length;
          const fail = rng.bool(0.3);

          if (fail) p!.reject(new Error("publish failed"));
          else p!.resolve({ draft: { draft_id: `d-${seed}-${step}` } });
          await flush();

          if (isCur) {
            if (fail) {
              expect(harness.toasts.length).toBe(toastBefore + 1);
              expect(harness.navigations.length).toBe(navBefore);
            } else {
              expect(harness.navigations.length).toBe(navBefore + 1);
              hits.liveNavigated += 1;
            }
          } else {
            expect(harness.navigations.length).toBe(navBefore);
            expect(harness.toasts.length).toBe(toastBefore);
            hits.stalePublishDropped += 1;
          }
        }
      }

      if (mounted) {
        act(() => root.unmount());
        host.remove();
      }
      host = document.createElement("div");
      document.body.append(host);
      root = createRoot(host);
    }

    expect(hits.dupPublishBlocked).toBeGreaterThanOrEqual(8);
    expect(hits.liveNavigated).toBeGreaterThanOrEqual(4);
    expect(hits.stalePublishDropped).toBeGreaterThanOrEqual(3);
    expect(hits.policyResetOnSwitch).toBeGreaterThanOrEqual(4);
    expect(hits.ownerSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.unmountDrop).toBeGreaterThanOrEqual(2);
  });
});
