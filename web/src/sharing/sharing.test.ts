// @vitest-environment jsdom
import { act, createElement } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../i18n";
import { setToken } from "../lib/api";
import type { Session } from "../lib/types";
import { loadMarkdown } from "../ui/MarkdownOnDemand";
import { SharesClient } from "./client";
import { SharingModel } from "./model";
import SharingDialog, { displayTime, formatTimeRange, isoTime, localTime, PlainMessage, selectedCount, sharingError } from "./SharingDialog";
import type { Catalog, ShareMetadata } from "./types";
const response = (data: unknown, status = 200) => new Response(JSON.stringify(data), { status, headers: { "Content-Type": "application/json" } });
const now = () => new Date(Date.now() + 600000).toISOString();
const catalog: Catalog = { can_share: true, reason: null, can_include_future: true, snapshot_id: "snapshot-1", snapshot_version: "version-1", expires_at: now(), complete: true, total_messages: 101, omitted_messages: 1, omissions: ["unsupported_content"], omission_counts: { unsupported_content: 1 }, requires_insecure_transport_ack: false, transport_warning: null, messages: [{ message_id: "catalog-1", role: "user", text: "Synthetic first input", selectable: true }], next_cursor: "catalog-next" };
const share = (patch: Partial<ShareMetadata> = {}): ShareMetadata => ({ share_id: "share-1", revision: 1, content_version: 1, selection: { mode: "all", count: 101 }, include_future: false, show_tools: false, created_at: new Date().toISOString(), updated_at: new Date().toISOString(), expires_at: now(), status: "active", publication_status: "frozen", pause_reason: null, ...patch });
function setup(fetch: typeof globalThis.fetch) { vi.stubGlobal("fetch", fetch); const client = new SharesClient("assistant-synthetic", "computer-synthetic", "session-synthetic", () => true); return new SharingModel(client, () => {}); }
beforeAll(() => loadMarkdown());
beforeEach(() => setToken("synthetic-credential-a"));
afterEach(() => { vi.unstubAllGlobals(); setToken(""); localStorage.removeItem("persona.share.open_at"); });
describe("sharing uses the frozen HTTP contract", () => {
  it("pins explicit authority, never retries creation, and fences credential A/B/A", async () => {
    let finish!: (res: Response) => void; let current = true;
    const fetch = vi.fn<typeof globalThis.fetch>(() => new Promise((resolve) => { finish = resolve; })); vi.stubGlobal("fetch", fetch);
    const client = new SharesClient("assistant-synthetic", "computer-synthetic", "session-synthetic", () => current);
    const list = client.list(); const init = fetch.mock.calls[0][1]!;
    expect(init).toMatchObject({ credentials: "omit", cache: "no-store", redirect: "error" });
    expect(init.headers).toMatchObject({ Authorization: "Bearer synthetic-credential-a", "X-Persona-Manager": "assistant-synthetic" });
    setToken("synthetic-credential-b"); setToken("synthetic-credential-a"); finish(response({ shares: [] })); await expect(list).rejects.toMatchObject({ code: "scope_changed" });
    current = false; await expect(client.list()).rejects.toMatchObject({ code: "scope_changed" }); expect(fetch).toHaveBeenCalledTimes(1); client.dispose();
  });
  it("uses the existing CSPRNG UUID fallback when an HTTP app has no crypto.randomUUID", async () => {
    const real = crypto; vi.stubGlobal("crypto", { getRandomValues: (a: Uint8Array) => real.getRandomValues(a) });
    const fetch = vi.fn<typeof globalThis.fetch>(async () => response({ share: share(), public_url: `https://share.example.test/share/${"A".repeat(64)}` })); vi.stubGlobal("fetch", fetch);
    const client = new SharesClient("assistant-synthetic", "computer-synthetic", "session-synthetic", () => true);
    await client.create({ snapshot_id: "snapshot-1", snapshot_version: "version-1", selection: { mode: "all" }, include_future: false, show_tools: false, expires_in_days: 3 }, { sensitive_content: true, policy_version: 1, preview_id: "preview" });
    expect(JSON.parse(String(fetch.mock.calls[0][1]?.body)).client_request_id).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/); client.dispose();
  });
  it("all means the complete server catalog; HTTPS create is enabled immediately without preview or acknowledgement", async () => {
    const calls: { path: string; body: Record<string, unknown> }[] = [];
    const fetch = vi.fn<typeof globalThis.fetch>(async (url, init) => {
      const path = String(url); const body = init?.body ? JSON.parse(String(init.body)) : {}; calls.push({ path, body });
      if (path.includes("share-catalog")) return response(catalog);
      return response({ share: share(), public_url: `https://share.example.test/share/${"A".repeat(64)}` });
    }); const model = setup(fetch);
    await model.beginCreate(); expect(model.state).toMatchObject({ days: 3, includeFuture: false, showTools: false });
    expect(model.state.catalog?.messages).toHaveLength(1);
    expect(model.canSave()).toBe(true);
    await model.save();
    expect(calls.some((c) => c.path.includes("share-preview"))).toBe(false);
    expect(calls.at(-1)?.body).toMatchObject({ machine: "computer-synthetic", session_id: "session-synthetic", selection: { mode: "all" }, expires_in_days: 3, include_future: false, show_tools: false });
    expect(calls.at(-1)?.body.acknowledgement).toBeUndefined();
    expect(model.state.stage).toBe("created"); await model.list(); expect(model.state.publicURL).toBeNull(); model.dispose();
  });
  it("pagination retains snapshot identity and policy changes clear optional preview while keeping create enabled", async () => {
    const fetch = vi.fn<typeof globalThis.fetch>(async (url) => String(url).includes("cursor=") ? response({ ...catalog, messages: [{ message_id: "catalog-older", role: "assistant", text: "Synthetic older result", selectable: true }], next_cursor: null }) : String(url).includes("share-catalog") ? response(catalog) : response({ preview_id: "preview-1", policy_version: 1, expires_at: now(), selected_count: 101, omitted_count: 0, messages: [], next_cursor: null }));
    const model = setup(fetch); await model.beginCreate(); await model.moreCatalog(); expect(model.state.catalog?.messages).toHaveLength(2);
    expect(String(fetch.mock.calls[1][0])).toContain("snapshot_id=snapshot-1");
    model.change({ selection: { mode: "from", from_message_id: "catalog-older" } });
    expect(model.canSave()).toBe(true);
    await model.preview(); expect(model.state.preview?.preview_id).toBe("preview-1");
    model.change({ days: 7 }); expect(model.state.preview).toBeNull(); expect(model.canSave()).toBe(true); model.dispose();
  });
  it("optional preview can remain partially paginated and recovers a lost creation without replay", async () => {
    let pages = 0; const expiry = now(); const fetch = vi.fn<typeof globalThis.fetch>(async (url, init) => {
      if (String(url).includes("share-catalog")) return response(catalog);
      if (String(url).includes("share-preview")) return response({ preview_id: "preview-1", policy_version: 1, expires_at: expiry, selected_count: 101, omitted_count: 0, messages: [], next_cursor: pages++ === 0 ? "preview-next" : null });
      if (init?.method === "POST") throw new TypeError("synthetic connection interruption");
      return response({ shares: [share()] });
    }); const model = setup(fetch); await model.beginCreate(); await model.preview();
    expect(model.state.preview?.next_cursor).toBe("preview-next");
    expect(model.canSave()).toBe(true);
    const saving = model.save(); void model.save(); await saving; expect(model.state.error).toBe("lost"); expect(fetch.mock.calls.filter(([, init]) => init?.method === "POST" && !String(init.body).includes("operation"))).toHaveLength(1);
    await model.list(); expect(model.state.shares).toHaveLength(1); expect(model.state.publicURL).toBeNull(); model.dispose();
  });
  it("narrows sealed selections and revokes offline without catalog or preview; revision conflicts cannot revive", async () => {
    let revision = 1;
    const fetch = vi.fn<typeof globalThis.fetch>(async (url, init) => {
      if (String(url).includes("/messages")) return response({ revision, content_version: revision, messages: [{ message_id: "editor-1", role: "user", text: "Synthetic sealed input" }], next_cursor: null });
      if (init?.method === "PATCH") { const body = JSON.parse(String(init.body)); expect(body).toEqual({ expected_revision: 1, remove_message_ids: ["editor-1"] }); revision++; return response({ share: share({ revision, content_version: revision }) }); }
      if (init?.method === "DELETE") return response({ share_id: "share-1", revision: ++revision, status: "revoked" });
      return response({ share: share(), can_widen: false, reason: "authority_unavailable" });
    }); const model = setup(fetch); await model.edit("share-1"); model.change({ removed: ["editor-1"] }); expect(model.canSave()).toBe(true); await model.save(); await model.revoke(); expect(model.policy()).toBeNull(); expect(model.state.target?.status).toBe("revoked");
    expect(fetch.mock.calls.some(([url]) => /share-catalog|share-preview/.test(String(url)))).toBe(false); model.dispose();
  });
  it("expiry extension, tools toggle, and resuming paused future sharing save without re-previewing on HTTPS", async () => {
    const patchBodies: Record<string, unknown>[] = [];
    const paused = share({ include_future: true, publication_status: "paused", pause_reason: "source_changed" });
    const fetch = vi.fn<typeof globalThis.fetch>(async (url, init) => {
      if (String(url).includes("/messages")) return response({ revision: 2, content_version: 1, messages: [], next_cursor: null });
      if (init?.method === "PATCH") {
        patchBodies.push(JSON.parse(String(init.body)));
        return response({ share: share({ revision: 2, content_version: 1, include_future: true, show_tools: true, publication_status: "live", pause_reason: null }) });
      }
      return response({ share: paused, can_widen: true, reason: null, requires_insecure_transport_ack: false, transport_warning: null });
    });
    const model = setup(fetch);
    await model.edit("share-1");
    model.change({ showTools: true, includeFuture: true, expiresAt: new Date(Date.now() + 86400000).toISOString() });
    expect(model.canSave()).toBe(true);
    await model.save();
    expect(patchBodies).toHaveLength(1);
    expect(patchBodies[0]).toMatchObject({ expected_revision: 1, expected_content_version: 1, include_future: true, show_tools: true });
    expect(patchBodies[0].acknowledgement).toBeUndefined();
    model.change({ expiresAt: new Date(Date.now() + 31 * 86400000).toISOString() }); expect(model.policy()).toBeNull(); model.dispose();
  });
  it("requires transport acknowledgement on plain HTTP without forcing a preview", async () => {
    const fetch = vi.fn<typeof globalThis.fetch>(async (url) => {
      if (String(url).includes("share-catalog")) return response({ ...catalog, requires_insecure_transport_ack: true, transport_warning: "Plain HTTP warning" });
      return response({ share: share(), public_url: `http://localhost:10306/share/${"A".repeat(64)}` });
    });
    const model = setup(fetch); await model.beginCreate();
    expect(model.requiresTransportAck()).toBe(true);
    expect(model.canSave()).toBe(false);
    model.acknowledgeTransport(true); expect(model.canSave()).toBe(true);
    model.change({ days: 7 }); expect(model.state.transportAcknowledged).toBe(false); expect(model.canSave()).toBe(false);
    model.acknowledgeTransport(true); await model.save();
    expect(JSON.parse(String(fetch.mock.calls.at(-1)?.[1]?.body)).acknowledgement).toEqual({ insecure_transport: true });
    expect(fetch.mock.calls.some(([url]) => String(url).includes("share-preview"))).toBe(false);
    expect(model.state.stage).toBe("created"); model.dispose();
  });
  it.each(["http://localhost:10306", "https://share.example.test"])("rejects an unacknowledged HTTP or same-origin capability response: %s", async (origin) => {
    const url = origin.startsWith("https") ? location.origin : origin;
    const model = setup(vi.fn<typeof globalThis.fetch>(async (path) => String(path).includes("share-catalog") ? response(catalog) : response({ share: share(), public_url: `${url}/share/${"A".repeat(64)}` })));
    await model.beginCreate(); await model.save(); expect(model.state.publicURL).toBeNull(); expect(model.state.error).toBe("lost"); model.dispose();
  });
  it("denied catalogs never permit preview/create", async () => {
    const model = setup(vi.fn<typeof globalThis.fetch>(async () => response({ can_share: false, reason: "ownership_unbound", can_include_future: false, messages: [] })));
    await model.beginCreate(); expect(model.policy()).toBeNull(); await model.preview(); expect(model.state.preview).toBeNull(); model.dispose();
  });
  it("sends exactly one selection shape: individual IDs, from a message, or all", async () => {
    const bodies: Record<string, unknown>[] = [];
    const fetch = vi.fn<typeof globalThis.fetch>(async (url, init) => {
      if (init?.body) bodies.push(JSON.parse(String(init.body)));
      if (String(url).includes("share-catalog")) return response({ ...catalog, next_cursor: null, messages: [...catalog.messages, { message_id: "catalog-2", role: "assistant", text: "Synthetic answer", selectable: true }] });
      return response({ preview_id: "preview-i", policy_version: 1, expires_at: now(), selected_count: 1, omitted_count: 0, messages: [], next_cursor: null });
    }); const model = setup(fetch); await model.beginCreate();
    model.change({ selection: { mode: "individual", message_ids: [] } }); expect(model.policy()).toBeNull();
    model.change({ selection: { mode: "individual", message_ids: ["catalog-2"] } }); await model.preview();
    expect(bodies.at(-1)).toEqual({ operation: "create", snapshot_id: "snapshot-1", snapshot_version: "version-1", selection: { mode: "individual", message_ids: ["catalog-2"] }, include_future: false, show_tools: false, expires_in_days: 3 });
    model.change({ selection: { mode: "from", from_message_id: "" } }); expect(model.policy()).toBeNull(); model.dispose();
    const c = { total_messages: 101, messages: [{ message_id: "a" }, { message_id: "b" }] };
    expect([selectedCount(c, { mode: "all" }), selectedCount(c, { mode: "from", from_message_id: "b" }), selectedCount(c, { mode: "individual", message_ids: ["a", "b"] }), selectedCount(c, { mode: "from", from_message_id: "" })]).toEqual([101, 100, 2, null]);
  });
  it("discards a late catalog after the dialog's scope changes", async () => {
    let finish!: (res: Response) => void; let current = true;
    vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(() => new Promise((resolve) => { finish = resolve; })));
    const model = new SharingModel(new SharesClient("assistant-synthetic", "computer-synthetic", "session-synthetic", () => current), () => {});
    const opening = model.beginCreate(); current = false; finish(response(catalog)); await opening;
    expect(model.state.catalog).toBeNull(); expect(model.state.error).toBe("scope_changed"); model.dispose();
  });

  it("renders edit expiry safely on malformed created_at/expires_at and rejects out-of-range or rollover datetime-local values", async () => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    // Direct helper coverage for year boundaries (incl. 9999 crossing into 10000 in UTC+ zones) and calendar rollover.
    expect(displayTime("not-a-date")).toBe("—");
    expect(isoTime("2026-02-30T10:00")).toBe("");
    expect(isoTime("275761-01-01T00:00")).toBe("");
    expect(isoTime("2026-12-05T10:30")).toBe(new Date("2026-12-05T10:30").toISOString());
    expect(localTime("+010000-01-02T00:00:00.000Z")).toBe("");
    expect(localTime("-000001-01-01T00:00:00.000Z")).toBe("");

    const validFuture = new Date(Date.now() + 86400000).toISOString();
    const badShare = share({ share_id: "share-bad", created_at: "not-a-date", expires_at: "also-bad" });
    const goodShare = share({ share_id: "share-good", expires_at: validFuture });
    vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(async (url) => {
      const s = String(url);
      if (s.includes("/messages")) return response({ revision: 1, content_version: 1, messages: [], next_cursor: null });
      if (s.includes("share-bad")) return response({ share: badShare, can_widen: true, reason: null });
      if (s.includes("share-good")) return response({ share: goodShare, can_widen: true, reason: null });
      return response({ shares: [badShare, goodShare] });
    }));
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const sess = { machine_id: "computer-synthetic", session_id: "session-synthetic", manager: "assistant-synthetic" } as Session;
    try {
      await act(async () => root.render(createElement(SharingDialog, { session: sess, onClose: () => {} })));
      for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
      expect(document.body.textContent).not.toContain("Invalid Date");
      const editBtns = [...document.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.textContent?.trim() === "Edit" || b.textContent?.trim() === "编辑");
      expect(editBtns.length).toBe(2);

      // 1. Malformed created_at & expires_at: renders without crash and omits max.
      await act(async () => editBtns[0].click());
      for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
      let input = document.querySelector<HTMLInputElement>('input[type="datetime-local"]')!;
      expect(input).toBeTruthy();
      expect(input.value).toBe("");
      expect(input.getAttribute("max")).toBeNull();
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "275761-01-01T00:00");
      await act(async () => { input.dispatchEvent(new Event("input", { bubbles: true })); input.dispatchEvent(new Event("change", { bubbles: true })); });
      expect(input.value).toBe("");

      // 2. Valid share edited to out-of-range year or calendar rollover (Feb 30) safely clears to "" instead of crashing or rolling over.
      const backBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === "Back" || b.textContent?.trim() === "返回")!;
      await act(async () => backBtn.click());
      for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
      const editBtns2 = [...document.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.textContent?.trim() === "Edit" || b.textContent?.trim() === "编辑");
      await act(async () => editBtns2[1].click());
      for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
      input = document.querySelector<HTMLInputElement>('input[type="datetime-local"]')!;
      expect(input.value).toBe(localTime(validFuture));
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "2026-02-30T10:00");
      await act(async () => { input.dispatchEvent(new Event("input", { bubbles: true })); input.dispatchEvent(new Event("change", { bubbles: true })); });
      expect(input.value).toBe("");
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "275761-01-01T00:00");
      await act(async () => { input.dispatchEvent(new Event("input", { bubbles: true })); input.dispatchEvent(new Event("change", { bubbles: true })); });
      expect(input.value).toBe("");
    } finally {
      await act(async () => root.unmount());
      host.remove();
    }
  });

  it.each([
    {
      lang: "zh-Hans",
      newBtn: "新建链接",
      unboundCause: /登记之前|助手|Agent/,
      unboundNext: /认领会话/,
      enrollNext: /设备/,
    },
    {
      lang: "en",
      newBtn: "New link",
      unboundCause: /before your device was enrolled|assistant or Agent/,
      unboundNext: /Claim sessions/,
      enrollNext: /Devices/,
    },
    {
      lang: "ja",
      newBtn: "新しいリンク",
      unboundCause: /登録する前|アシスタント|Agent/,
      unboundNext: /セッションを帰属/,
      enrollNext: /デバイス/,
    },
  ])("shows plain-language ownership_unbound and owner_enrollment_required guidance in $lang", async ({ lang, newBtn, unboundCause, unboundNext, enrollNext }) => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    await initI18n(lang);
    try {
      // Direct sharingError() text also explains both causes and next steps.
      expect(sharingError("ownership_unbound")).toMatch(unboundCause);
      expect(sharingError("ownership_unbound")).toMatch(unboundNext);
      expect(sharingError("owner_enrollment_required")).toMatch(enrollNext);

      const sess = { machine_id: "computer-synthetic", session_id: "session-synthetic", manager: "assistant-synthetic" } as Session;

      // 1. ownership_unbound from share-catalog renders structured guidance without extra fetches.
      const unboundFetch = vi.fn<typeof globalThis.fetch>(async (url) => {
        if (String(url).includes("share-catalog")) {
          return response({ can_share: false, reason: "ownership_unbound", can_include_future: false, messages: [] });
        }
        return response({ shares: [] });
      });
      vi.stubGlobal("fetch", unboundFetch);
      const host1 = document.createElement("div");
      document.body.append(host1);
      const root1 = createRoot(host1);
      try {
        await act(async () => root1.render(createElement(SharingDialog, { session: sess, onClose: () => {} })));
        for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
        const btn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === newBtn)!;
        expect(btn).toBeTruthy();
        await act(async () => btn.click());
        for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
        const box = document.querySelector('[data-sharing-guidance="ownership_unbound"]');
        expect(box).toBeTruthy();
        expect(box?.textContent).toMatch(unboundCause);
        expect(box?.textContent).toMatch(unboundNext);
        expect(unboundFetch).toHaveBeenCalledTimes(2);
      } finally {
        await act(async () => root1.unmount());
        host1.remove();
      }

      // 2. owner_enrollment_required from /api/v1/agent-shares renders structured guidance inside alert.
      const enrollFetch = vi.fn<typeof globalThis.fetch>(async () => response({ code: "owner_enrollment_required", error: "Device not enrolled" }, 403));
      vi.stubGlobal("fetch", enrollFetch);
      const host2 = document.createElement("div");
      document.body.append(host2);
      const root2 = createRoot(host2);
      try {
        await act(async () => root2.render(createElement(SharingDialog, { session: sess, onClose: () => {} })));
        for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
        const alertBox = document.querySelector('[role="alert"] [data-sharing-guidance="owner_enrollment_required"]');
        expect(alertBox).toBeTruthy();
        expect(alertBox?.textContent).toMatch(enrollNext);
        expect(enrollFetch).toHaveBeenCalledTimes(1);
      } finally {
        await act(async () => root2.unmount());
        host2.remove();
      }
    } finally {
      await initI18n("zh-Hans");
    }
  });

  it.each([
    {
      lang: "zh-Hans",
      newBtn: "新建链接",
      unsupported: "这类会话不支持分享",
      outdated: "这台电脑上的 Persona 需要更新",
      offline: "电脑当前不可用",
      mesh: "通过其他 hub 连接的电脑暂不支持分享",
    },
    {
      lang: "en",
      newBtn: "New link",
      unsupported: "This kind of conversation can't be shared",
      outdated: "Persona on this computer needs an update",
      offline: "This computer is currently unavailable",
      mesh: "connected through another hub",
    },
    {
      lang: "ja",
      newBtn: "新しいリンク",
      unsupported: "この種類の会話は共有できません",
      outdated: "このコンピューターの Persona の更新が必要です",
      offline: "コンピューターは現在利用できません",
      mesh: "別のハブ経由で接続されたコンピューター",
    },
  ])("maps unshareable, outdated node, offline computer, and mesh-carried computer failures in $lang", async ({ lang, newBtn, unsupported, outdated, offline, mesh }) => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    await initI18n(lang);
    try {
      expect(sharingError("source_unsupported")).toContain(unsupported);
      expect(sharingError("source_incomplete")).toContain(unsupported);
      expect(sharingError("node_outdated")).toContain(outdated);
      expect(sharingError("machine_offline")).toContain(offline);
      expect(sharingError("mesh_machine_unsupported")).toContain(mesh);

      const sess = { machine_id: "computer-synthetic", session_id: "session-synthetic", manager: "assistant-synthetic" } as Session;
      for (const [reason, expected] of [
        ["source_unsupported", unsupported],
        ["source_incomplete", unsupported],
        ["node_outdated", outdated],
        ["machine_offline", offline],
        ["mesh_machine_unsupported", mesh],
      ] as const) {
        vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(async (url) => {
          if (String(url).includes("share-catalog")) {
            return response({ can_share: false, reason, can_include_future: false, messages: [] });
          }
          return response({ shares: [] });
        }));
        const host = document.createElement("div");
        document.body.append(host);
        const root = createRoot(host);
        try {
          await act(async () => root.render(createElement(SharingDialog, { session: sess, onClose: () => {} })));
          for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
          const btn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === newBtn)!;
          await act(async () => btn.click());
          for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
          expect(document.body.textContent).toContain(expected);
        } finally {
          await act(async () => root.unmount());
          host.remove();
        }
      }
    } finally {
      await initI18n("zh-Hans");
    }
  });

  it("supports one-click multi-member candidate claim with no preview or checkbox and handles errors", async () => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    await initI18n("en");
    const sess = { machine_id: "computer-synthetic", session_id: "session-delegated", manager: "assistant-synthetic" } as Session;
    let claimed = false;
    let postError: string | null = null;
    const calls: { method: string; url: string; body?: unknown }[] = [];

    const mockFetch = vi.fn<typeof globalThis.fetch>(async (input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
      calls.push({ method, url, body });
      if (url.includes("/share-catalog")) {
        if (!claimed) {
          return response({ can_share: false, reason: "ownership_unbound", can_claim: true, claim_kind: "candidate", can_include_future: false, messages: [] });
        }
        return response({
          can_share: true, reason: null, can_include_future: true,
          snapshot_id: "snap-claimed", snapshot_version: "sv-1", expires_at: now(), complete: true,
          total_messages: 2, omitted_messages: 0, omissions: [], omission_counts: {},
          requires_insecure_transport_ack: false, transport_warning: null,
          messages: [
            { message_id: "m1", role: "user", text: "Fix login bug", selectable: true },
            { message_id: "m2", role: "assistant", text: "Patched login handler.", selectable: true },
          ],
          next_cursor: null,
        });
      }
      if (url.includes("/ownership-claim") && method === "POST") {
        if (postError) {
          return response({ code: postError }, 409);
        }
        claimed = true;
        return response({ owner_subject: "sub-a", owner_revision: 1, incarnation: "inc-1", audit_id: "aud-1" });
      }
      return response({ shares: [] });
    });
    vi.stubGlobal("fetch", mockFetch);

    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const flush = async () => { for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); }); };
    const findBtn = (labelText: string) => [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === labelText);

    try {
      await act(async () => root.render(createElement(SharingDialog, { session: sess, onClose: () => {} })));
      await flush();

      await act(async () => findBtn("New link")!.click());
      await flush();

      const claimPanel = document.querySelector("[data-sharing-claim]");
      expect(claimPanel).toBeTruthy();
      expect(claimPanel!.querySelectorAll('input[type="checkbox"]').length).toBe(0);
      expect(findBtn("Create link")).toBeUndefined();

      // Conflict recovery shows localized alert.
      postError = "source_changed";
      const claimBtn = findBtn("Claim conversation")!;
      expect(claimBtn).toBeTruthy();
      expect(claimBtn.disabled).toBe(false);
      await act(async () => claimBtn.click());
      await flush();
      expect(document.querySelector('[role="alert"]')?.textContent).toMatch(/changed/i);

      // One click succeeds without any GET /ownership-claim preview step.
      postError = null;
      await act(async () => findBtn("Claim conversation")!.click());
      await flush();

      expect(calls.some((c) => c.method === "GET" && c.url.includes("/ownership-claim"))).toBe(false);
      const postCall = calls.find((c) => c.method === "POST" && c.url.includes("/ownership-claim"));
      expect(postCall?.body).toEqual({ confirmed: true });
      expect(document.querySelector("[data-sharing-claim]")).toBeNull();
      expect(document.querySelector("[data-sharing-selected]")?.textContent).toContain("2");
      // Create link is immediately enabled with zero checkboxes on HTTPS.
      expect(findBtn("Create link")?.disabled).toBe(false);
      expect(document.querySelectorAll('input[type="checkbox"]').length).toBe(0);
    } finally {
      await act(async () => root.unmount());
      host.remove();
      await initI18n("zh-Hans");
    }
  });

  it("shows no extra confirmation on HTTPS, keeps HTTP-only transport warning, and saves updates directly", async () => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    await initI18n("en");
    const sess = { machine_id: "computer-synthetic", session_id: "session-synthetic", manager: "assistant-synthetic" } as Session;
    const findBtn = (labelText: string) => [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === labelText);
    const flush = async () => { for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); }); };

    // 1. HTTPS: Create link enabled right away, zero checkboxes, omission counts visible before creating, edit saves directly without confirmation dialog.
    let patched = false;
    vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(async (url, init) => {
      const s = String(url);
      if (s.includes("share-catalog")) {
        return response({
          ...catalog,
          omitted_messages: 3,
          omissions: ["unfinished_turn", "unsupported_content"],
          omission_counts: { unfinished_turn: 1, unsupported_content: 2 },
          requires_insecure_transport_ack: false,
          transport_warning: null,
        });
      }
      if (s.includes("/messages")) return response({ revision: 1, content_version: 1, messages: [], next_cursor: null });
      if (init?.method === "PATCH") {
        patched = true;
        return response({ share: share({ revision: 2, show_tools: true }) });
      }
      if (s.includes("/agent-shares/share-1")) return response({ share: share(), can_widen: true, reason: null, requires_insecure_transport_ack: false, transport_warning: null });
      return response({ shares: [share()] });
    }));

    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    try {
      await act(async () => root.render(createElement(SharingDialog, { session: sess, onClose: () => {} })));
      await flush();
      await act(async () => findBtn("New link")!.click());
      await flush();

      expect(document.querySelector("[data-sharing-http-warning]")).toBeNull();
      expect(document.querySelectorAll('input[type="checkbox"]').length).toBe(0);
      expect(document.querySelector("[data-sharing-omissions]")?.textContent).toContain("(2)");
      expect(findBtn("Create link")?.disabled).toBe(false);
      expect(findBtn("Preview")?.disabled).toBe(false);

      // Edit link and save directly without any confirmation dialog.
      await act(async () => findBtn("Back")!.click());
      await flush();
      await act(async () => findBtn("Edit")!.click());
      await flush();
      const switches = [...document.querySelectorAll<HTMLButtonElement>('[role="switch"]')];
      await act(async () => switches[1].click()); // toggle show_tools
      await flush();
      expect(findBtn("Save changes")?.disabled).toBe(false);
      await act(async () => findBtn("Save changes")!.click());
      await flush();
      expect(patched).toBe(true);
    } finally {
      await act(async () => root.unmount());
      host.remove();
    }

    // 2. Plain HTTP: transport warning & checkbox appear immediately and gate Create link until ticked.
    vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(async (url) => {
      if (String(url).includes("share-catalog")) {
        return response({ ...catalog, requires_insecure_transport_ack: true, transport_warning: "Plain HTTP site warning" });
      }
      return response({ shares: [] });
    }));
    const host2 = document.createElement("div");
    document.body.append(host2);
    const root2 = createRoot(host2);
    try {
      await act(async () => root2.render(createElement(SharingDialog, { session: sess, onClose: () => {} })));
      await flush();
      await act(async () => findBtn("New link")!.click());
      await flush();

      const httpWarn = document.querySelector("[data-sharing-http-warning]");
      expect(httpWarn?.textContent).toContain("Plain HTTP site warning");
      expect(findBtn("Create link")?.disabled).toBe(true);
      const cb = httpWarn!.querySelector<HTMLInputElement>('input[type="checkbox"]')!;
      await act(async () => cb.click());
      await flush();
      expect(findBtn("Create link")?.disabled).toBe(false);
    } finally {
      await act(async () => root2.unmount());
      host2.remove();
      await initI18n("zh-Hans");
    }
  });

  it("renders safe Markdown in share previews: GFM features work, raw HTML stays text, only http/https links, no remote images", async () => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    await initI18n("en");
    const sampleMarkdown = [
      "## Heading",
      "",
      "Some **bold**, *italic*, and `inlineCode`.",
      "",
      "- list item one",
      "- list item two",
      "",
      "> quoted line",
      "",
      "| Col A | Col B |",
      "| --- | --- |",
      "| val1 | val2 |",
      "",
      "```ts",
      "const x = 1;",
      "```",
      "",
      "[Safe HTTPS](https://example.test/docs) [Safe HTTP](http://example.test/info)",
      "[Bad JS](javascript:alert(1)) [Bad Mail](mailto:user@example.test) [Bad App](persona://session/m/s) [Bad Rel](/etc/passwd)",
      "![Remote tracker](https://tracker.example.test/pixel.png)",
      "<script>window.__xss=1</script><img src=x onerror=alert(1)><b>rawHtml</b>",
    ].join("\n");

    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    try {
      await act(async () => root.render(createElement(PlainMessage, { message: { message_id: "md-1", role: "assistant", text: sampleMarkdown } })));
      for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });

      expect(host.querySelector("h2")?.textContent).toBe("Heading");
      expect(host.querySelector("strong")?.textContent).toBe("bold");
      expect(host.querySelector("em")?.textContent).toBe("italic");
      expect([...host.querySelectorAll("code")].some((el) => el.textContent === "inlineCode")).toBe(true);
      expect(host.querySelector("pre code")?.textContent).toContain("const x = 1;");
      expect(host.querySelectorAll("ul li").length).toBe(2);
      expect(host.querySelector("blockquote")?.textContent).toContain("quoted line");
      expect(host.querySelectorAll("table td").length).toBe(2);

      // Only http/https links render as <a>.
      const links = [...host.querySelectorAll("a")].map((a) => a.getAttribute("href"));
      expect(links).toEqual(["https://example.test/docs", "http://example.test/info"]);
      for (const a of host.querySelectorAll("a")) {
        expect(a.getAttribute("rel")).toContain("noopener");
      }

      // No remote images or raw HTML elements rendered.
      expect(host.querySelectorAll("img").length).toBe(0);
      expect(host.querySelectorAll("script").length).toBe(0);
      expect(host.querySelectorAll("b").length).toBe(0);
      expect(host.textContent).toContain("[Remote tracker]");
      expect(host.textContent).toContain("Bad JS");
      expect(host.textContent).toContain("Bad Mail");
      expect(host.textContent).toContain("Bad App");
      expect(host.textContent).toContain("<script>");
    } finally {
      await act(async () => root.unmount());
      host.remove();
      await initI18n("zh-Hans");
    }
  });

  it.each([
    {
      lang: "en",
      copyBtn: "Copy link",
      copiedText: "Link copied",
      copyFailedText: "Couldn't copy the link",
      legacyBtn: "Get copyable link",
      legacyKeepsOld: /keeping any link you already shared/i,
      legacyReady: /previous link keeps working/i,
      forbiddenOnce: /shown only once/i,
      createdHint: /Existing links/,
    },
    {
      lang: "zh-Hans",
      copyBtn: "复制链接",
      copiedText: "链接已复制",
      copyFailedText: "无法复制链接",
      legacyBtn: "获取可复制链接",
      legacyKeepsOld: /保留此前分享的链接/,
      legacyReady: /旧链接.*仍可继续使用/,
      forbiddenOnce: /仅显示一次|只显示一次/,
      createdHint: /已有链接/,
    },
    {
      lang: "ja",
      copyBtn: "リンクをコピー",
      copiedText: "コピーしました",
      copyFailedText: "コピーできませんでした",
      legacyBtn: "コピー用リンクを取得",
      legacyKeepsOld: /共有済みのリンクを残したまま/,
      legacyReady: /元のリンク.*引き続き使えます/,
      forbiddenOnce: /一度だけ表示/,
      createdHint: /既存のリンク/,
    },
  ])(
    "shows copyable links in existing links, one-click legacy issuance, copy success/failure, edit copy, and removes once-only wording in $lang",
    async ({ lang, copyBtn, copiedText, copyFailedText, legacyBtn, legacyKeepsOld, legacyReady, forbiddenOnce, createdHint }) => {
      (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
      await initI18n(lang);
      const activeURL = `https://share.example.com/share/${"A".repeat(64)}`;
      const issuedLegacyURL = `https://share.example.com/share/${"C".repeat(64)}`;
      const createdURL = `https://share.example.com/share/${"D".repeat(64)}`;
      const activeShare = share({ share_id: "share-active", public_url: activeURL });
      const legacyShare = share({ share_id: "share-legacy" });
      const revokedShare = share({ share_id: "share-revoked", status: "revoked", public_url: `https://share.example.com/share/${"R".repeat(64)}` });
      const expiredShare = share({ share_id: "share-expired", status: "expired", public_url: `https://share.example.com/share/${"E".repeat(64)}` });

      const calls: { method: string; url: string }[] = [];
      let clipboardShouldFail = false;
      const writeText = vi.fn(async (text: string) => {
        if (clipboardShouldFail) throw new Error("clipboard denied");
        return text;
      });
      Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });

      vi.stubGlobal(
        "fetch",
        vi.fn<typeof globalThis.fetch>(async (input, init) => {
          const url = String(input);
          const method = init?.method ?? "GET";
          calls.push({ method, url });
          if (url.endsWith("/share-legacy/link") && method === "POST") {
            return response({
              share: share({ share_id: "share-legacy", public_url: issuedLegacyURL }),
              public_url: issuedLegacyURL,
              preserved_previous: true,
            });
          }
          if (url.includes("/share-active/messages")) {
            return response({ revision: 1, content_version: 1, messages: [], next_cursor: null });
          }
          if (url.endsWith("/share-active") && method === "GET") {
            return response({ share: activeShare, can_widen: true, reason: null });
          }
          if (url.includes("/share-catalog")) return response({ ...catalog, next_cursor: null });
          if (url.includes("/share-preview")) {
            return response({ preview_id: "pv-new", policy_version: 1, expires_at: now(), selected_count: 1, omitted_count: 0, messages: [], next_cursor: null });
          }
          if (url.endsWith("/agent-shares") && method === "POST") {
            return response({ share: share({ share_id: "share-new", public_url: createdURL }), public_url: createdURL }, 201);
          }
          return response({ shares: [activeShare, legacyShare, revokedShare, expiredShare] });
        }),
      );

      const host = document.createElement("div");
      document.body.append(host);
      const root = createRoot(host);
      const flush = async () => { for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); }); };
      const sess = { machine_id: "computer-synthetic", session_id: "session-synthetic", manager: "assistant-synthetic" } as Session;

      try {
        await act(async () => root.render(createElement(SharingDialog, { session: sess, onClose: () => {} })));
        await flush();

        // 1. Active share shows its full URL and copies with success/failure feedback.
        expect(document.querySelector('[data-sharing-link="share-active"]')?.textContent).toBe(activeURL);
        const copyActiveBtn = document.querySelector<HTMLButtonElement>('[data-sharing-copy="share-active"]')!;
        expect(copyActiveBtn.textContent?.trim()).toBe(copyBtn);
        await act(async () => copyActiveBtn.click());
        await flush();
        expect(writeText).toHaveBeenCalledWith(activeURL);
        expect(document.querySelector('[data-sharing-copy-status="share-active"]')?.textContent).toContain(copiedText);

        clipboardShouldFail = true;
        await act(async () => copyActiveBtn.click());
        await flush();
        expect(document.querySelector('[data-sharing-copy-status="share-active"]')?.textContent).toContain(copyFailedText);
        clipboardShouldFail = false;

        // 2. Revoked & expired shares never show a link, copy button, or legacy action (even if a payload leaked one).
        for (const id of ["share-revoked", "share-expired"]) {
          expect(document.querySelector(`[data-sharing-link="${id}"]`)).toBeNull();
          expect(document.querySelector(`[data-sharing-copy="${id}"]`)).toBeNull();
          expect(document.querySelector(`[data-sharing-legacy="${id}"]`)).toBeNull();
        }

        // 3. Legacy active share explains old link keeps working and gets a copyable link in one click.
        const legacyBox = document.querySelector<HTMLElement>('[data-sharing-legacy="share-legacy"]')!;
        expect(legacyBox).toBeTruthy();
        expect(legacyBox.textContent).toMatch(legacyKeepsOld);
        const issueBtn = document.querySelector<HTMLButtonElement>('[data-sharing-issue-link="share-legacy"]')!;
        expect(issueBtn.textContent?.trim()).toBe(legacyBtn);
        await act(async () => issueBtn.click());
        await flush();
        expect(calls.some((c) => c.method === "POST" && c.url.endsWith("/api/v1/agent-shares/share-legacy/link"))).toBe(true);
        expect(document.querySelector('[data-sharing-link="share-legacy"]')?.textContent).toBe(issuedLegacyURL);
        expect(document.querySelector('[data-sharing-legacy-issued="share-legacy"]')?.textContent).toMatch(legacyReady);
        await act(async () => document.querySelector<HTMLButtonElement>('[data-sharing-copy="share-legacy"]')!.click());
        await flush();
        expect(writeText).toHaveBeenCalledWith(issuedLegacyURL);

        // 4. Edit view also displays the active share's link and copy button.
        const activeRow = document.querySelector<HTMLElement>('[data-sharing-item="share-active"]')!;
        const editActiveBtn = [...activeRow.querySelectorAll<HTMLButtonElement>("button")].find((b) => !b.hasAttribute("data-sharing-copy"))!;
        await act(async () => editActiveBtn.click());
        await flush();
        expect(document.querySelector('[data-sharing-link="share-active"]')?.textContent).toBe(activeURL);
        expect(document.querySelector('[data-sharing-copy="share-active"]')).toBeTruthy();

        // 5. Post-creation screen removes "shown only once" wording and points to Existing links.
        const backBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => ["Back", "返回", "戻る"].includes(b.textContent?.trim() ?? ""))!;
        await act(async () => backBtn.click());
        await flush();
        const newBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => ["New link", "新建链接", "新しいリンク"].includes(b.textContent?.trim() ?? ""))!;
        await act(async () => newBtn.click());
        await flush();
        const createBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => ["Create link", "创建链接", "リンクを作成"].includes(b.textContent?.trim() ?? ""))!;
        await act(async () => createBtn.click());
        await flush();
        expect(document.querySelector("[data-sharing-link]")?.textContent).toBe(createdURL);
        expect(document.body.textContent).toMatch(createdHint);
        expect(document.body.textContent).not.toMatch(forbiddenOnce);
      } finally {
        await act(async () => root.unmount());
        host.remove();
        await initI18n("zh-Hans");
      }
    },
  );

  it.each([
    { lang: "en", kind: "agent", message: "Couldn't retrieve a copy of this link. Your previously shared links were kept." },
    { lang: "zh-Hans", kind: "assistant", message: "无法取回这个链接。此前分享的链接已保留。" },
    { lang: "ja", kind: "agent", message: "このリンクを取得できませんでした。共有済みのリンクは保持されています。" },
  ] as const)("explains a link recovery conflict in $lang", async ({ lang, kind, message }) => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    await initI18n(lang);
    const session = { machine_id: "computer-synthetic", session_id: "session-synthetic", manager: "assistant-synthetic" } as Session;
    const issuePath = `/api/v1/${kind}-shares/share-1/link`;
    let errorCode = "share_link_unrecoverable";
    const fetch = vi.fn<typeof globalThis.fetch>(async (url, init) => {
      if (init?.method === "POST" && String(url).endsWith(issuePath)) {
        return response({ code: errorCode }, 409);
      }
      return response({ shares: [share()] });
    });
    vi.stubGlobal("fetch", fetch);

    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    try {
      await act(async () => root.render(createElement(SharingDialog, { session, targetKind: kind, onClose: () => {} })));
      const issueButton = await vi.waitFor(() => {
        const button = document.querySelector<HTMLButtonElement>('[data-sharing-issue-link="share-1"]');
        expect(button).not.toBeNull();
        return button!;
      });
      await act(async () => issueButton.click());
      await vi.waitFor(() => expect(document.querySelector('[role="alert"]')?.textContent).toContain(message));
      expect(document.querySelector('[role="alert"]')?.textContent).not.toContain(errorCode);
      expect(document.querySelector("[data-sharing-link], [data-sharing-legacy-issued]")).toBeNull();

      errorCode = "unrecognized_share_error";
      await act(async () => issueButton.click());
      await vi.waitFor(() => expect(document.querySelector('[role="alert"]')?.textContent).toContain(sharingError("failure")));
      expect(document.querySelector('[role="alert"]')?.textContent).not.toContain(errorCode);
      expect(fetch.mock.calls.filter(([url, init]) => init?.method === "POST" && String(url).endsWith(issuePath))).toHaveLength(2);
    } finally {
      await act(async () => root.unmount());
      host.remove();
      await initI18n("zh-Hans");
    }
  });

  it("drops invalid or same-origin URLs from list and rejects them from issueLink", async () => {
    const fetch = vi.fn<typeof globalThis.fetch>(async (url, init) => {
      if (String(url).endsWith("/link") && init?.method === "POST") {
        return response({ share: share(), public_url: `${location.origin}/share/${"A".repeat(64)}` });
      }
      return response({
        shares: [
          share({ share_id: "same-origin", public_url: `${location.origin}/share/${"A".repeat(64)}` }),
          share({ share_id: "bad-path", public_url: "https://share.example.com/not-share/short" }),
          share({ share_id: "good", public_url: `https://share.example.com/share/${"B".repeat(64)}` }),
        ],
      });
    });
    const model = setup(fetch);
    await model.list();
    expect(model.state.shares.find((s) => s.share_id === "same-origin")?.public_url).toBeUndefined();
    expect(model.state.shares.find((s) => s.share_id === "bad-path")?.public_url).toBeUndefined();
    expect(model.state.shares.find((s) => s.share_id === "good")?.public_url).toBe(`https://share.example.com/share/${"B".repeat(64)}`);
    await model.issueLink("same-origin");
    expect(model.state.error).toBe("invalid_response");
    expect(model.state.shares.find((s) => s.share_id === "same-origin")?.public_url).toBeUndefined();
    model.dispose();
  });

  it("renders calm preview tone in en, zh-Hans, and ja (plain Preview heading, neutral secondary note)", async () => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    const sess = { machine_id: "computer-synthetic", session_id: "session-synthetic", manager: "assistant-synthetic" } as Session;
    const flush = async () => { for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); }); };

    for (const tc of [
      { lang: "en", newBtn: "New link", previewBtn: "Preview", heading: "Preview", forbidden: "Sanitized preview", noteMatch: /Credentials are hidden automatically.*images and attachments/i },
      { lang: "zh-Hans", newBtn: "新建链接", previewBtn: "预览", heading: "预览", forbidden: "脱敏预览", noteMatch: /凭据会自动隐藏.*图片和附件/ },
      { lang: "ja", newBtn: "新しいリンク", previewBtn: "プレビュー", heading: "プレビュー", forbidden: "編集済みプレビュー", noteMatch: /認証情報は自動で隠され.*画像や添付ファイル/ },
    ]) {
      await initI18n(tc.lang);
      vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(async (url) => {
        const s = String(url);
        if (s.includes("share-catalog")) return response(catalog);
        if (s.includes("share-preview")) {
          return response({
            preview_id: "pv-tone-1", policy_version: 1, expires_at: now(),
            selected_count: 2, omitted_count: 0, omissions: [], omission_counts: {},
            messages: [{ message_id: "m-1", role: "user", text: "Hello" }], next_cursor: null,
          });
        }
        return response({ shares: [] });
      }));
      const host = document.createElement("div");
      document.body.append(host);
      const root = createRoot(host);
      try {
        await act(async () => root.render(createElement(SharingDialog, { session: sess, onClose: () => {} })));
        await flush();
        const findBtn = (txt: string) => [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === txt)!;
        await act(async () => findBtn(tc.newBtn).click());
        await flush();
        await act(async () => findBtn(tc.previewBtn).click());
        await flush();

        const preview = document.querySelector("[data-sharing-preview]");
        expect(preview).not.toBeNull();
        const dialogs = [...document.querySelectorAll('[role="dialog"]')];
        const previewDialog = dialogs.find((d) => d.contains(preview))!;
        expect(previewDialog.querySelector("h2")?.textContent?.trim()).toBe(tc.heading);
        expect(previewDialog.textContent).not.toContain(tc.forbidden);
        const note = preview!.querySelector("[data-sharing-preview-note]")!;
        expect(note.textContent).toMatch(tc.noteMatch);
        expect(note.className).toContain("share-label");
        expect(note.className).not.toContain("share-warning");
      } finally {
        await act(async () => root.unmount());
        host.remove();
      }
    }
    await initI18n("zh-Hans");
  });

  it("shows compact summary with latest 3 messages for 220-message conversation, newest-first lazy full preview with scroll stability, and single-line batched Choose messages", async () => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    await initI18n("en");
    const sess = { machine_id: "computer-synthetic", session_id: "session-synthetic", manager: "assistant-synthetic" } as Session;
    const flush = async () => { for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); }); };

    const allMsgs = Array.from({ length: 220 }, (_, i) => ({
      message_id: `msg-${i + 1}`,
      role: (i % 2 === 0 ? "user" : "assistant") as "user" | "assistant",
      text: `Message ${i + 1} content line\nSecond line details for item ${i + 1}`,
      selectable: true,
    }));
    const requestedUrls: string[] = [];
    const snapExpiry = now();
    let mockScrollHeight = 1000;

    vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(async (url) => {
      const s = String(url);
      requestedUrls.push(s);
      if (s.includes("share-catalog")) {
        const u = new URL(s, "http://localhost");
        const cursor = u.searchParams.get("cursor");
        const start = cursor ? Number(cursor) : 0;
        const limit = Number(u.searchParams.get("limit") || "25");
        const slice = allMsgs.slice(start, start + limit);
        const next = start + slice.length < allMsgs.length ? String(start + slice.length) : null;
        return response({
          can_share: true, reason: null, can_include_future: true,
          snapshot_id: "snap-220", snapshot_version: "ver-220", expires_at: snapExpiry, complete: true,
          total_messages: allMsgs.length, omitted_messages: 2,
          omissions: ["unfinished_turn"], omission_counts: { unfinished_turn: 2 },
          first_message_at: "2026-12-05T10:00:00Z", last_message_at: "2026-12-07T16:30:00Z",
          recent_messages: allMsgs.slice(-3),
          requires_insecure_transport_ack: false, transport_warning: null,
          messages: slice, next_cursor: next,
        });
      }
      if (s.includes("share-preview")) {
        const u = new URL(s, "http://localhost");
        expect(u.searchParams.get("order")).toBe("desc");
        const limit = Number(u.searchParams.get("limit") || "25");
        const cursor = u.searchParams.get("cursor");
        if (cursor) mockScrollHeight = 2000;
        const end = cursor ? Number(cursor) : allMsgs.length;
        const start = Math.max(0, end - limit);
        const slice = allMsgs.slice(start, end);
        return response({
          preview_id: "pv-220", policy_version: 1, expires_at: snapExpiry,
          selected_count: allMsgs.length, omitted_count: 2,
          omissions: ["unfinished_turn"], omission_counts: { unfinished_turn: 2 },
          messages: slice, next_cursor: start > 0 ? String(start) : null,
        });
      }
      return response({ shares: [] });
    }));

    expect(formatTimeRange("2026-12-05T10:00:00Z", "2026-12-07T16:30:00Z")).toContain("–");

    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    try {
      await act(async () => root.render(createElement(SharingDialog, { session: sess, onClose: () => {} })));
      await flush();
      const findBtn = (txt: string) => [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === txt)!;
      await act(async () => findBtn("New link").click());
      await flush();

      // 1. Default dialog shows compact summary (count, time range, omissions, latest 3 messages) and does NOT render all 220 messages inline.
      const summary = document.querySelector("[data-sharing-summary]")!;
      expect(summary.textContent).toContain("220 messages");
      expect(summary.querySelector("[data-sharing-time-range]")?.textContent).toContain("–");
      expect(summary.querySelectorAll("[data-sharing-recent] .share-recent-item")).toHaveLength(3);
      expect(summary.textContent).toContain("Message 220");
      expect(summary.textContent).not.toContain("Message 1 content");
      expect(document.querySelector("[data-sharing-picker]")).toBeNull();
      expect(requestedUrls.some((u) => u.includes("share-catalog?limit=25"))).toBe(true);

      // 2. Full preview opens at the newest batch (196..220) via order=desc and prepends older batch (171..195) on demand with scroll stability.
      await act(async () => findBtn("Preview").click());
      await flush();
      const scrollEl = document.querySelector<HTMLDivElement>("[data-sharing-preview-scroll]")!;
      expect(scrollEl.querySelectorAll("article")).toHaveLength(25);
      expect(scrollEl.querySelectorAll("article")[0].textContent).toContain("Message 196");
      expect(scrollEl.querySelectorAll("article")[24].textContent).toContain("Message 220");

      // Simulate scrollHeight growing from 1000 -> 2000 when older 25 messages prepend while user is at scrollTop=40.
      Object.defineProperty(scrollEl, "scrollHeight", { configurable: true, get: () => mockScrollHeight });
      scrollEl.scrollTop = 40;
      const loadOlderBtn = findBtn("Load older messages");
      await act(async () => loadOlderBtn.click());
      await flush();
      const articlesAfter = scrollEl.querySelectorAll("article");
      expect(articlesAfter).toHaveLength(50);
      expect(articlesAfter[0].textContent).toContain("Message 171");
      expect(articlesAfter[49].textContent).toContain("Message 220");
      // Anchor captured at height=1000, top=40 -> after growth to 2000, scrollTop shifts by +1000 to 1040.
      expect(scrollEl.scrollTop).toBe(1040);

      // Close preview back to create form.
      await act(async () => findBtn("Close").click());
      await flush();
      expect(document.querySelector("[data-sharing-preview]")).toBeNull();

      // 3. Choose messages loads in single-line batches of 25 and preserves selection semantics across batches.
      const chooseRadio = [...document.querySelectorAll<HTMLInputElement>('input[type="radio"]')].find((el) => el.parentElement?.textContent?.includes("Choose messages"))!;
      await act(async () => chooseRadio.click());
      await flush();
      const picker = document.querySelector("[data-sharing-picker]")!;
      expect(picker.querySelectorAll(".share-picker-row")).toHaveLength(25);
      const firstCheckbox = picker.querySelector<HTMLInputElement>('input[type="checkbox"]')!;
      await act(async () => firstCheckbox.click());
      await flush();
      expect(document.querySelector("[data-sharing-selected]")?.textContent).toContain("1");
      expect(findBtn("Create link").disabled).toBe(false);

      await act(async () => findBtn("Load more").click());
      await flush();
      expect(picker.querySelectorAll(".share-picker-row")).toHaveLength(50);
      expect(picker.querySelector<HTMLInputElement>('input[type="checkbox"]')!.checked).toBe(true);
    } finally {
      await act(async () => root.unmount());
      host.remove();
      await initI18n("zh-Hans");
    }
  });

  it("defaults open_at to start, remembers the sharer's last choice locally, and updates open_at on edit without widening", async () => {
    const calls: { method: string; path: string; body: Record<string, unknown> | null }[] = [];
    let rev = 1;
    const fetch = vi.fn<typeof globalThis.fetch>(async (url, init) => {
      const path = String(url);
      const method = init?.method ?? "GET";
      const body = init?.body ? (JSON.parse(String(init.body)) as Record<string, unknown>) : null;
      calls.push({ method, path, body });
      if (path.includes("share-catalog")) return response(catalog);
      if (path.includes("share-preview")) return response({ preview_id: "preview-1", policy_version: 1, expires_at: now(), selected_count: 1, omitted_count: 0, messages: [], next_cursor: null });
      if (method === "POST" && path.endsWith("/agent-shares")) {
        return response({ share: share({ open_at: (body?.open_at as "start" | "latest") ?? "start" }), public_url: `https://share.example.test/share/${"B".repeat(64)}` });
      }
      if (method === "GET" && path.endsWith("/agent-shares/share-old")) {
        // Older share without open_at stored behaves as "start".
        return response({ share: share({ share_id: "share-old", revision: rev }), can_widen: false, reason: "authority_unavailable" });
      }
      if (method === "GET" && path.endsWith("/agent-shares/share-old/messages")) {
        return response({ revision: rev, content_version: 1, messages: [], next_cursor: null });
      }
      if (method === "PATCH" && path.endsWith("/agent-shares/share-old")) {
        rev++;
        return response({ share: share({ share_id: "share-old", revision: rev, open_at: (body?.open_at as "start" | "latest") ?? "start" }) });
      }
      return response({ shares: [] });
    });

    const model1 = setup(fetch);
    await model1.beginCreate();
    expect(model1.state.openAt).toBe("start");
    model1.change({ openAt: "latest" });
    expect(model1.state.openAt).toBe("latest");

    // Preview omits open_at (content policy only), while create sends open_at: "latest".
    await model1.preview();
    expect(calls.at(-1)?.body?.open_at).toBeUndefined();
    await model1.save();
    expect(calls.at(-1)?.body).toMatchObject({ open_at: "latest" });
    model1.dispose();

    // Next dialog session remembers "latest" locally as the default for new links.
    const model2 = setup(fetch);
    await model2.beginCreate();
    expect(model2.state.openAt).toBe("latest");

    // Editing an older share without open_at shows "start" without clobbering the remembered default.
    await model2.edit("share-old");
    expect(model2.state.openAt).toBe("start");
    expect(localStorage.getItem("persona.share.open_at")).toBe("latest");

    // Changing open_at in edit is non-widening (allowed even when can_widen is false) and patches only open_at.
    model2.change({ openAt: "latest" });
    expect(model2.isWidening()).toBe(false);
    expect(model2.canSave()).toBe(true);
    await model2.save();
    const patchCall = calls.find((c) => c.method === "PATCH");
    expect(patchCall?.body).toEqual({ expected_revision: 1, open_at: "latest" });
    model2.dispose();
  });
});
