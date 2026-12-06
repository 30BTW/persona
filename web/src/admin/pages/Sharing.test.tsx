// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((media: string) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} })) as typeof window.matchMedia;
});
vi.mock("../../ui/atoms", async (original) => ({ ...(await original<typeof import("../../ui/atoms")>()), toast: vi.fn() }));
import { initI18n } from "../../i18n";
import { setCsrf, setTransport } from "../api";
import { adminCatalog } from "../catalog";
import { share } from "../store";
import type { AdminMachine, AdminOwnerOverviewResponse, AdminSessionsResponse, OwnershipInspection } from "../types";
import { Sharing } from "./Sharing";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement, root: Root;

interface RecordedCall {
  method: string;
  path: string;
  body: Record<string, unknown>;
  csrf?: string;
}

const flush = async () => {
  for (let i = 0; i < 14; i++) await act(async () => { await Promise.resolve(); });
};

const dialog = () => [...document.body.querySelectorAll('[role="dialog"]')].at(-1) ?? null;
const findButton = (rootEl: ParentNode, label: string) =>
  [...rootEl.querySelectorAll("button")].find((b) => b.textContent?.trim() === label || b.getAttribute("aria-label") === label);

const SAMPLE_MACHINES: AdminMachine[] = [
  { id: "workstation", name: "Workstation", kind: "local", online: true, state: "active" },
  { id: "laptop", name: "Laptop", kind: "link", online: false, state: "active" },
];

const SAMPLE_OVERVIEW: AdminOwnerOverviewResponse = {
  subjects: [
    {
      owner_subject: "sub-1",
      label: "我",
      revision: 1,
      devices: [
        { credential_id: "dev-1", name: "iPhone", kind: "phone", role: "full", status: "active", binding_revision: 1, last_seen: new Date().toISOString() },
        { credential_id: "dev-2", name: "Old Browser", kind: "other", role: "full", status: "revoked", binding_revision: 2, revoked_at: new Date().toISOString() },
      ],
      sessions: [
        { machine_id: "workstation", machine_name: "Workstation", session_id: "sess-owned", title: "Release notes review", updated_at: new Date().toISOString(), owner_revision: 1, attributed_at: new Date().toISOString() },
      ],
      shares: [
        {
          share_id: "sh-1",
          machine_id: "workstation",
          machine_name: "Workstation",
          session_id: "sess-owned",
          session_title: "Release notes review",
          status: "active",
          publication_status: "frozen",
          selection_count: 5,
          include_future: false,
          show_tools: false,
          created_at: new Date().toISOString(),
          expires_at: new Date(Date.now() + 48 * 3600 * 1000).toISOString(),
        },
      ],
    },
  ],
};

const SAMPLE_SESSIONS: AdminSessionsResponse = {
  machine: { id: "workstation", name: "Workstation", online: true },
  total: 2,
  sessions: [
    {
      machine_id: "workstation",
      machine_name: "Workstation",
      session_id: "sess-legacy",
      title: "Legacy refactor notes",
      agent: "claude",
      status: "idle",
      updated_at: new Date().toISOString(),
      owner_subject: null,
      owner_revision: 0,
    },
    {
      machine_id: "workstation",
      machine_name: "Workstation",
      session_id: "sess-owned",
      title: "Release notes review",
      agent: "codex",
      status: "idle",
      updated_at: new Date(Date.now() - 60_000).toISOString(),
      owner_subject: "sub-1",
      owner_label: "我",
      owner_revision: 1,
    },
  ],
};

const SAMPLE_INSPECTION: OwnershipInspection = {
  verification_id: "ver-1",
  verification_version: "ver-v1",
  incarnation: "inc-1",
  owner_subject: null,
  owner_revision: 0,
  source_kind: "claude",
  complete: true,
  message_count: 4,
  preview: [
    { message_id: "m1", role: "user", text: "Help me inspect the legacy session." },
    { message_id: "m2", role: "assistant", text: "Here is a sanitized preview." },
  ],
  expires_at: new Date(Date.now() + 5 * 60_000).toISOString(),
};

beforeEach(() => {
  setCsrf("csrf-tok");
  share({ mesh: null });
  history.replaceState(null, "", "/admin/sharing");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  document.body.innerHTML = "";
  setTransport((path, init) => fetch(path, init));
  setCsrf("");
  share({ mesh: null });
});

describe("Sharing Admin page", () => {
  it("lists owners with devices, sessions, and tokenless shares, and supports creating and renaming with expected_revision + audit reason", async () => {
    const calls: RecordedCall[] = [];
    let overview: AdminOwnerOverviewResponse = structuredClone(SAMPLE_OVERVIEW);

    setTransport(async (url, init) => {
      const method = init?.method ?? "GET";
      const body = init?.body ? JSON.parse(String(init.body)) : {};
      const headers = (init?.headers ?? {}) as Record<string, string>;
      calls.push({ method, path: url, body, csrf: headers["X-Persona-CSRF"] });

      if (url === "/api/v1/admin/owner-subjects/overview") return new Response(JSON.stringify(overview), { status: 200 });
      if (url === "/api/v1/admin/machines") return new Response(JSON.stringify({ machines: SAMPLE_MACHINES, tls: false, restart: { required: false, reasons: [] } }), { status: 200 });
      if (url === "/api/v1/admin/owner-subjects" && method === "POST") {
        const created = { owner_subject: "sub-2", label: String(body.label), revision: 1 };
        overview = {
          subjects: [...overview.subjects, { ...created, devices: [], sessions: [], shares: [] }],
        };
        return new Response(JSON.stringify(created), { status: 201 });
      }
      if (url === "/api/v1/admin/owner-subjects/sub-1" && method === "PUT") {
        const updated = { owner_subject: "sub-1", label: String(body.label), revision: 2 };
        overview = {
          subjects: overview.subjects.map((s) => (s.owner_subject === "sub-1" ? { ...s, label: updated.label, revision: updated.revision } : s)),
        };
        return new Response(JSON.stringify(updated), { status: 200 });
      }
      return new Response("{}", { status: 200 });
    });

    await act(async () => root.render(<Sharing />));
    await flush();

    // Renders owner name, bound devices (active & revoked), attributed sessions (computer + title), and share link status without any URL/token.
    expect(host.textContent).toContain("我");
    expect(host.textContent).toContain("iPhone");
    expect(host.textContent).toContain("Old Browser");
    expect(host.textContent).toContain("Workstation");
    expect(host.textContent).toContain("Release notes review");
    expect(host.textContent).not.toContain("/share/");
    expect(host.textContent).not.toContain("sub-1");

    // Rename owner subject sends expected_revision=1 and an automatic audit reason.
    const renameBtn = findButton(host, "改名")!;
    expect(renameBtn).toBeTruthy();
    await act(async () => renameBtn.click());
    await flush();
    const renameDlg = dialog()!;
    const input = renameDlg.querySelector<HTMLInputElement>("input")!;
    const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    await act(async () => {
      setValue.call(input, "主人");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const saveBtn = findButton(renameDlg, "保存")!;
    await act(async () => saveBtn.click());
    await flush();

    const putCall = calls.find((c) => c.method === "PUT" && c.path === "/api/v1/admin/owner-subjects/sub-1");
    expect(putCall?.csrf).toBe("csrf-tok");
    expect(putCall?.body).toMatchObject({ label: "主人", expected_revision: 1 });
    expect(typeof putCall?.body.reason).toBe("string");
    expect(String(putCall?.body.reason).length).toBeGreaterThan(0);
    expect(host.textContent).toContain("主人");

    // Create new owner subject sends automatic audit reason.
    const createBtn = findButton(host, "新建所有者")!;
    await act(async () => createBtn.click());
    await flush();
    const createDlg = dialog()!;
    const createInput = createDlg.querySelector<HTMLInputElement>("input")!;
    await act(async () => {
      setValue.call(createInput, "协作者");
      createInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => findButton(createDlg, "创建")!.click());
    await flush();

    const postCall = calls.find((c) => c.method === "POST" && c.path === "/api/v1/admin/owner-subjects");
    expect(postCall?.csrf).toBe("csrf-tok");
    expect(postCall?.body).toMatchObject({ label: "协作者" });
    expect(String(postCall?.body.reason).length).toBeGreaterThan(0);
    expect(host.textContent).toContain("协作者");
  });

  it("browses sessions by computer, inspects preview, requires explicit confirmation dialog before claiming, and updates owner state", async () => {
    const calls: RecordedCall[] = [];
    let sessionsResp: AdminSessionsResponse = structuredClone(SAMPLE_SESSIONS);

    setTransport(async (url, init) => {
      const method = init?.method ?? "GET";
      const body = init?.body ? JSON.parse(String(init.body)) : {};
      const headers = (init?.headers ?? {}) as Record<string, string>;
      calls.push({ method, path: url, body, csrf: headers["X-Persona-CSRF"] });

      if (url === "/api/v1/admin/owner-subjects/overview") return new Response(JSON.stringify(SAMPLE_OVERVIEW), { status: 200 });
      if (url === "/api/v1/admin/machines") return new Response(JSON.stringify({ machines: SAMPLE_MACHINES, tls: false, restart: { required: false, reasons: [] } }), { status: 200 });
      if (url.startsWith("/api/v1/admin/sessions?machine_id=workstation")) return new Response(JSON.stringify(sessionsResp), { status: 200 });
      if (url === "/api/v1/admin/sessions/workstation/sess-legacy/ownership-inspection") return new Response(JSON.stringify(SAMPLE_INSPECTION), { status: 200 });
      if (url === "/api/v1/admin/sessions/workstation/sess-legacy/owner" && method === "POST") {
        sessionsResp = {
          ...sessionsResp,
          sessions: sessionsResp.sessions.map((s) =>
            s.session_id === "sess-legacy" ? { ...s, owner_subject: "sub-1", owner_label: "我", owner_revision: 1 } : s,
          ),
        };
        return new Response(JSON.stringify({ owner_subject: "sub-1", owner_revision: 1, incarnation: "inc-1", audit_id: "aud-1" }), { status: 200 });
      }
      return new Response("{}", { status: 200 });
    });

    history.replaceState(null, "", "/admin/sharing?tab=claim");
    await act(async () => root.render(<Sharing />));
    await flush();

    // Lists sessions by computer with title and owner status.
    expect(host.textContent).toContain("Legacy refactor notes");
    expect(host.textContent).toContain("Release notes review");
    expect(host.textContent).toContain("未归属");
    expect(host.textContent).toContain("我");

    // Click Review & claim on the unbound session.
    const claimBtn = findButton(host, "查看并认领")!;
    expect(claimBtn).toBeTruthy();
    await act(async () => claimBtn.click());
    await flush();

    // Inspection preview shows source kind, completeness, message count, and preview text; POST has NOT happened yet.
    const inspectDlg = dialog()!;
    expect(inspectDlg.textContent).toContain("claude");
    expect(inspectDlg.textContent).toContain("4");
    expect(inspectDlg.textContent).toContain("Help me inspect the legacy session.");
    expect(calls.some((c) => c.method === "POST" && c.path.endsWith("/owner"))).toBe(false);

    // Step 1 -> Step 2 explicit confirmation dialog.
    const nextBtn = findButton(inspectDlg, "下一步确认")!;
    await act(async () => nextBtn.click());
    await flush();
    expect(calls.some((c) => c.method === "POST" && c.path.endsWith("/owner"))).toBe(false);

    const confirmDlg = dialog()!;
    expect(confirmDlg.textContent).toContain("Legacy refactor notes");
    expect(confirmDlg.textContent).toContain("不可更改");
    const confirmBtn = findButton(confirmDlg, "确认归属")!;
    await act(async () => confirmBtn.click());
    await flush();

    const postOwner = calls.find((c) => c.method === "POST" && c.path === "/api/v1/admin/sessions/workstation/sess-legacy/owner");
    expect(postOwner?.csrf).toBe("csrf-tok");
    expect(postOwner?.body).toMatchObject({
      verification_id: "ver-1",
      verification_version: "ver-v1",
      owner_subject: "sub-1",
      expected_owner_revision: 0,
      confirmed: true,
    });
    expect(String(postOwner?.body.reason).length).toBeGreaterThan(0);
  });

  it("handles 409 conflicts: source_incomplete, inspection_changed, and ownership_conflict", async () => {
    let inspectMode: "incomplete" | "ok" = "incomplete";
    let postCode = "inspection_changed";

    setTransport(async (url, init) => {
      const method = init?.method ?? "GET";
      if (url === "/api/v1/admin/owner-subjects/overview") return new Response(JSON.stringify(SAMPLE_OVERVIEW), { status: 200 });
      if (url === "/api/v1/admin/machines") return new Response(JSON.stringify({ machines: SAMPLE_MACHINES, tls: false, restart: { required: false, reasons: [] } }), { status: 200 });
      if (url.startsWith("/api/v1/admin/sessions?machine_id=workstation")) return new Response(JSON.stringify(SAMPLE_SESSIONS), { status: 200 });
      if (url === "/api/v1/admin/sessions/workstation/sess-legacy/ownership-inspection") {
        if (inspectMode === "incomplete") {
          return new Response(JSON.stringify({ code: "source_incomplete", error: "incomplete" }), { status: 409 });
        }
        return new Response(JSON.stringify(SAMPLE_INSPECTION), { status: 200 });
      }
      if (url === "/api/v1/admin/sessions/workstation/sess-legacy/owner" && method === "POST") {
        return new Response(JSON.stringify({ code: postCode, error: postCode }), { status: 409 });
      }
      return new Response("{}", { status: 200 });
    });

    history.replaceState(null, "", "/admin/sharing?tab=claim");
    await act(async () => root.render(<Sharing />));
    await flush();

    // 1. 409 source_incomplete during inspection blocks claiming with plain-language message.
    await act(async () => findButton(host, "查看并认领")!.click());
    await flush();
    expect(dialog()!.textContent).toContain("这类会话不支持分享");

    // 2. Retry succeeds, then POST returns 409 inspection_changed (stale preview).
    inspectMode = "ok";
    await act(async () => findButton(dialog()!, "重新预览")!.click());
    await flush();
    await act(async () => findButton(dialog()!, "下一步确认")!.click());
    await flush();
    await act(async () => findButton(dialog()!, "确认归属")!.click());
    await flush();
    expect(dialog()!.textContent).toContain("过期");

    // 3. POST returning 409 ownership_conflict tells administrator the session already has an owner.
    postCode = "ownership_conflict";
    await act(async () => findButton(dialog()!, "重新预览")!.click());
    await flush();
    await act(async () => findButton(dialog()!, "下一步确认")!.click());
    await flush();
    await act(async () => findButton(dialog()!, "确认归属")!.click());
    await flush();
    expect(dialog()!.textContent).toContain("已有所有者");
  });

  it("refuses mutations on a member hub and points administrators to the primary hub", async () => {
    share({
      mesh: {
        role: "member",
        center: { hub_id: "center-1", name: "书房 NAS", online: true },
        term: 1,
        hubs: [],
      },
    });
    setTransport(async () => new Response(JSON.stringify({ code: "member_hub", error: "Managed by center" }), { status: 409 }));

    await act(async () => root.render(<Sharing />));
    await flush();

    expect(host.textContent).toContain("书房 NAS");
    expect(findButton(host, "新建所有者")).toBeUndefined();
    expect(findButton(host, "查看并认领")).toBeUndefined();
  });

  it.each([
    {
      lang: "zh-Hans",
      reviewBtn: "查看并认领",
      retryBtn: "重新预览",
      unsupported: "这类会话不支持分享",
      outdated: "这台电脑上的 Persona 需要更新",
      offline: "电脑当前不可用",
      mesh: "通过其他 hub 连接的电脑暂不支持分享",
    },
    {
      lang: "en",
      reviewBtn: "Review & claim",
      retryBtn: "Re-inspect",
      unsupported: "This kind of conversation can't be shared",
      outdated: "Persona on this computer needs an update",
      offline: "This computer is currently unavailable",
      mesh: "connected through another hub",
    },
    {
      lang: "ja",
      reviewBtn: "プレビューして帰属",
      retryBtn: "再プレビュー",
      unsupported: "この種類の会話は共有できません",
      outdated: "このコンピューターの Persona の更新が必要です",
      offline: "コンピューターは現在利用できません",
      mesh: "別のハブ経由で接続されたコンピューター",
    },
  ])("shows plain-language claim preview errors for every failure class in $lang", async ({ lang, reviewBtn, retryBtn, unsupported, outdated, offline, mesh }) => {
    await initI18n(lang, adminCatalog);
    try {
      let failure: { status: number; code: string } = { status: 409, code: "source_unsupported" };
      setTransport(async (url) => {
        if (url === "/api/v1/admin/owner-subjects/overview") return new Response(JSON.stringify(SAMPLE_OVERVIEW), { status: 200 });
        if (url === "/api/v1/admin/machines") return new Response(JSON.stringify({ machines: SAMPLE_MACHINES, tls: false, restart: { required: false, reasons: [] } }), { status: 200 });
        if (url.startsWith("/api/v1/admin/sessions?machine_id=workstation")) return new Response(JSON.stringify(SAMPLE_SESSIONS), { status: 200 });
        if (url === "/api/v1/admin/sessions/workstation/sess-legacy/ownership-inspection") {
          return new Response(JSON.stringify({ code: failure.code, error: "generic raw error" }), { status: failure.status });
        }
        return new Response("{}", { status: 200 });
      });

      history.replaceState(null, "", "/admin/sharing?tab=claim");
      await act(async () => root.render(<Sharing />));
      await flush();

      const steps: Array<{ status: number; code: string; want: string }> = [
        { status: 409, code: "source_unsupported", want: unsupported },
        { status: 409, code: "source_incomplete", want: unsupported },
        { status: 409, code: "node_outdated", want: outdated },
        { status: 503, code: "machine_offline", want: offline },
        { status: 409, code: "mesh_machine_unsupported", want: mesh },
      ];
      failure = { status: steps[0].status, code: steps[0].code };
      await act(async () => findButton(host, reviewBtn)!.click());
      await flush();
      expect(dialog()!.textContent).toContain(steps[0].want);

      for (const next of steps.slice(1)) {
        failure = { status: next.status, code: next.code };
        await act(async () => findButton(dialog()!, retryBtn)!.click());
        await flush();
        expect(dialog()!.textContent).toContain(next.want);
      }
    } finally {
      await initI18n("zh-Hans", adminCatalog);
    }
  });
});
