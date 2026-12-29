// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import type { MapNode } from "../../lib/kb-map";
import type { TreeEntry } from "../../lib/kb-tree";
import { chooseManager, MANAGER_HEADER, resetManagerChoice, setRosterDefault, settleRosterDefault } from "../../lib/manager-choice";
import { createPrng } from "../../test/mbt-engine";
import { Toasts } from "../../ui/atoms";
import { captureProjectScope, moveProject, nodeMenu, ProjectHome, putProject, saveMilestone, useMilestoneControl, useTreeData, type TreeData } from "./ProjectTree";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface Flight {
  id: number;
  url: string;
  method: string;
  body: Record<string, unknown> | null;
  managerHeader: string | null;
  owner: string;
  aborted: boolean;
  settled: boolean;
  resolve: (r: Response) => void;
  reject: (e: unknown) => void;
}

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

let host: HTMLDivElement;
let root: Root;
let flights: Flight[];
let nextId = 0;

function installFetch(abortRejectsOdd = false) {
  flights = [];
  nextId = 0;
  vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    const method = init?.method ?? "GET";
    const body = typeof init?.body === "string" ? (JSON.parse(init.body) as Record<string, unknown>) : null;
    const managerHeader = new Headers(init?.headers).get(MANAGER_HEADER);
    return new Promise<Response>((resolve, reject) => {
      const entry: Flight = {
        id: ++nextId,
        url,
        method,
        body,
        managerHeader,
        owner: credentialOwner(),
        aborted: false,
        settled: false,
        resolve: (r) => { entry.settled = true; resolve(r); },
        reject: (e) => { entry.settled = true; reject(e); },
      };
      init?.signal?.addEventListener("abort", () => {
        entry.aborted = true;
        if (abortRejectsOdd && entry.id % 2 === 1 && !entry.settled) {
          entry.reject(new DOMException("aborted", "AbortError"));
        }
      }, { once: true });
      flights.push(entry);
    });
  }));
}

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => { await Promise.resolve(); });
  }
};

const undoButtons = () => [...document.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.textContent === "Undo");
const latestUndo = () => undoButtons().at(-1);

function makeProject(id: string, name: string, extra: Partial<TreeEntry> = {}): TreeEntry {
  return { kind: "projects", id, name, relevance: 0, extra: "short · active", ...extra };
}

function makeNode(project: TreeEntry): MapNode {
  return { id: `project:${project.id}`, kind: "project", label: project.name, project, x: 0, y: 0, r: 20, children: [] } as unknown as MapNode;
}

function yesterdayPrefix(): string {
  const now = new Date();
  const y = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 1);
  return `${y.getFullYear()}-${String(y.getMonth() + 1).padStart(2, "0")}-${String(y.getDate()).padStart(2, "0")}`;
}

beforeAll(() => initI18n("en"));
afterAll(() => initI18n("zh-Hans"));

beforeEach(() => {
  resetManagerChoice();
  setToken("pt-owner-a");
  installFetch(false);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setToken("");
  resetManagerChoice();
  vi.unstubAllGlobals();
});

describe("ProjectTree lifecycle and cross-scope fencing", () => {
  it("clears previous project detail immediately on project switch and ignores late/aborted responses", async () => {
    const projA = makeProject("proj-a", "Alpha");
    const projB = makeProject("proj-b", "Beta");
    const data: TreeData = {
      list: [projA, projB],
      parents: new Map(),
      error: "",
      refresh: vi.fn(),
      place: vi.fn(),
    };

    await act(async () => {
      root.render(
        <ProjectHome
          node={makeNode(projA)}
          data={data}
          onOpen={() => {}}
          onMenu={() => {}}
          milestoneAsk={0}
        />,
      );
    });
    expect(flights).toHaveLength(1);
    const day = yesterdayPrefix();
    await act(async () => {
      flights[0]!.resolve(json({
        detail: { kind: "projects", id: "proj-a", path: "", log: [`- ${day} 10:00 · Persona · Alpha secret note`] },
        tree: {
          ancestors: [],
          children: [],
          parent_locked: true,
          milestones: [{ id: "ms-a", title: "Alpha Milestone", state: "open" }],
          depth: 1,
        },
      }));
    });
    await flush();
    expect(host.textContent).toContain("Alpha Milestone");
    expect(host.textContent).toContain("Alpha secret note");

    // Switch to Project B while its detail request is still in flight.
    await act(async () => {
      root.render(
        <ProjectHome
          node={makeNode(projB)}
          data={data}
          onOpen={() => {}}
          onMenu={() => {}}
          milestoneAsk={0}
        />,
      );
    });
    // Project A's milestones, locked pill, and yesterday notes must NEVER bleed into Project B.
    expect(host.textContent).not.toContain("Alpha Milestone");
    expect(host.textContent).not.toContain("Alpha secret note");

    // Even if Project B's fetch fails, Project A's milestones must stay absent.
    expect(flights).toHaveLength(2);
    await act(async () => {
      flights[1]!.resolve(json({ error: "Unavailable" }, 500));
    });
    await flush();
    expect(host.textContent).not.toContain("Alpha Milestone");
    expect(host.textContent).toContain("Unavailable");
  });

  it("resets useTreeData on credential owner switch and drops late Hub A responses", async () => {
    let latest: TreeData | null = null;
    function Harness() {
      latest = useTreeData(true, 0);
      return <div data-count={latest.list?.length ?? -1}>{latest.list?.map((e) => e.name).join(",") ?? "loading"}</div>;
    }

    await act(async () => root.render(<Harness />));
    expect(flights).toHaveLength(1);
    const flightA = flights[0]!;

    // Switch hubs before Hub A's /kb/projects response settles.
    await act(async () => setToken("pt-owner-b"));
    expect(flightA.aborted).toBe(true);
    expect(flights).toHaveLength(2);
    const flightB = flights[1]!;

    // Late Hub A response (even on a transport that ignores abort) must never populate Hub B.
    await act(async () => {
      flightA.resolve(json({ items: [makeProject("a1", "HubAProject")] }));
    });
    await flush();
    expect(host.textContent).not.toContain("HubAProject");
    expect(latest!.list).toBeNull();

    await act(async () => {
      flightB.resolve(json({ items: [makeProject("b1", "HubBProject")] }));
    });
    await flush();
    expect(host.textContent).toContain("HubBProject");
  });

  it("deduplicates concurrent moveProject calls and blocks cross-owner Undo writes", async () => {
    const projA = makeProject("proj-a", "Alpha");
    const projB = makeProject("proj-b", "Beta");
    const refresh = vi.fn();
    const place = vi.fn();
    const data: TreeData = {
      list: [projA, projB],
      parents: new Map(),
      error: "",
      refresh,
      place,
    };

    await act(async () => root.render(<Toasts />));

    // Fire two concurrent moveProject calls for the same project before the first settles.
    const p1 = moveProject(data, "proj-a", "proj-b");
    const p2 = moveProject(data, "proj-a", "proj-b");
    expect(flights.filter((f) => f.method === "PUT")).toHaveLength(1);

    await act(async () => {
      flights[0]!.resolve(json({ id: "proj-a", undo: { parent: "" } }));
      await Promise.all([p1, p2]);
    });
    await flush();
    expect(refresh).toHaveBeenCalledTimes(1);

    // Switch hubs, then click the stale Undo toast from Hub A: must NOT send a PUT to Hub B.
    await act(async () => setToken("pt-owner-b"));
    const undoBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === "Undo");
    expect(undoBtn).toBeTruthy();
    await act(async () => undoBtn!.click());
    await flush();
    expect(flights.filter((f) => f.method === "PUT")).toHaveLength(1);

    // Same for saveMilestone Undo toast across hub switch.
    const msPromise = saveMilestone(data, "proj-a", { milestone: { title: "M", target: "", state: "open" } }, "Milestone added");
    expect(flights.filter((f) => f.method === "PUT")).toHaveLength(2);
    await act(async () => {
      flights[1]!.resolve(json({ id: "proj-a", undo: { milestones: [] } }));
      await msPromise;
    });
    await flush();

    await act(async () => setToken("pt-owner-c"));
    const undoButtons = [...document.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.textContent === "Undo");
    for (const btn of undoButtons) {
      await act(async () => btn.click());
    }
    await flush();
    expect(flights.filter((f) => f.method === "PUT")).toHaveLength(2);
  });

  it("seeded MBT: fences ProjectHome details, tree reads, moves, and milestones across project/owner switches and unmount", async () => {
    installFetch(true);
    const day = yesterdayPrefix();
    const projIds = ["p1", "p2", "p3"] as const;

    const stats = {
      projectSwitches: 0,
      ownerSwitches: 0,
      unmounts: 0,
      movesAttempted: 0,
      moveDupsBlocked: 0,
      detailCurrentResolved: 0,
      detailStaleSettled: 0,
      treeCurrentResolved: 0,
      treeStaleSettled: 0,
      abortedFlights: 0,
      crossOwnerRefreshes: 0,
    };

    for (const seed of [13, 37, 73, 101]) {
      const rng = createPrng(seed);
      flights = [];
      nextId = 0;
      const ownerTag = new Map<string, string>();
      let ownerIdx = 0;
      let mounted = true;
      let activeProj: (typeof projIds)[number] = "p1";

      const switchOwner = async () => {
        ownerIdx++;
        const tag = `o${seed}_${ownerIdx}`;
        await act(async () => setToken(`mbt-pt-${tag}`));
        ownerTag.set(credentialOwner(), tag);
      };

      const makeEntries = (tag: string): TreeEntry[] =>
        projIds.map((id) => makeProject(id, `${tag}:${id}`));

      function PanelHarness({ projId }: { projId: string }) {
        const tree = useTreeData(true, 0);
        const ctrl = useMilestoneControl();
        const list = tree.list ?? makeEntries(ownerTag.get(credentialOwner()) ?? "init");
        const entry = list.find((x) => x.id === projId) ?? makeProject(projId, projId);
        return (
          <div data-tree-loaded={tree.list ? tree.list.map((x) => x.name).join(",") : ""}>
            <ProjectHome
              node={makeNode(entry)}
              data={tree}
              onOpen={() => {}}
              onMenu={() => {}}
              milestoneAsk={0}
              milestoneControl={ctrl}
            />
          </div>
        );
      }

      const renderApp = async () => {
        await act(async () => {
          root.render(mounted ? <><PanelHarness projId={activeProj} /><Toasts /></> : null);
        });
      };

      await switchOwner();
      await renderApp();

      for (let step = 0; step < 60; step++) {
        const curOwner = credentialOwner();
        const curTag = ownerTag.get(curOwner)!;
        const pending = flights.filter((f) => !f.settled);

        if (mounted) {
          const homeEl = host.querySelector<HTMLElement>("[data-project-home]");
          const homeText = homeEl?.textContent ?? "";
          // Invariant 1: any rendered milestone or yesterday note MUST match both active owner and active project.
          const msMatch = homeText.match(/MS\[([^|\]]+)\|([^\]]+)\]/);
          if (msMatch) {
            expect(msMatch[1]).toBe(curTag);
            expect(msMatch[2]).toBe(activeProj);
          }
          const noteMatch = homeText.match(/NOTE\[([^|\]]+)\|([^\]]+)\]/);
          if (noteMatch) {
            expect(noteMatch[1]).toBe(curTag);
            expect(noteMatch[2]).toBe(activeProj);
          }
          // Invariant 2: any loaded tree list belongs strictly to the active owner.
          const loadedNames = host.querySelector<HTMLElement>("[data-tree-loaded]")?.dataset.treeLoaded ?? "";
          if (loadedNames) {
            for (const part of loadedNames.split(",")) {
              expect(part.startsWith(`${curTag}:`)).toBe(true);
            }
          }
        }

        const roll = rng.int(100);
        if (mounted && roll < 22) {
          activeProj = rng.pick(projIds.filter((id) => id !== activeProj));
          stats.projectSwitches++;
          await renderApp();
        } else if (roll < 38) {
          await switchOwner();
          stats.ownerSwitches++;
        } else if (roll < 48) {
          mounted = !mounted;
          if (!mounted) stats.unmounts++;
          await renderApp();
        } else if (mounted && roll < 62) {
          const target = rng.pick(projIds.filter((id) => id !== activeProj));
          const moveOwner = curOwner;
          const moveData: TreeData = {
            list: makeEntries(curTag),
            parents: new Map(),
            error: "",
            refresh: () => {
              if (credentialOwner() !== moveOwner) stats.crossOwnerRefreshes++;
            },
            place: () => {},
          };
          const putsBefore = flights.filter((f) => f.method === "PUT").length;
          void moveProject(moveData, activeProj, target);
          void moveProject(moveData, activeProj, target);
          const putsAfter = flights.filter((f) => f.method === "PUT").length;
          expect(putsAfter - putsBefore).toBeLessThanOrEqual(1);
          if (putsAfter - putsBefore === 1) stats.movesAttempted++;
          else stats.moveDupsBlocked++;
        } else if (pending.length > 0) {
          const flight = rng.pick(pending);
          const fTag = ownerTag.get(flight.owner) ?? "unk";
          const isTreeGet = flight.method === "GET" && flight.url.endsWith("/kb/projects");
          const isDetailGet = flight.method === "GET" && flight.url.includes("/kb/projects/");
          const projMatch = flight.url.match(/\/kb\/projects\/([^/?]+)$/);
          const fProj = projMatch?.[1] ?? "";
          const sameOwner = flight.owner === curOwner;
          const ok = rng.bool(0.75);

          await act(async () => {
            if (!ok) {
              flight.resolve(json({ error: `err-${flight.id}` }, 500));
            } else if (isTreeGet) {
              flight.resolve(json({ items: makeEntries(fTag) }));
            } else if (isDetailGet) {
              flight.resolve(json({
                detail: { kind: "projects", id: fProj, path: "", log: [`- ${day} 10:00 · Persona · NOTE[${fTag}|${fProj}]`] },
                tree: {
                  ancestors: [],
                  children: [],
                  milestones: [{ id: `m-${fProj}`, title: `MS[${fTag}|${fProj}]`, state: "open" }],
                  depth: 1,
                },
              }));
            } else {
              flight.resolve(json({ id: fProj, undo: { parent: "" } }));
            }
          });
          await flush();

          if (isTreeGet) {
            if (mounted && !flight.aborted && sameOwner) stats.treeCurrentResolved++;
            else stats.treeStaleSettled++;
          } else if (isDetailGet) {
            if (mounted && !flight.aborted && sameOwner && fProj === activeProj) stats.detailCurrentResolved++;
            else stats.detailStaleSettled++;
          }
        }
      }

      stats.abortedFlights += flights.filter((f) => f.aborted).length;
      for (const f of flights.filter((x) => !x.settled)) {
        await act(async () => f.resolve(json({ items: [], detail: { log: [] } })));
      }
      await flush();
    }

    expect(stats.crossOwnerRefreshes).toBe(0);
    expect(stats.projectSwitches).toBeGreaterThan(5);
    expect(stats.ownerSwitches).toBeGreaterThan(5);
    expect(stats.unmounts).toBeGreaterThan(2);
    expect(stats.movesAttempted).toBeGreaterThan(3);
    expect(stats.detailCurrentResolved).toBeGreaterThan(3);
    expect(stats.detailStaleSettled).toBeGreaterThan(2);
    expect(stats.treeCurrentResolved).toBeGreaterThan(3);
    expect(stats.treeStaleSettled).toBeGreaterThan(2);
    expect(stats.abortedFlights).toBeGreaterThan(3);
  });

  it("blocks moveProject Undo after switching assistants on the same hub and pins X-Persona-Manager on initial write", async () => {
    setRosterDefault("assistant");
    const shared = makeProject("proj-shared", "Shared");
    const parent = makeProject("proj-parent", "Parent");
    const refresh = vi.fn();
    const place = vi.fn();
    const data: TreeData = {
      list: [shared, parent],
      parents: new Map(),
      error: "",
      refresh,
      place,
    };

    await act(async () => root.render(<Toasts />));

    const moveDone = moveProject(data, "proj-shared", "proj-parent");
    const putsAfterMove = flights.filter((f) => f.method === "PUT");
    expect(putsAfterMove).toHaveLength(1);
    expect(putsAfterMove[0]!.managerHeader).toBe("assistant");
    expect(putsAfterMove[0]!.body).toEqual({ parent: "proj-parent" });

    await act(async () => {
      putsAfterMove[0]!.resolve(json({ id: "proj-shared", undo: { parent: "" } }));
      await moveDone;
    });
    await flush();
    expect(refresh).toHaveBeenCalledTimes(1);
    const placeCallsBeforeSwitch = place.mock.calls.length;

    // Switch to assistant B on the SAME hub (same credentialOwner), then click A's Undo toast.
    await act(async () => chooseManager("m-b"));
    const undoBtn = latestUndo();
    expect(undoBtn).toBeTruthy();
    await act(async () => undoBtn!.click());
    await flush();

    // Must send 0 PUTs to assistant B and never mutate or refresh B's tree.
    expect(flights.filter((f) => f.method === "PUT")).toHaveLength(1);
    expect(refresh).toHaveBeenCalledTimes(1);
    expect(place).toHaveBeenCalledTimes(placeCallsBeforeSwitch);
  });

  it("blocks saveMilestone Undo after switching assistants on the same hub and pins X-Persona-Manager on save", async () => {
    setRosterDefault("assistant");
    const shared = makeProject("proj-shared", "Shared");
    const refresh = vi.fn();
    const refreshDetail = vi.fn();
    const closeEditor = vi.fn();
    const data: TreeData = {
      list: [shared],
      parents: new Map(),
      error: "",
      refresh,
      place: vi.fn(),
    };

    await act(async () => root.render(<Toasts />));

    const saveDone = saveMilestone(
      data,
      "proj-shared",
      { milestone: { title: "Ship v1", target: "2026-12-31", state: "open" } },
      "Milestone added",
      closeEditor,
      refreshDetail,
    );
    const putsAfterSave = flights.filter((f) => f.method === "PUT");
    expect(putsAfterSave).toHaveLength(1);
    expect(putsAfterSave[0]!.managerHeader).toBe("assistant");

    await act(async () => {
      putsAfterSave[0]!.resolve(json({
        id: "proj-shared",
        undo: { milestones: [{ id: "m0", title: "Original", state: "open" }] },
      }));
      await saveDone;
    });
    await flush();
    expect(refresh).toHaveBeenCalledTimes(1);
    expect(refreshDetail).toHaveBeenCalledTimes(1);
    expect(closeEditor).toHaveBeenCalledTimes(1);

    // Switch to assistant B on the SAME hub, then click A's milestone Undo toast.
    await act(async () => chooseManager("m-b"));
    const undoBtn = latestUndo();
    expect(undoBtn).toBeTruthy();
    await act(async () => undoBtn!.click());
    await flush();

    // Must send 0 PUTs to assistant B and never refresh B's tree or detail.
    expect(flights.filter((f) => f.method === "PUT")).toHaveLength(1);
    expect(refresh).toHaveBeenCalledTimes(1);
    expect(refreshDetail).toHaveBeenCalledTimes(1);
  });

  it("pins confirmed assistant A header and fences late responses and Undo when hub default rotates A -> B", async () => {
    setRosterDefault("assistant");
    const shared = makeProject("proj-shared", "Shared");
    const parent = makeProject("proj-parent", "Parent");
    const refresh = vi.fn();
    const refreshDetail = vi.fn();
    const data: TreeData = {
      list: [shared, parent],
      parents: new Map(),
      error: "",
      refresh,
      place: vi.fn(),
    };

    await act(async () => root.render(<Toasts />));

    // Part 1: in-flight move started on default A locks X-Persona-Manager: assistant; default rotates A -> B mid-flight.
    const undoCountBefore = undoButtons().length;
    const inFlightMove = moveProject(data, "proj-shared", "proj-parent");
    expect(flights.filter((f) => f.method === "PUT")).toHaveLength(1);
    expect(flights[0]!.managerHeader).toBe("assistant");
    await act(async () => setRosterDefault("m-b"));
    await act(async () => {
      flights[0]!.resolve(json({ id: "proj-shared", undo: { parent: "" } }));
      await inFlightMove;
    });
    await flush();
    expect(refresh).toHaveBeenCalledTimes(0);
    expect(undoButtons()).toHaveLength(undoCountBefore);

    // Part 2: move and milestone succeed on default A, then hub rotates default A -> B before Undo is clicked.
    await act(async () => setRosterDefault("assistant"));
    const moveOk = moveProject(data, "proj-shared", "proj-parent");
    const movePut = flights.filter((f) => f.method === "PUT").at(-1)!;
    expect(movePut.managerHeader).toBe("assistant");
    await act(async () => {
      movePut.resolve(json({ id: "proj-shared", undo: { parent: "" } }));
      await moveOk;
    });
    const msOk = saveMilestone(
      data,
      "proj-shared",
      { milestone: { title: "M1", target: "", state: "open" } },
      "Milestone added",
      undefined,
      refreshDetail,
    );
    const msPut = flights.filter((f) => f.method === "PUT").at(-1)!;
    expect(msPut.managerHeader).toBe("assistant");
    await act(async () => {
      msPut.resolve(json({ id: "proj-shared", undo: { milestones: [] } }));
      await msOk;
    });
    await flush();
    const putsBeforeRotation = flights.filter((f) => f.method === "PUT").length;
    const refreshBeforeRotation = refresh.mock.calls.length;
    const detailRefreshBeforeRotation = refreshDetail.mock.calls.length;

    await act(async () => setRosterDefault("m-b"));
    const staleUndoButtons = undoButtons();
    expect(staleUndoButtons.length).toBeGreaterThanOrEqual(2);
    for (const btn of staleUndoButtons) {
      await act(async () => btn.click());
    }
    await flush();
    expect(flights.filter((f) => f.method === "PUT")).toHaveLength(putsBeforeRotation);
    expect(refresh).toHaveBeenCalledTimes(refreshBeforeRotation);
    expect(refreshDetail).toHaveBeenCalledTimes(detailRefreshBeforeRotation);
  });

  it("sends pinned X-Persona-Manager on same-assistant Undo, deduplicates double clicks, and drops late Undo responses after switch", async () => {
    setRosterDefault("assistant");
    const shared = makeProject("proj-shared", "Shared");
    const parent = makeProject("proj-parent", "Parent");
    const refresh = vi.fn();
    const refreshDetail = vi.fn();
    const place = vi.fn();
    const data: TreeData = {
      list: [shared, parent],
      parents: new Map(),
      error: "",
      refresh,
      place,
    };

    await act(async () => root.render(<Toasts />));

    // Same-assistant move Undo on A: double click sends exactly 1 PUT with locked header.
    const moveA = moveProject(data, "proj-shared", "proj-parent");
    await act(async () => {
      flights.at(-1)!.resolve(json({ id: "proj-shared", undo: { parent: "" } }));
      await moveA;
    });
    await flush();
    const undoMoveBtn = latestUndo()!;
    await act(async () => {
      undoMoveBtn.click();
      undoMoveBtn.click();
    });
    const putsAfterMoveUndo = flights.filter((f) => f.method === "PUT");
    expect(putsAfterMoveUndo).toHaveLength(2);
    expect(putsAfterMoveUndo[1]!.managerHeader).toBe("assistant");
    expect(putsAfterMoveUndo[1]!.body).toEqual({ parent: "" });
    await act(async () => {
      putsAfterMoveUndo[1]!.resolve(json({ id: "proj-shared" }));
    });
    await flush();
    expect(refresh).toHaveBeenCalledTimes(2);

    // Same-assistant milestone Undo on picked assistant B, then switch away mid-flight on a second Undo.
    await act(async () => chooseManager("m-b"));
    const msB = saveMilestone(
      data,
      "proj-shared",
      { milestone: { title: "B1", target: "", state: "open" } },
      "Milestone added",
      undefined,
      refreshDetail,
    );
    const msBPut = flights.at(-1)!;
    expect(msBPut.managerHeader).toBe("m-b");
    await act(async () => {
      msBPut.resolve(json({ id: "proj-shared", undo: { milestones: [{ id: "old-b", title: "Old B", state: "open" }] } }));
      await msB;
    });
    await flush();
    const undoMsB = [...document.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.textContent === "Undo").at(-1)!;
    await act(async () => {
      undoMsB.click();
      undoMsB.click();
    });
    const msUndoPut = flights.at(-1)!;
    expect(flights.filter((f) => f.method === "PUT")).toHaveLength(4);
    expect(msUndoPut.managerHeader).toBe("m-b");
    expect(msUndoPut.body).toEqual({ milestones: [{ id: "old-b", title: "Old B", state: "open" }] });
    await act(async () => {
      msUndoPut.resolve(json({ id: "proj-shared" }));
    });
    await flush();
    expect(refresh).toHaveBeenCalledTimes(4);
    expect(refreshDetail).toHaveBeenCalledTimes(2);

    // Switch away while move Undo PUT and milestone Undo PUT are in flight: late error/success must not touch new assistant.
    const moveB2 = moveProject(data, "proj-shared", "proj-parent");
    await act(async () => {
      flights.at(-1)!.resolve(json({ id: "proj-shared", undo: { parent: "" } }));
      await moveB2;
    });
    const msB2 = saveMilestone(
      data,
      "proj-shared",
      { milestone: { title: "B2", target: "", state: "open" } },
      "Milestone added",
      undefined,
      refreshDetail,
    );
    await act(async () => {
      flights.at(-1)!.resolve(json({ id: "proj-shared", undo: { milestones: [] } }));
      await msB2;
    });
    await flush();

    const activeUndoButtons = [...document.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.textContent === "Undo").slice(-2);
    await act(async () => {
      activeUndoButtons[0]!.click();
      activeUndoButtons[1]!.click();
    });
    const lateMoveUndo = flights.at(-2)!;
    const lateMsUndo = flights.at(-1)!;
    expect(lateMoveUndo.managerHeader).toBe("m-b");
    expect(lateMsUndo.managerHeader).toBe("m-b");

    const refreshBeforeLeave = refresh.mock.calls.length;
    const detailBeforeLeave = refreshDetail.mock.calls.length;
    const placeBeforeLeave = place.mock.calls.length;

    await act(async () => chooseManager(null));
    await act(async () => {
      lateMoveUndo.resolve(json({ error: "Late move failure" }, 500));
      lateMsUndo.resolve(json({ error: "Late milestone failure" }, 500));
    });
    await flush();

    expect(refresh).toHaveBeenCalledTimes(refreshBeforeLeave);
    expect(refreshDetail).toHaveBeenCalledTimes(detailBeforeLeave);
    expect(place).toHaveBeenCalledTimes(placeBeforeLeave);
    expect(document.body.textContent).not.toContain("Late move failure");
    expect(document.body.textContent).not.toContain("Late milestone failure");
  });

  it("omits X-Persona-Manager on legacy rosterless hubs for writes and Undo while still fencing assistant switches", async () => {
    resetManagerChoice();
    settleRosterDefault();
    const proj = makeProject("proj-legacy", "Legacy");
    const parent = makeProject("proj-parent", "Parent");
    const refresh = vi.fn();
    const refreshDetail = vi.fn();
    const data: TreeData = {
      list: [proj, parent],
      parents: new Map(),
      error: "",
      refresh,
      place: vi.fn(),
    };

    await act(async () => root.render(<Toasts />));

    const moveLegacy = moveProject(data, "proj-legacy", "proj-parent");
    expect(flights.at(-1)!.managerHeader).toBeNull();
    await act(async () => {
      flights.at(-1)!.resolve(json({ id: "proj-legacy", undo: { parent: "" } }));
      await moveLegacy;
    });
    await flush();
    const undoMove = latestUndo()!;
    await act(async () => undoMove.click());
    expect(flights.filter((f) => f.method === "PUT")).toHaveLength(2);
    expect(flights.at(-1)!.managerHeader).toBeNull();
    await act(async () => {
      flights.at(-1)!.resolve(json({ id: "proj-legacy" }));
    });
    await flush();
    expect(refresh).toHaveBeenCalledTimes(2);

    const msLegacy = saveMilestone(
      data,
      "proj-legacy",
      { milestone: { title: "Legacy MS", target: "", state: "open" } },
      "Milestone added",
      undefined,
      refreshDetail,
    );
    expect(flights.at(-1)!.managerHeader).toBeNull();
    await act(async () => {
      flights.at(-1)!.resolve(json({ id: "proj-legacy", undo: { milestones: [] } }));
      await msLegacy;
    });
    await flush();
    const undoMs = [...document.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.textContent === "Undo").at(-1)!;
    await act(async () => undoMs.click());
    expect(flights.filter((f) => f.method === "PUT")).toHaveLength(4);
    expect(flights.at(-1)!.managerHeader).toBeNull();
    await act(async () => {
      flights.at(-1)!.resolve(json({ id: "proj-legacy" }));
    });
    await flush();
    expect(refreshDetail).toHaveBeenCalledTimes(2);

    // Legacy move Undo must still be blocked if user picks another assistant or if a live roster later confirms a default.
    const moveLegacy2 = moveProject(data, "proj-legacy", "proj-parent");
    await act(async () => {
      flights.at(-1)!.resolve(json({ id: "proj-legacy", undo: { parent: "" } }));
      await moveLegacy2;
    });
    await flush();
    const putsBeforePick = flights.filter((f) => f.method === "PUT").length;
    await act(async () => chooseManager("m-b"));
    const staleUndo = [...document.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.textContent === "Undo").at(-1)!;
    await act(async () => staleUndo.click());
    await flush();
    expect(flights.filter((f) => f.method === "PUT")).toHaveLength(putsBeforePick);

    // Confirming a DIFFERENT default ("m-b") fences unconfirmed Undo, while confirming the SAME default ("assistant") preserves the scope and pins X-Persona-Manager.
    await act(async () => chooseManager(null));
    const moveLegacy3 = moveProject(data, "proj-legacy", "proj-parent");
    await act(async () => {
      flights.at(-1)!.resolve(json({ id: "proj-legacy", undo: { parent: "" } }));
      await moveLegacy3;
    });
    await flush();
    const putsBeforeDifferentDefault = flights.filter((f) => f.method === "PUT").length;
    await act(async () => setRosterDefault("m-b"));
    const differentDefaultUndo = latestUndo()!;
    await act(async () => differentDefaultUndo.click());
    await flush();
    expect(flights.filter((f) => f.method === "PUT")).toHaveLength(putsBeforeDifferentDefault);
  });

  it("pins X-Persona-Manager in putProject and fences nodeMenu rename and move across assistant switches", async () => {
    setRosterDefault("assistant");
    chooseManager("m-b");

    // Explicit manager option overrides ambient choice; explicit undefined omits header even when ambient choice is set.
    const pExplicit = putProject("proj-a", { name: "Pinned" }, { manager: "assistant" });
    expect(flights.at(-1)!.managerHeader).toBe("assistant");
    await act(async () => {
      flights.at(-1)!.resolve(json({ id: "proj-a" }));
      await pExplicit;
    });

    const pOmitted = putProject("proj-a", { name: "Legacy" }, { manager: undefined });
    expect(flights.at(-1)!.managerHeader).toBeNull();
    await act(async () => {
      flights.at(-1)!.resolve(json({ id: "proj-a" }));
      await pOmitted;
    });

    // nodeMenu captured on A must block rename and move after switching to B, and pin header when staying on A.
    chooseManager(null);
    const shared = makeProject("proj-shared", "Shared");
    const parent = makeProject("proj-parent", "Parent");
    const refresh = vi.fn();
    const data: TreeData = {
      list: [shared, parent],
      parents: new Map(),
      error: "",
      refresh,
      place: vi.fn(),
    };
    const menuA = nodeMenu(data, shared, () => {});
    const renameItem = menuA.find((item) => item.key === "rename")!;
    const moveItem = menuA.find((item) => item.key === "move")!;
    expect(Array.isArray(moveItem.children)).toBe(true);
    const moveToParent = (Array.isArray(moveItem.children) ? moveItem.children : []).find((item) => item.key === "proj-parent")!;

    chooseManager("m-b");
    const putsBeforeStaleMenu = flights.filter((f) => f.method === "PUT").length;
    await act(async () => {
      await renameItem.rename!.commit("Renamed on B?");
      moveToParent.onSelect();
    });
    await flush();
    expect(flights.filter((f) => f.method === "PUT")).toHaveLength(putsBeforeStaleMenu);
    expect(refresh).toHaveBeenCalledTimes(0);

    // Same-assistant rename locks X-Persona-Manager and skips late refresh if assistant switches mid-flight.
    chooseManager(null);
    const freshMenuA = nodeMenu(data, shared, () => {});
    const freshRename = freshMenuA.find((item) => item.key === "rename")!;
    const renameDone = freshRename.rename!.commit("Renamed on A");
    const renamePut = flights.at(-1)!;
    expect(renamePut.managerHeader).toBe("assistant");
    chooseManager("m-b");
    await act(async () => {
      renamePut.resolve(json({ id: "proj-shared" }));
      await renameDone;
    });
    await flush();
    expect(refresh).toHaveBeenCalledTimes(0);
  });

  it("resets useTreeData and ProjectHome when switching assistants or rotating default on the same hub", async () => {
    setRosterDefault("assistant");
    let latest: TreeData | null = null;
    function Harness() {
      latest = useTreeData(true, 0);
      return <div data-tree>{latest.list?.map((e) => e.name).join(",") ?? "loading"}</div>;
    }

    await act(async () => root.render(<Harness />));
    expect(flights).toHaveLength(1);
    const flightA = flights[0]!;
    expect(flightA.managerHeader).toBe("assistant");

    // Switch to assistant B before A's /kb/projects settles.
    await act(async () => chooseManager("m-b"));
    expect(flightA.aborted).toBe(true);
    expect(flights).toHaveLength(2);
    const flightB = flights[1]!;
    expect(flightB.managerHeader).toBe("m-b");

    // Late A response must never populate B's tree.
    await act(async () => {
      flightA.resolve(json({ items: [makeProject("shared", "AssistantAProject")] }));
    });
    await flush();
    expect(host.textContent).not.toContain("AssistantAProject");
    expect(latest!.list).toBeNull();

    await act(async () => {
      flightB.resolve(json({ items: [makeProject("shared", "AssistantBProject")] }));
    });
    await flush();
    expect(host.textContent).toContain("AssistantBProject");

    // Same-assistant default promotion (m-b becomes default) keeps m-b active and allows Undo.
    await act(async () => setRosterDefault("m-b"));
    let moveB!: Promise<void>;
    await act(async () => {
      moveB = moveProject(latest!, "shared", null);
    });
    const moveBPut = flights.filter((f) => f.method === "PUT").at(-1)!;
    expect(moveBPut.managerHeader).toBe("m-b");
    await act(async () => {
      moveBPut.resolve(json({ id: "shared", undo: { parent: "" } }));
      await moveB;
    });
    await flush();
  });

  it("completes cold-start move, failure rollback, milestone save/editor close, and menu rename when roster confirms the same default assistant", async () => {
    // 1. Cold-start moveProject succeeds and refreshes after undefined -> "assistant" confirmation; Undo pins "assistant".
    resetManagerChoice();
    const projA = makeProject("proj-a", "Alpha");
    const projB = makeProject("proj-b", "Beta");
    const refresh = vi.fn();
    const place = vi.fn();
    const data: TreeData = {
      list: [projA, projB],
      parents: new Map(),
      error: "",
      refresh,
      place,
    };

    await act(async () => root.render(<Toasts />));

    const coldMove = moveProject(data, "proj-a", "proj-b");
    const coldMovePut = flights.at(-1)!;
    expect(coldMovePut.managerHeader).toBeNull();
    await act(async () => setRosterDefault("assistant"));
    await act(async () => {
      coldMovePut.resolve(json({ id: "proj-a", undo: { parent: "" } }));
      await coldMove;
    });
    await flush();
    expect(refresh).toHaveBeenCalledTimes(1);
    const moveUndoBtn = latestUndo();
    expect(moveUndoBtn).toBeTruthy();

    await act(async () => moveUndoBtn!.click());
    const undoPut = flights.at(-1)!;
    expect(undoPut.method).toBe("PUT");
    expect(undoPut.managerHeader).toBe("assistant");
    expect(undoPut.body).toEqual({ parent: "" });
    await act(async () => undoPut.resolve(json({ id: "proj-a" })));
    await flush();
    expect(refresh).toHaveBeenCalledTimes(2);

    // 2. Cold-start moveProject failure rolls back optimistic placement after undefined -> "assistant" confirmation.
    resetManagerChoice();
    const failedMove = moveProject(data, "proj-a", "proj-b");
    const failedPut = flights.at(-1)!;
    expect(failedPut.managerHeader).toBeNull();
    await act(async () => setRosterDefault("assistant"));
    await act(async () => {
      failedPut.resolve(json({ error: "Cannot move" }, 400));
      await failedMove;
    });
    await flush();
    expect(place).toHaveBeenLastCalledWith("proj-a", null);
    expect(refresh).toHaveBeenCalledTimes(3);

    // 3. Cold-start ProjectHome milestone save closes editor, refreshes, and shows Undo after undefined -> "assistant".
    resetManagerChoice();
    const msRefresh = vi.fn();
    const homeData: TreeData = {
      list: [projA, projB],
      parents: new Map(),
      error: "",
      refresh: msRefresh,
      place: vi.fn(),
    };
    await act(async () => {
      root.render(
        <>
          <ProjectHome node={makeNode(projA)} data={homeData} onOpen={() => {}} onMenu={() => {}} milestoneAsk={0} />
          <Toasts />
        </>,
      );
    });
    const detailGet = flights.at(-1)!;
    expect(detailGet.managerHeader).toBeNull();
    await act(async () => {
      detailGet.resolve(json({ detail: { kind: "projects", id: "proj-a", path: "", log: [] }, tree: { ancestors: [], children: [], milestones: [], depth: 1 } }));
    });
    await flush();

    const addBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === "Add")!;
    await act(async () => addBtn.click());
    const form = host.querySelector<HTMLFormElement>("[data-milestone-form]")!;
    const titleInput = form.querySelector<HTMLInputElement>("#ms-title")!;
    await act(async () => {
      const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      set.call(titleInput, "Cold Launch");
      titleInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => form.requestSubmit());
    const msPut = flights.filter((f) => f.method === "PUT").at(-1)!;
    expect(msPut.managerHeader).toBeNull();

    // Roster confirms unchanged default "assistant" while save is in flight.
    await act(async () => setRosterDefault("assistant"));
    await act(async () => {
      msPut.resolve(json({ id: "proj-a", undo: { milestones: [] } }));
    });
    await flush();
    expect(host.querySelector("[data-milestone-form]")).toBeNull();
    expect(msRefresh).toHaveBeenCalledTimes(1);

    // Clicking Undo on that cold-start milestone now pins X-Persona-Manager: assistant.
    const msUndoBtn = latestUndo()!;
    await act(async () => msUndoBtn.click());
    const msUndoPut = flights.filter((f) => f.method === "PUT").at(-1)!;
    expect(msUndoPut.managerHeader).toBe("assistant");
    expect(msUndoPut.body).toEqual({ milestones: [] });
    await act(async () => msUndoPut.resolve(json({ id: "proj-a" })));
    await flush();

    // 4. Cold-start nodeMenu Rename succeeds and pins X-Persona-Manager: assistant after same-default confirmation.
    resetManagerChoice();
    const renameRefresh = vi.fn();
    const renameData: TreeData = {
      list: [projA, projB],
      parents: new Map(),
      error: "",
      refresh: renameRefresh,
      place: vi.fn(),
    };
    const coldMenu = nodeMenu(renameData, projA, () => {});
    const renameItem = coldMenu.find((it) => it.key === "rename")!;
    await act(async () => setRosterDefault("assistant"));
    const renameDone = renameItem.rename!.commit("Alpha Confirmed");
    const renamePut = flights.filter((f) => f.method === "PUT").at(-1)!;
    expect(renamePut.managerHeader).toBe("assistant");
    expect(renamePut.body).toEqual({ name: "Alpha Confirmed" });
    await act(async () => {
      renamePut.resolve(json({ id: "proj-a" }));
      await renameDone;
    });
    await flush();
    expect(renameRefresh).toHaveBeenCalledTimes(1);
  });

  it("still strictly fences cold-start move, milestone save, and open nodeMenu when roster reveals a different default assistant", async () => {
    resetManagerChoice();
    const projA = makeProject("proj-a", "Alpha");
    const projB = makeProject("proj-b", "Beta");
    const refresh = vi.fn();
    const refreshDetail = vi.fn();
    const closeEditor = vi.fn();
    const place = vi.fn();
    const data: TreeData = {
      list: [projA, projB],
      parents: new Map(),
      error: "",
      refresh,
      place,
    };

    await act(async () => root.render(<Toasts />));

    const coldMenu = nodeMenu(data, projA, () => {});
    const coldMove = moveProject(data, "proj-a", "proj-b");
    const movePut = flights.filter((f) => f.method === "PUT").at(-1)!;
    const coldMs = saveMilestone(
      data,
      "proj-a",
      { milestone: { title: "Should drop", target: "", state: "open" } },
      "Milestone added",
      closeEditor,
      refreshDetail,
    );
    const msPut = flights.filter((f) => f.method === "PUT").at(-1)!;

    // Live roster reveals the hub's actual default is "m-b" (different from placeholder "assistant").
    await act(async () => setRosterDefault("m-b"));

    const placeCallsAfterMoveStart = place.mock.calls.length;
    await act(async () => {
      movePut.resolve(json({ id: "proj-a", undo: { parent: "" } }));
      msPut.resolve(json({ id: "proj-a", undo: { milestones: [] } }));
      await Promise.all([coldMove, coldMs]);
    });
    await flush();

    expect(refresh).toHaveBeenCalledTimes(0);
    expect(refreshDetail).toHaveBeenCalledTimes(0);
    expect(closeEditor).toHaveBeenCalledTimes(0);
    expect(place).toHaveBeenCalledTimes(placeCallsAfterMoveStart);

    // Pre-confirmation menu actions must also send 0 PUTs after roster reveals "m-b".
    const putsBeforeMenu = flights.filter((f) => f.method === "PUT").length;
    const renameItem = coldMenu.find((it) => it.key === "rename")!;
    const moveItem = coldMenu.find((it) => it.key === "move")!;
    const moveToB = (Array.isArray(moveItem.children) ? moveItem.children : []).find((it) => it.key === "proj-b")!;
    await act(async () => {
      await renameItem.rename!.commit("Wrong Assistant");
      moveToB.onSelect();
    });
    await flush();
    expect(flights.filter((f) => f.method === "PUT")).toHaveLength(putsBeforeMenu);
  });

  it("preserves explicit openingScope in nodeMenu when recomputed after hub default rotation and deduplicates moves across cold-start confirmation", async () => {
    setRosterDefault("assistant");
    const shared = makeProject("proj-shared", "Shared");
    const parent = makeProject("proj-parent", "Parent");
    const refresh = vi.fn();
    const onMilestone = vi.fn();
    const data: TreeData = {
      list: [shared, parent],
      parents: new Map(),
      error: "",
      refresh,
      place: vi.fn(),
    };

    // Capture opening scope on A, then rotate default to B before nodeMenu is recomputed during a render.
    const openingScope = captureProjectScope();
    setRosterDefault("m-b");
    const recomputedMenu = nodeMenu(data, shared, onMilestone, openingScope);
    const renameItem = recomputedMenu.find((it) => it.key === "rename")!;
    const moveItem = recomputedMenu.find((it) => it.key === "move")!;
    const milestoneItem = recomputedMenu.find((it) => it.key === "milestone")!;
    const moveToParent = (Array.isArray(moveItem.children) ? moveItem.children : []).find((it) => it.key === "proj-parent")!;

    await act(async () => {
      await renameItem.rename!.commit("Wrong B Rename");
      moveToParent.onSelect();
      milestoneItem.onSelect();
    });
    await flush();
    expect(flights.filter((f) => f.method === "PUT")).toHaveLength(0);
    expect(refresh).toHaveBeenCalledTimes(0);
    expect(onMilestone).toHaveBeenCalledTimes(0);

    // Concurrent moveProject calls across cold-start confirmation (undefined -> "assistant") must still deduplicate.
    resetManagerChoice();
    const first = moveProject(data, "proj-shared", "proj-parent");
    setRosterDefault("assistant");
    const second = moveProject(data, "proj-shared", "proj-parent");
    expect(flights.filter((f) => f.method === "PUT")).toHaveLength(1);
    await act(async () => {
      flights.at(-1)!.resolve(json({ id: "proj-shared", undo: { parent: "" } }));
      await Promise.all([first, second]);
    });
    await flush();
    expect(refresh).toHaveBeenCalledTimes(1);
  });
});
