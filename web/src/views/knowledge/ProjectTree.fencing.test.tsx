// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import type { MapNode } from "../../lib/kb-map";
import type { TreeEntry } from "../../lib/kb-tree";
import { createPrng } from "../../test/mbt-engine";
import { Toasts } from "../../ui/atoms";
import { moveProject, ProjectHome, saveMilestone, useMilestoneControl, useTreeData, type TreeData } from "./ProjectTree";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface Flight {
  id: number;
  url: string;
  method: string;
  body: Record<string, unknown> | null;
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
    return new Promise<Response>((resolve, reject) => {
      const entry: Flight = {
        id: ++nextId,
        url,
        method,
        body,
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
});
