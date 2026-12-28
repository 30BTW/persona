// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import { MANAGER_HEADER, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { reset as resetStore } from "../../lib/store";
import { createPrng } from "../../test/mbt-engine";

interface PendingPut {
  id: number;
  manager: string;
  owner: string;
  body: Record<string, unknown>;
  settled: boolean;
  resolve: (body: Record<string, unknown>) => void;
  reject: (err: Error) => void;
}

const mocks = vi.hoisted(() => ({
  puts: [] as PendingPut[],
  toasts: [] as Array<{ message: string; tone?: string }>,
  profiles: {} as Record<string, Record<string, unknown>>,
}));

vi.mock("../../ui/atoms", async (orig) => {
  const actual = await orig<typeof import("../../ui/atoms")>();
  return {
    ...actual,
    toast: vi.fn((message: string, tone?: string) => {
      mocks.toasts.push({ message, tone });
    }),
  };
});

vi.mock("../settings/SafetyApprovalsSettings", () => ({
  SafetyApprovalsSettings: () => <div data-testid="mock-safety" />,
}));
vi.mock("../settings/LocalApprovalSettings", () => ({
  LocalApprovalSettings: () => <div data-testid="mock-local-approval" />,
}));
vi.mock("../settings/OutboundMessages", () => ({
  OutboundMessages: () => <div data-testid="mock-outbound" />,
}));
vi.mock("../settings/StandingAuthorizations", () => ({
  StandingAuthorizations: () => <div data-testid="mock-standing" />,
}));

vi.mock("../../lib/api", async (orig) => {
  const actual = await orig<typeof import("../../lib/api")>();
  return {
    ...actual,
    api: vi.fn((path: string, init?: { method?: string; json?: unknown; headers?: Record<string, string> }) => {
      const headers = new Headers(init?.headers);
      const manager = headers.get(MANAGER_HEADER) || "assistant-a";
      const method = init?.method ?? "GET";
      if (path === "/assistant" && method === "GET") {
        return Promise.resolve(mocks.profiles[manager] ?? {
          manager,
          readonly_mode: "sandbox",
          approval_mirror_main: false,
          approval_inline_preview: true,
          approval_inline_preview_max_chars: 1200,
          rule_suggestions_enabled: false,
          owner_reply_approval: false,
          persistent_owner_action_cards: false,
          owner_reply_approval_phrases: ["approve"],
        });
      }
      if (path === "/assistant" && method === "PUT") {
        return new Promise<Record<string, unknown>>((resolve, reject) => {
          const entry: PendingPut = {
            id: mocks.puts.length + 1,
            manager,
            owner: actual.credentialOwner(),
            body: (init?.json ?? {}) as Record<string, unknown>,
            settled: false,
            resolve: (v) => {
              entry.settled = true;
              resolve(v);
            },
            reject: (e) => {
              entry.settled = true;
              reject(e);
            },
          };
          mocks.puts.push(entry);
        });
      }
      return Promise.resolve({});
    }),
  };
});

import { PermissionsPage } from "./PermissionsPage";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

describe("PermissionsPage mutation and lifecycle fencing", () => {
  let host: HTMLDivElement;
  let root: Root;

  const flush = async () => {
    for (let i = 0; i < 8; i++) {
      await act(async () => {
        await Promise.resolve();
      });
    }
  };

  beforeEach(async () => {
    await initI18n("en");
    mocks.puts.length = 0;
    mocks.toasts.length = 0;
    mocks.profiles = {};
    resetStore();
    resetManagerChoice();
    setRosterDefault("assistant-a");
    await act(async () => setToken("perm-init"));
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    act(() => root.unmount());
    host.remove();
    document.body.innerHTML = "";
    resetStore();
    resetManagerChoice();
    await initI18n("zh-Hans");
  });

  it("blocks same-tick duplicate PUTs across switches, max-chars Enter+blur, and owner approval controls", async () => {
    await act(async () => setToken("perm-dup-a"));
    await act(async () => root.render(<PermissionsPage manager="assistant-a" />));
    await flush();

    // 1. Same-tick double-click on approval_mirror_main switch -> only 1 PUT.
    const mirrorBtn = host.querySelector<HTMLButtonElement>(
      `button[role="switch"][aria-label="${t("settings-assistantsettings.approval_mirror_main")}"]`,
    )!;
    expect(mirrorBtn).not.toBeNull();
    await act(async () => {
      mirrorBtn.click();
      mirrorBtn.click();
    });
    expect(mocks.puts.filter((p) => "approval_mirror_main" in p.body)).toHaveLength(1);

    // 2. Same-tick Enter + blur on approval_inline_preview_max_chars -> only 1 PUT.
    const maxCharsInput = host.querySelector<HTMLInputElement>(
      `input[aria-label="${t("settings-assistantsettings.approval_inline_preview_max_chars")}"]`,
    )!;
    expect(maxCharsInput).not.toBeNull();
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(maxCharsInput, "2400");
      maxCharsInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => {
      maxCharsInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
      maxCharsInput.dispatchEvent(new FocusEvent("blur", { bubbles: true }));
      maxCharsInput.dispatchEvent(new FocusEvent("focusout", { bubbles: true }));
    });
    expect(mocks.puts.filter((p) => "approval_inline_preview_max_chars" in p.body)).toHaveLength(1);

    // 3. Same-tick toggle of both owner_reply_approval and persistent_owner_action_cards -> only 1 PUT.
    // Expand collapsible owner-reply-approval group first.
    const ownerGroup = host.querySelector<HTMLElement>('[data-settings-group="owner-reply-approval"]')!;
    const groupToggle = ownerGroup.querySelector<HTMLButtonElement>("button[aria-expanded]");
    if (groupToggle && groupToggle.getAttribute("aria-expanded") === "false") {
      await act(async () => groupToggle.click());
      await flush();
    }
    const ownerSwitch = host.querySelector<HTMLButtonElement>(
      `button[role="switch"][aria-label="${t("settings-assistantsettings.owner_approval_switch")}"]`,
    )!;
    const persistentSwitch = host.querySelector<HTMLButtonElement>(
      `button[role="switch"][aria-label="${t("settings-assistantsettings.owner_approval_persistent")}"]`,
    )!;
    expect(ownerSwitch).not.toBeNull();
    expect(persistentSwitch).not.toBeNull();
    await act(async () => {
      ownerSwitch.click();
      persistentSwitch.click();
    });
    expect(
      mocks.puts.filter((p) => "owner_reply_approval" in p.body || "persistent_owner_action_cards" in p.body),
    ).toHaveLength(1);
  });

  it("suppresses stale error toasts and global group reveals after manager or credential switches", async () => {
    await act(async () => setToken("perm-owner-a"));
    await act(async () => root.render(<PermissionsPage manager="assistant-a" />));
    await flush();

    // Open owner-reply-approval on assistant-a and trigger a PUT.
    const groupA = host.querySelector<HTMLElement>('[data-settings-group="owner-reply-approval"]')!;
    const toggleA = groupA.querySelector<HTMLButtonElement>("button[aria-expanded]");
    if (toggleA && toggleA.getAttribute("aria-expanded") === "false") {
      await act(async () => toggleA.click());
      await flush();
    }
    const ownerSwitchA = host.querySelector<HTMLButtonElement>(
      `button[role="switch"][aria-label="${t("settings-assistantsettings.owner_approval_switch")}"]`,
    )!;
    await act(async () => ownerSwitchA.click());
    expect(mocks.puts).toHaveLength(1);
    const stalePut = mocks.puts[0]!;

    // Switch to assistant-b (its owner-reply-approval group starts collapsed).
    await act(async () => root.render(<PermissionsPage manager="assistant-b" />));
    await flush();
    const groupB = host.querySelector<HTMLElement>('[data-settings-group="owner-reply-approval"]')!;
    const toggleB = groupB.querySelector<HTMLButtonElement>("button[aria-expanded]");
    expect(toggleB?.getAttribute("aria-expanded")).toBe("false");

    // Reject assistant-a's in-flight PUT: MUST NOT emit error toast or expand assistant-b's group!
    await act(async () => stalePut.reject(new Error("stale-manager-a-failure")));
    await flush();
    expect(mocks.toasts).toHaveLength(0);
    expect(groupB.querySelector<HTMLButtonElement>("button[aria-expanded]")?.getAttribute("aria-expanded")).toBe("false");
  });

  it("fences concurrent switches and stale rejections under bounded seeded MBT interleavings", async () => {
    const managers = ["assistant-a", "assistant-b"] as const;
    const tokens = ["mbt-perm-1", "mbt-perm-2"] as const;
    const seeds = [23, 53, 107, 257];
    let managerSwitches = 0;
    let ownerSwitches = 0;
    let duplicateClicksBlocked = 0;
    let staleRejectsSuppressed = 0;
    let activeResolves = 0;

    for (const seed of seeds) {
      const rng = createPrng(seed);
      mocks.puts.length = 0;
      mocks.toasts.length = 0;

      let activeManager: string = managers[0];
      let activeToken: string = tokens[0];
      await act(async () => setToken(activeToken));
      await act(async () => root.render(<PermissionsPage manager={activeManager} />));
      await flush();

      for (let step = 0; step < 75; step++) {
        const openPuts = mocks.puts.filter((p) => !p.settled);
        const choice = rng.int(5);
        if (choice === 0) {
          const next = rng.pick(managers);
          if (next !== activeManager) managerSwitches++;
          activeManager = next;
          await act(async () => root.render(<PermissionsPage manager={activeManager} />));
          await flush();
        } else if (choice === 1) {
          const next = rng.pick(tokens);
          if (next !== activeToken) ownerSwitches++;
          activeToken = next;
          await act(async () => setToken(activeToken));
          await flush();
        } else if (choice === 2) {
          const mirrorBtn = host.querySelector<HTMLButtonElement>(
            `button[role="switch"][aria-label="${t("settings-assistantsettings.approval_mirror_main")}"]`,
          );
          if (mirrorBtn && !mirrorBtn.disabled) {
            const before = mocks.puts.length;
            await act(async () => {
              mirrorBtn.click();
              if (rng.bool(0.6)) mirrorBtn.click();
            });
            const delta = mocks.puts.length - before;
            expect(delta).toBeLessThanOrEqual(1);
            if (delta === 1) duplicateClicksBlocked++;
          }
        } else if (openPuts.length > 0) {
          const put = rng.pick(openPuts);
          const curOwner = credentialOwner();
          const isStale = put.manager !== activeManager || put.owner !== curOwner;
          const toastsBefore = mocks.toasts.length;
          if (rng.bool(0.5)) {
            await act(async () => put.resolve({ manager: put.manager, ...put.body }));
            await flush();
            if (!isStale) activeResolves++;
          } else {
            await act(async () => put.reject(new Error(`err-${put.id}`)));
            await flush();
            if (isStale) {
              staleRejectsSuppressed++;
              expect(mocks.toasts.length).toBe(toastsBefore);
            }
          }
        }
      }
    }

    expect(managerSwitches).toBeGreaterThan(10);
    expect(ownerSwitches).toBeGreaterThan(10);
    expect(duplicateClicksBlocked).toBeGreaterThan(5);
    expect(staleRejectsSuppressed).toBeGreaterThan(5);
    expect(activeResolves).toBeGreaterThan(5);
  });
});
