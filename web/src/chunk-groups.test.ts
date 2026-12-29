import { describe, expect, it } from "vitest";
import { closure, groupOf, type ChunkPlan, type ModuleGraph } from "./chunk-groups";

// Main shares static dependencies with admin and the worker. App also loads at startup and shares its store with
// pages that load later.
const edges: Record<string, string[]> = {
  "main": ["lib/boot", "modules/standalone"],
  "lib/boot": ["lib/shared", "lib/sw-shared"],
  "lib/shared": [],
  "lib/sw-shared": [],
  "admin": ["lib/api"],
  "sw": ["lib/worker"],
  "lib/worker": ["lib/sw-shared"],
  "fonts": [],
  "theme": ["ui/tokens"],
  "ui/tokens": [],
  "App": ["lib/store", "lib/api", "lib/boot", "views/Home"],
  "lib/store": [],
  "lib/api": ["lib/shared"],
  "views/Home": ["lib/store"],
  "views/Palette": ["views/palette-list", "lib/store"],
  "views/palette-list": [],
  "views/Settings": ["lib/store", "views/settings-form"],
  "views/settings-form": [],
  "modules/standalone": [],
};
const graph: ModuleGraph = { getModuleInfo: (id) => (id in edges ? { importedIds: edges[id] } : null) };
const plan: ChunkPlan = {
  entries: { main: "main", admin: "admin", sw: "sw", fonts: "fonts" },
  app: ["theme", "App"],
  idle: new Set(["views/Palette"]),
  standalone: new Set(["modules/standalone"]),
};

describe("chunk groups", () => {
  it("follow static imports from their roots and stop where told", () => {
    expect([...closure(graph, ["App"])].sort()).toEqual(["App", "lib/api", "lib/boot", "lib/shared", "lib/store", "lib/sw-shared", "views/Home"]);
    expect([...closure(graph, ["App"], new Set(["lib/api", "lib/boot"]))].sort()).toEqual(["App", "lib/store", "views/Home"]);
  });

  it("split main's static dependencies by admin use and skip service worker dependencies", () => {
    const groups = groupOf(plan, graph);
    expect(groups.get("lib/boot")).toBe("entry-first");
    expect(groups.get("lib/shared")).toBe("entry-shared");
    expect(groups.has("lib/sw-shared")).toBe(false);
    expect(groups.has("main")).toBe(false);
  });

  it("put what App loads at start in one chunk, but nothing an entry already loads", () => {
    const groups = groupOf(plan, graph);
    const app = [...groups].filter(([, g]) => g === "app-first").map(([id]) => id).sort();
    expect(app).toEqual(["App", "lib/store", "theme", "ui/tokens", "views/Home"]);
    // The admin dependency shared with App is outside main's static imports.
    expect(groups.has("lib/api")).toBe(false);
  });

  it("give an idle page a chunk of what it loads beyond the first screen, and leave other lazy pages alone", () => {
    const groups = groupOf(plan, graph);
    expect(groups.get("views/Palette")).toBe("idle-0");
    expect(groups.get("views/palette-list")).toBe("idle-0");
    expect(groups.get("lib/store")).toBe("app-first"); // already in the first screen
    expect(groups.has("views/Settings")).toBe(false);
    expect(groups.has("views/settings-form")).toBe(false);
  });

  it("coalesces only deferred Mermaid internals without grouping the API facade or diagram types", () => {
    const mermaid = "/node_modules/mermaid/dist/mermaid.core.mjs";
    const core = "/node_modules/mermaid/dist/chunks/core.mjs";
    const idleShared = "/node_modules/mermaid/dist/chunks/idle-shared.mjs";
    const flow = "/node_modules/mermaid/dist/chunks/flowDiagram.mjs";
    const extended = {
      ...edges,
      "views/Palette": [...edges["views/Palette"], idleShared],
      [mermaid]: [core, idleShared, "lib/vendor"],
      [core]: [],
      [idleShared]: [],
      [flow]: [core],
      "lib/vendor": [],
    };
    const extendedGraph: ModuleGraph = {
      getModuleInfo: (id) => id in extended ? { importedIds: extended[id as keyof typeof extended] } : null,
    };
    const groups = groupOf({ ...plan, mermaid }, extendedGraph);
    expect(groups.get(core)).toBe("mermaid-runtime");
    expect(groups.get(idleShared)).toBe("idle-0");
    expect(groups.has(mermaid)).toBe(false);
    expect(groups.has(flow)).toBe(false);
    expect(groups.has("lib/vendor")).toBe(false);
  });

  it("names a shared module group explicitly, so its chunk name does not follow import order", () => {
    const shared: ModuleGraph = { getModuleInfo: (id) => (id === "lib/shared-agent" ? { importedIds: [] } : graph.getModuleInfo(id)) };
    const named = groupOf({ ...plan, named: { "agent-embed": ["lib/shared-agent", "missing"] } }, shared);
    expect(named.get("lib/shared-agent")).toBe("agent-embed");
    expect(named.has("missing")).toBe(false);
    // a module already assigned to a startup group keeps that group
    expect(groupOf({ ...plan, named: { "agent-embed": ["lib/store"] } }, shared).get("lib/store")).toBe("app-first");
  });

  it("keep the modules-standalone chunk as it was", () => {
    expect(groupOf(plan, graph).get("modules/standalone")).toBe("modules-standalone");
  });

  it("stop at a root the graph does not hold, rather than group nothing (#25293)", () => {
    // On Windows a path from fileURLToPath has backslashes, while the bundler's module ids have forward slashes: App's
    // group matched nothing, and the idle page's group took App's code onto the first screen.
    const entries = { main: "C:/web/src/main.tsx", admin: "C:/web/src/admin/main.tsx", sw: "C:/web/src/sw.ts", fonts: "C:/web/src/ui/font-startup.ts" };
    const ids: Record<string, string[]> = {
      [entries.main]: [],
      [entries.admin]: [],
      [entries.sw]: [],
      [entries.fonts]: [],
      "C:/web/src/App.tsx": ["C:/web/src/lib/store.ts"],
      "C:/web/src/lib/store.ts": [],
      "C:/web/src/views/Palette.tsx": ["C:/web/src/lib/store.ts"],
    };
    const windows: ModuleGraph = { getModuleInfo: (id) => (id in ids ? { importedIds: ids[id] } : null) };
    const windowsPlan: ChunkPlan = { entries, app: ["C:/web/src/App.tsx"], idle: new Set(["C:/web/src/views/Palette.tsx"]), standalone: new Set() };
    expect(() => groupOf({ ...windowsPlan, app: ["C:\\web\\src\\App.tsx"] }, windows)).toThrow(/C:\\web\\src\\App\.tsx is not a module of this build/);
    expect(groupOf(windowsPlan, windows).get("C:/web/src/lib/store.ts")).toBe("app-first");
  });

  it("coalesces only self-contained exclusive lazy buckets so external pages and admin never import them", () => {
    const modEdges: Record<string, { importedIds: string[]; importers?: string[]; dynamicallyImportedIds?: string[]; dynamicImporters?: string[] }> = {
      "main": { importedIds: ["lib/boot", "modules/standalone"] },
      "lib/boot": { importedIds: ["lib/shared"] },
      "lib/shared": { importedIds: [] },
      "admin": { importedIds: ["lib/shared", "shared/LoginHelper"] },
      "sw": { importedIds: [] },
      "fonts": { importedIds: [] },
      "theme": { importedIds: [] },
      "App": { importedIds: ["lib/store"], dynamicallyImportedIds: ["early/A", "early/B", "early/WithShared", "early/Heavy", "rare/R1", "rare/RShared", "views/Login"] },
      "lib/store": { importedIds: [] },
      "modules/standalone": { importedIds: [] },
      "views/Palette": { importedIds: ["lib/store"], dynamicallyImportedIds: ["idle-target/Viewer"] },
      "idle-target/Viewer": { importedIds: ["early/SharedWithIdle"] },
      "views/Login": { importedIds: ["shared/LoginHelper"] },
      "shared/LoginHelper": { importedIds: [], importers: ["views/Login", "admin", "early/WithShared", "rare/RShared"] },
      "early/SharedWithIdle": { importedIds: [], importers: ["idle-target/Viewer"], dynamicImporters: ["App"] },
      "early/A": { importedIds: ["early/a-helper", "lib/store"], dynamicImporters: ["App"] },
      "early/a-helper": { importedIds: [], importers: ["early/A"] },
      "early/B": { importedIds: ["lib/store"], dynamicImporters: ["App"] },
      "early/WithShared": { importedIds: ["shared/LoginHelper"], dynamicImporters: ["App"] },
      "early/Heavy": { importedIds: ["early/heavy-dep"], dynamicImporters: ["App"] },
      "early/heavy-dep": { importedIds: [], importers: ["early/Heavy"] },
      "rare/R1": { importedIds: ["rare/r1-helper", "lib/store"], dynamicImporters: ["App"] },
      "rare/r1-helper": { importedIds: [], importers: ["rare/R1"] },
      "rare/RShared": { importedIds: ["shared/LoginHelper"], dynamicImporters: ["App"] },
    };
    const g: ModuleGraph = { getModuleInfo: (id) => modEdges[id] ?? null };
    const groups = groupOf({
      ...plan,
      coalesced: {
        "chat-early": { roots: ["early/A", "early/B", "early/WithShared", "early/SharedWithIdle"], excludeRoots: ["early/Heavy"] },
        "chat-rare": { roots: ["rare/R1", "rare/RShared"], excludeRoots: ["early/A", "early/B"] },
      },
    }, g);

    // Self-contained exclusive leaves and their exclusive helpers coalesce cleanly
    expect(groups.get("early/A")).toBe("chat-early");
    expect(groups.get("early/a-helper")).toBe("chat-early");
    expect(groups.get("early/B")).toBe("chat-early");
    expect(groups.get("rare/R1")).toBe("chat-rare");
    expect(groups.get("rare/r1-helper")).toBe("chat-rare");
    // Already in app-first stays in app-first
    expect(groups.get("lib/store")).toBe("app-first");
    // Shared helper imported by Login/admin stays out, AND roots depending on it stay out so buckets stay self-contained
    expect(groups.has("shared/LoginHelper")).toBe(false);
    expect(groups.has("early/WithShared")).toBe(false);
    expect(groups.has("rare/RShared")).toBe(false);
    // Excluded heavy root & idle-dynamic shared module stay out
    expect(groups.has("early/Heavy")).toBe(false);
    expect(groups.has("early/heavy-dep")).toBe(false);
    expect(groups.has("early/SharedWithIdle")).toBe(false);
  });

  it("consolidates static-only modules into acyclic shared tiers while isolating startup, idle, admin, sw, and heavy code", () => {
    type Info = { importedIds: string[]; importers?: string[]; dynamicallyImportedIds?: string[]; dynamicImporters?: string[] };
    const modEdges: Record<string, Info> = {
      "main": { importedIds: ["lib/boot", "modules/standalone"], dynamicallyImportedIds: ["lib/pwa"] },
      "lib/boot": { importedIds: ["lib/shared"] },
      "lib/shared": { importedIds: [] },
      "lib/pwa": { importedIds: ["lib/pwa-helper"], dynamicImporters: ["main"] },
      "lib/pwa-helper": { importedIds: [], importers: ["lib/pwa"] },
      "admin": { importedIds: ["lib/shared"], dynamicallyImportedIds: ["src/admin/Page"] },
      "src/admin/Page": { importedIds: ["src/lib/admin-shared-helper"], dynamicImporters: ["admin"] },
      "src/lib/admin-shared-helper": { importedIds: [], importers: ["src/admin/Page", "src/views/inbox/InboxPage"] },
      "sw": { importedIds: ["src/lib/sw-helper"] },
      "src/lib/sw-helper": { importedIds: [], importers: ["sw", "src/views/inbox/InboxPage"] },
      "fonts": { importedIds: [] },
      "theme": { importedIds: [] },
      "App": {
        importedIds: ["lib/store"],
        dynamicallyImportedIds: [
          "src/views/EarlyChat",
          "src/views/AfterPaint",
          "src/views/inbox/InboxPage",
          "src/views/tasks/TasksPage",
          "src/ui/HeavyMarkdown",
          "src/lib/dyn-helper",
        ],
      },
      "lib/store": { importedIds: [] },
      "modules/standalone": { importedIds: [] },
      "views/Palette": { importedIds: ["lib/store"], dynamicallyImportedIds: ["src/views/IdleModal"] },
      "src/views/IdleModal": { importedIds: ["src/lib/idle-helper"], dynamicImporters: ["views/Palette"] },
      "src/lib/idle-helper": { importedIds: [], importers: ["src/views/IdleModal", "src/views/inbox/InboxPage"] },
      // Named group allowed by view tiers
      "src/ui/Parts": { importedIds: ["lib/store"] },
      // Early entry closure: two lightweight lib helpers that should coalesce into `early-lib-shared`,
      // plus a heavy component whose leaf utility should NOT be tainted as heavy.
      "src/views/EarlyChat": { importedIds: ["src/lib/early-a", "src/lib/early-b", "lib/pwa-helper"], dynamicImporters: ["App"] },
      "src/lib/early-a": { importedIds: ["lib/store"], importers: ["src/views/EarlyChat", "src/views/inbox/InboxPage"] },
      "src/lib/early-b": { importedIds: ["src/lib/early-a"], importers: ["src/views/EarlyChat", "src/views/tasks/TasksPage"] },
      // After-paint dynamic root stays protected from general tiers
      "src/views/AfterPaint": { importedIds: [], dynamicallyImportedIds: ["src/views/AfterPaintChild"], dynamicImporters: ["App"] },
      "src/views/AfterPaintChild": { importedIds: ["src/lib/after-paint-helper"], dynamicImporters: ["src/views/AfterPaint"] },
      "src/lib/after-paint-helper": { importedIds: [], importers: ["src/views/AfterPaintChild", "src/views/inbox/InboxPage"] },
      // Heavy module and its tiny leaf helper (leaf helper must remain eligible!)
      "src/ui/HeavyMarkdown": { importedIds: ["src/lib/leaf-used-by-heavy", "node_modules/katex/index.js"], dynamicImporters: ["App"] },
      "node_modules/katex/index.js": { importedIds: [], importers: ["src/ui/HeavyMarkdown", "src/lib/depends-on-heavy"] },
      "src/lib/leaf-used-by-heavy": { importedIds: [], importers: ["src/ui/HeavyMarkdown", "src/views/inbox/InboxPage"] },
      // General shared tiers: common -> work -> views-inbox
      "src/lib/common-a": { importedIds: ["lib/store", "src/lib/early-a", "src/lib/after-paint-helper"], importers: ["src/lib/work-a", "src/views/inbox/InboxPage"] },
      "src/lib/depends-on-heavy": { importedIds: ["node_modules/katex/index.js"], importers: ["src/views/inbox/InboxPage"] },
      "src/lib/work-a": { importedIds: ["src/lib/common-a", "src/lib/leaf-used-by-heavy"], importers: ["src/views/inbox/InboxA", "src/views/tasks/TasksPage"] },
      "src/lib/work-b": { importedIds: ["src/lib/work-a"], importers: ["src/views/inbox/InboxB"] },
      // Dynamic target must stay out of shared tiers even when matching a tier pattern
      "src/lib/dyn-helper": { importedIds: ["lib/store"], importers: ["src/views/inbox/InboxPage"], dynamicImporters: ["App"] },
      // Singleton bucket (only 1 module) should not emit a bucket
      "src/views/tasks/TasksOnlyOne": { importedIds: ["src/lib/work-a"], importers: ["src/views/tasks/TasksPage"] },
      "src/views/tasks/TasksPage": { importedIds: ["src/views/tasks/TasksOnlyOne", "src/lib/work-a", "src/lib/early-b"], dynamicImporters: ["App"] },
      // Multi-module view bucket depending on earlier tiers + allowed named group
      "src/views/inbox/InboxA": { importedIds: ["src/lib/work-a", "src/ui/Parts"], importers: ["src/views/inbox/InboxPage"] },
      "src/views/inbox/InboxB": { importedIds: ["src/views/inbox/InboxA", "src/lib/work-b"], importers: ["src/views/inbox/InboxPage"] },
      "src/views/inbox/InboxWithHeavy": { importedIds: ["src/ui/HeavyMarkdown"], importers: ["src/views/inbox/InboxPage"] },
      "src/views/inbox/InboxPage": {
        importedIds: [
          "src/views/inbox/InboxA",
          "src/views/inbox/InboxB",
          "src/views/inbox/InboxWithHeavy",
          "src/lib/common-a",
          "src/lib/depends-on-heavy",
          "src/lib/dyn-helper",
          "src/lib/early-a",
          "src/lib/after-paint-helper",
          "src/lib/leaf-used-by-heavy",
          "src/lib/admin-shared-helper",
          "src/lib/sw-helper",
          "src/lib/idle-helper",
        ],
        dynamicImporters: ["App"],
      },
    };
    const g: ModuleGraph = { getModuleInfo: (id) => modEdges[id] ?? null };
    const groups = groupOf({
      ...plan,
      named: { parts: ["src/ui/Parts"] },
      sharedExcludes: {
        strictProtectedRoots: ["lib/pwa"],
        protectedRoots: ["src/views/EarlyChat", "src/views/AfterPaint"],
        protectedDynamicRoots: ["src/views/AfterPaint"],
        heavyIds: ["src/ui/HeavyMarkdown"],
        heavyTest: (id) => id.startsWith("node_modules/"),
      },
      sharedTiers: [
        {
          onlyWithinRoots: ["src/views/EarlyChat"],
          match: (id) => (id.startsWith("src/lib/") ? "early-lib-shared" : null),
        },
        {
          match: (id) => (id.startsWith("src/lib/") && !id.includes("/work-") ? "lib-common-shared" : null),
        },
        {
          match: (id) => (id.startsWith("src/lib/work-") ? "lib-work-shared" : null),
        },
        {
          match: (id) => {
            if (id.startsWith("src/views/inbox/")) return "views-inbox-shared";
            if (id.startsWith("src/views/tasks/")) return "views-tasks-shared";
            return null;
          },
          allowGroups: ["parts"],
        },
      ],
    }, g);

    // Scoped early tier coalesces early static helpers without absorbing main's dynamic pwa helper
    expect(groups.get("src/lib/early-a")).toBe("early-lib-shared");
    expect(groups.get("src/lib/early-b")).toBe("early-lib-shared");
    expect(groups.has("lib/pwa")).toBe(false);
    expect(groups.has("lib/pwa-helper")).toBe(false);

    // General tiers follow DAG order: common (including leaf used by heavy) -> work -> views-inbox (using named parts)
    expect(groups.get("src/lib/common-a")).toBe("lib-common-shared");
    expect(groups.get("src/lib/leaf-used-by-heavy")).toBe("lib-common-shared");
    expect(groups.get("src/lib/work-a")).toBe("lib-work-shared");
    expect(groups.get("src/lib/work-b")).toBe("lib-work-shared");
    expect(groups.get("src/views/inbox/InboxA")).toBe("views-inbox-shared");
    expect(groups.get("src/views/inbox/InboxB")).toBe("views-inbox-shared");

    // Heavy modules and anything statically depending on them stay out
    expect(groups.has("src/ui/HeavyMarkdown")).toBe(false);
    expect(groups.has("node_modules/katex/index.js")).toBe(false);
    expect(groups.has("src/lib/depends-on-heavy")).toBe(false);
    expect(groups.has("src/views/inbox/InboxWithHeavy")).toBe(false);

    // Admin, sw, idle-dynamic, after-paint-dynamic, dynamic targets, and singletons stay out
    expect(groups.has("src/lib/admin-shared-helper")).toBe(false);
    expect(groups.has("src/lib/sw-helper")).toBe(false);
    expect(groups.has("src/lib/idle-helper")).toBe(false);
    expect(groups.has("src/lib/after-paint-helper")).toBe(false);
    expect(groups.has("src/lib/dyn-helper")).toBe(false);
    expect(groups.has("src/views/tasks/TasksOnlyOne")).toBe(false);
  });
});
