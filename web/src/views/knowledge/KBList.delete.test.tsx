// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { api, handleUnauthorized, setPairedToken, setToken } from "../../lib/api";
import { chooseManager, MANAGER_HEADER, resetManagerChoice, shownManager } from "../../lib/manager-choice";
import { setRoster } from "../../lib/managers";
import { dropToastsSaying, Toasts } from "../../ui/atoms";
import { ListPane } from "./KBList";
import { known, listKey, lists, remember, searches, searchKey } from "./cache";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const A = "assistant";
const B = "other-assistant";
const TOKEN = "test-session";
const project = (id: string, name: string) => ({ kind: "projects", id, name, relevance: 1, extra: "short \xB7 active" });
const alpha = project("alpha", "Alpha");
const other = project("alpha", "Other Alpha");
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const deferred = () => {
  let resolve!: () => void;
  const result = new Promise<void>((done) => { resolve = done; });
  return { result, resolve };
};

let host: HTMLDivElement;
let root: Root;
let projects: Record<string, ReturnType<typeof project>[]>;
let restoreStatus: number;
let hubDefault: string;
let deleteGate: ReturnType<typeof deferred> | undefined;
let restoreGate: ReturnType<typeof deferred> | undefined;
let failReadsFor: string | undefined;
let searchStatus: number;
let deleteStatus: number;
let rosterStatus: number;
let betaGate: ReturnType<typeof deferred> | undefined;
const calls: { method: string; path: string; manager: string | null; authorization: string | null }[] = [];
const writes = () => calls.filter(({ method }) => method !== "GET");
const hit = (entry: ReturnType<typeof project>) => ({ entry, count: 1 });
const deletedText = (name: string) => t("knowledge-kblist.deleted", { name });

beforeEach(() => {
  setRoster(null);
  resetManagerChoice();
  setToken(TOKEN);
  lists.clear();
  searches.clear();
  calls.length = 0;
  projects = { [A]: [alpha, project("beta", "Beta")], [B]: [other] };
  restoreStatus = 200;
  hubDefault = A;
  deleteGate = restoreGate = undefined;
  failReadsFor = undefined;
  searchStatus = deleteStatus = 200;
  rosterStatus = 404;
  betaGate = undefined;
  vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
    const path = new URL(url, "http://hub.example").pathname.replace(/^\/api\/v1/, "");
    const method = init?.method ?? "GET";
    const headers = new Headers(init?.headers);
    const manager = headers.get(MANAGER_HEADER);
    calls.push({ method, path, manager, authorization: headers.get("Authorization") });
    const receiver = manager ?? hubDefault;
    if (method === "GET" && path === "/managers") {
      return rosterStatus === 200 ? json({ default: hubDefault, managers: [A, B].map((id) => ({ id, name: id, online: true })) })
        : json({ error: "roster unavailable" }, rosterStatus);
    }
    if (method === "GET" && path === "/kb/projects") {
      return receiver === failReadsFor ? json({ error: "offline" }, 503) : json({ items: projects[receiver], tags: [] });
    }
    if (method === "GET" && ["/kb/docs", "/kb/meetings", "/kb/recordings"].includes(path)) {
      const kind = path.split("/").at(-1)!;
      return json({ items: [{ kind, id: "shared-entry", name: `${receiver} ${kind}`, relevance: 1, recording_kind: "day" }], tags: [] });
    }
    if (method === "GET" && path === "/kb-search") {
      return searchStatus === 200 ? json({ results: [] }) : json({ error: "search unavailable" }, searchStatus);
    }
    if (method === "DELETE" && path.startsWith("/kb/projects/")) {
      const slug = path.split("/").at(-1);
      if (slug === "beta") await betaGate?.result;
      else if (receiver === B) {
        await deleteGate?.result;
        if (deleteStatus !== 200) return json({ error: "delete unavailable" }, deleteStatus);
      }
      const entry = projects[receiver].find((p) => p.id === slug);
      if (!entry) return json({ error: "not found" }, 404);
      projects[receiver] = projects[receiver].filter((p) => p !== entry);
      return json({ id: `${slug}-1` });
    }
    if (method === "POST" && path === "/kb-trash/alpha-1/restore") {
      await restoreGate?.result;
      if (restoreStatus !== 200 || projects[receiver].some((p) => p.id === "alpha")) return json({ error: "conflict" }, 409);
      projects[receiver] = [receiver === A ? alpha : other, ...projects[receiver]];
      return json({ id: "alpha-1" });
    }
    return json({ error: "unexpected" }, 500);
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  for (const name of [alpha.name, other.name, "Beta"]) dropToastsSaying(deletedText(name));
  host.remove();
  document.body.innerHTML = "";
  vi.unstubAllGlobals();
  lists.clear();
  searches.clear();
});

const row = (name: string) => [...host.querySelectorAll<HTMLAnchorElement>("a")].find((a) =>
  [...a.querySelectorAll("span")].some((span) => span.textContent === name));
const menuItem = (label: string) => [...document.body.querySelectorAll<HTMLElement>('[role="menuitem"]')].find((b) => b.textContent?.includes(label));
const flush = () => act(async () => { for (let i = 0; i < 10; i++) await Promise.resolve(); });
const undo = (name: string) => [...document.body.querySelectorAll<HTMLButtonElement>('[aria-live="polite"] button')].find((el) => el.textContent?.trim() === t("knowledge-kblist.undo") && el.parentElement?.firstElementChild?.nextElementSibling?.textContent === deletedText(name))!;
const clickUndo = async (name: string) => {
  const action = undo(name);
  expect(action).toBeTruthy();
  await act(async () => action.click());
  await flush();
};

async function show(
  manager: string | null = null,
  kind: "projects" | "docs" | "meetings" = "projects",
  selected?: { kind: string; id: string },
) {
  await act(async () => {
    chooseManager(manager);
    root.render(<>
      <ListPane key={shownManager()} kind={kind} selected={selected} detailOpen={false} reloadKey={0} onToggleSidebar={() => {}} onOpen={() => {}} />
      <Toasts />
    </>);
  });
  await flush();
}

function enableRoster() {
  setRoster({ default: A, managers: [A, B].map((id) => ({ id, name: id, online: true })) });
}

const dialogButton = (label: string) => [...document.body.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')].find((b) => b.textContent?.trim() === label)!;
const confirmButton = () => dialogButton(t("knowledge-kblist.delete"));

async function openDelete(name: string) {
  expect(row(name)).toBeTruthy();
  const before = writes().length;
  await act(async () => { row(name)!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 40, clientY: 40 })); });
  await act(async () => menuItem(t("knowledge-kblist.delete"))!.click());
  expect(document.body.textContent).toContain(t("knowledge-kblist.delete_title"));
  expect(writes()).toHaveLength(before);
}

async function deleteAlpha(name = "Alpha") {
  await openDelete(name);
  await act(async () => confirmButton().click());
  await flush();
}

const expectedWrite = (method: string, manager: string | null, token = TOKEN) => ({
  method, path: method === "DELETE" ? "/kb/projects/alpha" : "/kb-trash/alpha-1/restore", manager, authorization: `Bearer ${token}`,
});

describe("deleting a project from the knowledge list", () => {
  it.each([false, true])("uses an explicit assistant only when the default is known from the hub (roster: %s)", async (roster) => {
    if (roster) setRoster({ default: A, managers: [{ id: A, name: A, online: true }] });
    await show();
    await deleteAlpha();
    expect(row("Alpha")).toBeUndefined();
    expect(row("Beta")).toBeTruthy();
    expect(lists.get(listKey("projects"))?.items?.map((x) => x.id)).toEqual(["beta"]);
    await clickUndo("Alpha");
    expect(writes()).toEqual([expectedWrite("DELETE", roster ? A : null), expectedWrite("POST", roster ? A : null)]);
    expect(row("Alpha")).toBeTruthy();
  });

  it("opens the project context menu from the keyboard", async () => {
    await show();
    expect(row("Alpha")?.getAttribute("aria-haspopup")).toBe("menu");
    await act(async () => { row("Alpha")!.dispatchEvent(new KeyboardEvent("keydown", { key: "F10", shiftKey: true, bubbles: true })); });
    expect(menuItem(t("knowledge-kblist.delete"))).toBeTruthy();
  });

  it("keeps the conflict feedback when a newer project took the name", async () => {
    restoreStatus = 409;
    await show();
    await deleteAlpha();
    await clickUndo("Alpha");
    expect(document.body.textContent).toContain(t("knowledge-kblist.restore_conflict", { name: "Alpha" }));
    expect(row("Alpha")).toBeUndefined();
  });

  it("routes Undo to the original assistant after switching to the default", async () => {
    enableRoster();
    await show(B);
    await deleteAlpha(other.name);
    await show();
    const defaultReads = calls.length;
    const action = undo(other.name);
    expect(action).toBeTruthy();
    await act(async () => { action.click(); action.click(); });
    await flush();
    expect(writes()).toEqual([expectedWrite("DELETE", B), expectedWrite("POST", B)]);
    expect(calls.slice(defaultReads).filter((c) => c.method === "GET")).toEqual([]);
    expect(row(alpha.name)).toBeTruthy();
    await show(B);
    expect(row(other.name)).toBeTruthy();
  });

  it("keeps the default assistant's same-slug row even when its next read fails", async () => {
    enableRoster();
    await show();
    searches.set(searchKey("alpha"), [hit(alpha)]);
    await show(B);
    remember([other]);
    await deleteAlpha(other.name);
    expect(known("projects", "alpha")).toBeUndefined();
    failReadsFor = A;
    await show();
    expect(lists.get(listKey("projects"))?.items?.[0]).toEqual(alpha);
    expect(known("projects", "alpha")).toEqual(alpha);
    expect(searches.get(searchKey("alpha"))).toEqual([hit(alpha)]);
    expect(row(alpha.name)).toBeTruthy();
  });

  it.each(["sign out", "replace", "return to the same token", "re-pair with the same token"])("retires an unused Undo when credentials %s", async (event) => {
    enableRoster();
    await show(B);
    await deleteAlpha(other.name);
    const action = undo(other.name);
    expect(action).toBeTruthy();
    await act(async () => {
      if (event === "re-pair with the same token") setPairedToken(TOKEN);
      else {
        setToken(event === "replace" ? "next-session" : "");
        if (event === "return to the same token") setToken(TOKEN);
      }
    });
    await flush();
    expect(undo(other.name)).toBeUndefined();
    expect(document.body.textContent).not.toContain(deletedText(other.name));
    await act(async () => action.click());
    expect(writes()).toEqual([expectedWrite("DELETE", B)]);
  });

  it("removes the old project name and Undo after a same-document Hub 401", async () => {
    enableRoster();
    await show(B);
    await deleteAlpha(other.name);
    const on401 = vi.fn(() => setToken(""));
    const before = handleUnauthorized(on401);
    searchStatus = 401;
    try {
      await act(async () => expect(api("/kb-search")).rejects.toMatchObject({ status: 401 }));
      expect(on401).toHaveBeenCalledWith("http_401");
      expect(undo(other.name)).toBeUndefined();
      expect(document.body.textContent).not.toContain(deletedText(other.name));
    } finally {
      handleUnauthorized(before);
    }
  });

  it("pins both writes when the Hub default changed but the browser still sees a singleton roster", async () => {
    setRoster({ default: A, managers: [{ id: A, name: A, online: true }] });
    await show();
    hubDefault = B;
    await deleteAlpha();
    expect(row(other.name)).toBeUndefined();
    await clickUndo(alpha.name);
    expect(row(alpha.name)).toBeTruthy();
    expect(writes()).toEqual([expectedWrite("DELETE", A), expectedWrite("POST", A)]);
    expect(projects[B]).toEqual([other]);
  });

  it.each([200, 503])("never sends an unstamped write when the roster is unconfirmed (%s)", async (status) => {
    await show();
    hubDefault = B;
    rosterStatus = status;
    await deleteAlpha();
    expect(calls.some(({ path }) => path === "/managers")).toBe(true);
    expect(writes()).toEqual([]);
    expect(projects[B]).toEqual([other]);
    if (status === 200) expect(row(other.name)).toBeTruthy();
    else expect(document.body.textContent).toContain("roster unavailable");
  });

  it.each([200, 503])("preserves a newer dialog and its own pending write after an older delete returns %s", async (status) => {
    enableRoster();
    projects[B].push(project("beta", "Beta"));
    deleteGate = deferred();
    betaGate = deferred();
    deleteStatus = status;
    await show(B);
    await deleteAlpha(other.name);
    await act(async () => dialogButton(t("common.cancel")).click());
    await openDelete("Beta");
    expect(confirmButton().disabled).toBe(false);
    await act(async () => confirmButton().click());
    expect(confirmButton().disabled).toBe(true);
    await act(async () => deleteGate!.resolve());
    expect(document.body.querySelector('[role="dialog"]')?.textContent).toContain("Beta");
    expect(confirmButton().disabled).toBe(true);
    await act(async () => betaGate!.resolve());
    expect(writes().map(({ path }) => path)).toEqual(["/kb/projects/alpha", "/kb/projects/beta"]);
  });

  it.each([200, 409])("reports an Undo result with the original assistant after a switch (%s)", async (status) => {
    enableRoster();
    restoreGate = deferred();
    restoreStatus = status;
    await show(B);
    await deleteAlpha(other.name);
    await show();
    await clickUndo(other.name);
    await show(B);
    await act(async () => restoreGate!.resolve());
    const message = t(status === 409 ? "knowledge-kblist.restore_conflict" : "knowledge-kblist.restored", { name: other.name });
    expect(document.body.textContent).toContain(`${B}: ${message}`);
  });

  it.each([200, 409])("labels late Undo results when only the original assistant ID is known (%s)", async (status) => {
    const name = `Unlisted project ${status}`;
    projects[B] = [{ ...other, name }];
    restoreGate = deferred();
    restoreStatus = status;
    await show(B);
    await deleteAlpha(name);
    await show();
    await clickUndo(name);
    await act(async () => restoreGate!.resolve());
    const result = t(status === 409 ? "knowledge-kblist.restore_conflict" : "knowledge-kblist.restored", { name });
    expect(document.body.textContent).toContain(`${B}: ${result}`);
  });

  it.each([
    [200, "sign-out"], [409, "sign-out"], [200, "401"], [409, "401"],
    [200, "new credential"], [409, "new credential"],
  ] as const)("removes an already-visible Undo result after credential retirement (%s, %s)", async (status, retire) => {
    const name = `Retired project ${status} ${retire}`;
    projects[B] = [{ ...other, name }];
    restoreStatus = status;
    enableRoster();
    await show(B);
    await deleteAlpha(name);
    await clickUndo(name);
    const message = t(status === 409 ? "knowledge-kblist.restore_conflict" : "knowledge-kblist.restored", { name });
    const result = `${B}: ${message}`;
    expect(document.querySelector('[aria-live="polite"]')?.textContent).toContain(result);
    if (retire === "401") {
      const before = handleUnauthorized(() => setToken(""));
      searchStatus = 401;
      try {
        await act(async () => expect(api("/kb-search")).rejects.toMatchObject({ status: 401 }));
      } finally {
        handleUnauthorized(before);
      }
    } else {
      await act(async () => setToken(retire === "sign-out" ? "" : "replacement-session"));
    }
    expect(document.body.textContent).not.toContain(result);
    expect(document.querySelector('[aria-live="polite"]')?.textContent).not.toContain(name);
  });

  it.each(["docs", "meetings"] as const)("uses the same assistant for cached %s and all its reads with a stale default", async (kind) => {
    enableRoster();
    hubDefault = B;
    await show(null, kind);
    const paths = kind === "meetings" ? ["/kb/meetings", "/kb/recordings"] : ["/kb/docs"];
    expect(calls.filter(({ path }) => paths.includes(path)).map(({ path, manager }) => [path, manager]))
      .toEqual(paths.map((path) => [path, A]));
    expect(lists.get(listKey(kind))?.items?.length).toBeGreaterThan(0);
    expect(lists.get(listKey(kind))?.items?.every(({ name }) => name.startsWith(`${A} `))).toBe(true);
    expect(known(kind, "shared-entry")?.name).toBe(`${A} ${kind}`);
  });

  it.each([200, 404, 503])("only reads without an assistant header when the signed-in Hub confirms legacy compatibility (%s)", async (status) => {
    hubDefault = B;
    rosterStatus = status;
    await show(null, "docs");
    expect(calls.some(({ path }) => path === "/managers")).toBe(true);
    const reads = calls.filter(({ path }) => path === "/kb/docs");
    if (status === 503) {
      expect(reads).toEqual([]);
      expect(host.textContent).toContain("roster unavailable");
    } else {
      expect(reads.map(({ manager }) => manager)).toEqual([status === 200 ? B : null]);
      expect(lists.get(listKey("docs"))?.items?.[0]?.name).toBe(`${B} docs`);
    }
  });

  it("shows a failed refresh rather than the search's pre-Undo empty results", async () => {
    enableRoster();
    await show();
    const otherKey = searchKey("alpha");
    searches.set(otherKey, [hit(alpha)]);
    await show(B);
    await deleteAlpha(other.name);
    const input = host.querySelector("input")!;
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      setter.call(input, "alpha");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => { await new Promise((done) => setTimeout(done, 340)); });
    expect(searches.get(searchKey("alpha"))).toEqual([]);
    const empty = t("knowledge-kblist.no_results", { query: "alpha" });
    expect(host.textContent).toContain(empty);
    searchStatus = 503;
    await clickUndo(other.name);
    expect(host.textContent).not.toContain(empty);
    await act(async () => { await new Promise((done) => setTimeout(done, 340)); });
    expect(host.textContent).toContain("search unavailable");
    expect(searches.get(otherKey)).toEqual([hit(alpha)]);
  });

  it("settles two overlapping same-slug deletes independently, even when the default changes", async () => {
    enableRoster();
    deleteGate = deferred();
    await show(B);
    await deleteAlpha(other.name);
    await show();
    await deleteAlpha();
    await act(async () => deleteGate!.resolve());
    expect(row(alpha.name)).toBeUndefined();
    expect(row(other.name)).toBeUndefined();
    hubDefault = B;
    await act(async () => setRoster({ default: B, managers: [A, B].map((id) => ({ id, name: id, online: true })) }));
    await show();
    await clickUndo(alpha.name);
    await clickUndo(other.name);
    expect(writes()).toEqual([
      expectedWrite("DELETE", B), expectedWrite("DELETE", A), expectedWrite("POST", A), expectedWrite("POST", B),
    ]);
    expect(row(other.name)).toBeTruthy();
    await show(A);
    expect(row(alpha.name)).toBeTruthy();
  });

  it("refreshes the original assistant if it is reopened before Undo answers", async () => {
    enableRoster();
    restoreGate = deferred();
    await show(B);
    await deleteAlpha(other.name);
    await show();
    await clickUndo(other.name);
    await show(B);
    expect(row(other.name)).toBeUndefined();
    await act(async () => restoreGate!.resolve());
    await flush();
    expect(row(other.name)).toBeTruthy();
  });

  it("cannot use an unstamped Undo once that hub advertises a different default", async () => {
    await show();
    await deleteAlpha();
    hubDefault = B;
    await act(async () => setRoster({ default: B, managers: [{ id: B, name: B, online: true }] }));
    await show();
    await clickUndo(alpha.name);
    expect(writes()).toEqual([expectedWrite("DELETE", null)]);
    expect(row(other.name)).toBeTruthy();
  });

  it("does not offer Undo or evict new-session data when a late delete answers after re-pairing", async () => {
    enableRoster();
    deleteGate = deferred();
    await show(B);
    await deleteAlpha(other.name);
    await act(async () => setToken("next-session"));
    const replacement = project("alpha", "New session Alpha");
    lists.set(listKey("projects"), { items: [replacement] });
    remember([replacement]);
    await act(async () => deleteGate!.resolve());
    expect(undo(other.name)).toBeUndefined();
    expect(lists.get(listKey("projects"))?.items).toEqual([replacement]);
    expect(known("projects", "alpha")).toEqual(replacement);
  });

  it("does not invalidate a later credential's cache when an already-sent Undo answers", async () => {
    enableRoster();
    restoreGate = deferred();
    await show(B);
    await deleteAlpha(other.name);
    await clickUndo(other.name);
    await act(async () => setToken("next-session"));
    const list = { items: [project("alpha", "New session Alpha")] };
    lists.set(listKey("projects"), list);
    await act(async () => restoreGate!.resolve());
    expect(writes()).toEqual([expectedWrite("DELETE", B), expectedWrite("POST", B)]);
    expect(lists.get(listKey("projects"))).toBe(list);
  });

  it("preserves the write target through a seeded sequence of switches, deletes, undos and re-pairing", async () => {
    enableRoster();
    let seed = 0x6d6497b9;
    let selected = A;
    let generation = 0;
    const live = new Set([A, B]);
    const pending = new Map<string, number>();
    const expected: ReturnType<typeof expectedWrite>[] = [];
    const taken = [0, 0, 0, 0];
    await show();
    for (let step = 0; step < 64; step++) {
      seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0;
      const action = seed >>> 30;
      const target = (seed & 0x20000000) ? B : A;
      const name = target === A ? alpha.name : other.name;
      const token = generation % 2 ? "next-session" : TOKEN;
      if (action === 0) {
        selected = target;
        await show(selected);
      } else if (action === 1) {
        selected = target;
        await show(selected);
        if (!live.has(target)) continue;
        await deleteAlpha(name);
        live.delete(target);
        pending.set(target, generation);
        expected.push(expectedWrite("DELETE", target, token));
      } else if (action === 2) {
        if (!pending.has(target)) continue;
        if (pending.get(target) === generation) {
          await clickUndo(name);
          live.add(target);
          expected.push(expectedWrite("POST", target, token));
        } else {
          expect(undo(name)).toBeUndefined();
        }
        pending.delete(target);
      } else {
        generation++;
        await act(async () => setToken(generation % 2 ? "next-session" : TOKEN));
        await flush();
      }
      taken[action]++;
      expect(writes(), `write log at step ${step}`).toEqual(expected);
      expect(Boolean(row(selected === A ? alpha.name : other.name)), `visible row at step ${step}`).toBe(live.has(selected));
    }
    expect(taken.every((count) => count >= 3)).toBe(true);
    expect(expected.filter(({ method }) => method === "POST").length).toBeGreaterThan(0);
  });

  it("navigates away from the open deleted project even if Cancel closed the dialog while DELETE was pending", async () => {
    enableRoster();
    deleteGate = deferred();
    window.history.replaceState({}, "", "/kb/projects/alpha");
    await show(B, "projects", { kind: "projects", id: "alpha" });
    await deleteAlpha(other.name);
    await act(async () => dialogButton(t("common.cancel")).click());
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();
    expect(window.location.pathname).toBe("/kb/projects/alpha");
    await act(async () => deleteGate!.resolve());
    await flush();
    expect(window.location.pathname).toBe("/kb/projects");
  });

  it("does not navigate when another project or assistant is selected before a cancelled-dialog DELETE settles", async () => {
    enableRoster();
    projects[B].push(project("beta", "Beta"));
    deleteGate = deferred();
    window.history.replaceState({}, "", "/kb/projects/alpha");
    await show(B, "projects", { kind: "projects", id: "alpha" });
    await deleteAlpha(other.name);
    await act(async () => dialogButton(t("common.cancel")).click());
    window.history.replaceState({}, "", "/kb/projects/beta");
    await show(B, "projects", { kind: "projects", id: "beta" });
    await act(async () => deleteGate!.resolve());
    await flush();
    expect(window.location.pathname).toBe("/kb/projects/beta");

    // Switching to another assistant that also has an open project with the same slug must not navigate away.
    projects[B] = [other];
    deleteGate = deferred();
    window.history.replaceState({}, "", "/kb/projects/alpha");
    await act(async () => {
      chooseManager(B);
      root.render(<>
        <ListPane kind="projects" selected={{ kind: "projects", id: "alpha" }} detailOpen={false} reloadKey={0} onToggleSidebar={() => {}} onOpen={() => {}} />
        <Toasts />
      </>);
    });
    await flush();
    await deleteAlpha(other.name);
    await act(async () => dialogButton(t("common.cancel")).click());
    await act(async () => {
      chooseManager(null);
      root.render(<>
        <ListPane kind="projects" selected={{ kind: "projects", id: "alpha" }} detailOpen={false} reloadKey={0} onToggleSidebar={() => {}} onOpen={() => {}} />
        <Toasts />
      </>);
    });
    await flush();
    await act(async () => deleteGate!.resolve());
    await flush();
    expect(window.location.pathname).toBe("/kb/projects/alpha");
  });
});
