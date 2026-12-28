// How Rolldown (Vite 8) cuts the main bundle into chunks beyond its automatic split (#24981; docs/web/web.md "Vite 8 and its chunks").
// Left alone, Rolldown cuts what the first screen loads into hundreds of small files where Rollup made a few dozen:
// the same code, but small files compress worse one by one and each names its imports by hash, so the first screen
// came out 155 KB over FIRST_SCREEN_BUDGET (src/startup-preload.ts). These groups put back what Rollup's split gave:
// - `entry-shared` and `entry-first` group main.tsx's static dependencies by whether the admin page also loads them,
//   skipping the modules the service worker loads and those already assigned to `modules-standalone`.
// - `app-first`: what App (and its theme provider) loads at start beyond what an entry has already loaded;
// - one chunk per page loaded at idle (lazyPage(…, { idle: true })) for what it loads beyond those;
// - `modules-standalone`, as before (vite.config.ts STANDALONE_CHUNK);
// - `mermaid-runtime`: the Mermaid package's static internals, fetched only when drawing a diagram.
// Each group takes only its assigned modules (includeDependenciesRecursively: false). App and idle groups stop at
// dependencies already loaded during earlier startup stages.
// The plan names its roots as the bundler's module ids, which use forward slashes on every platform. A root the graph
// does not hold stops the build: on Windows, a path with backslashes once matched nothing, so App's group came out
// empty and the idle pages' groups took App's code, which put the idle pages on the first screen (#25293).
// Build time only.

/** The module graph as Rolldown's chunking context shows it. */
export interface ModuleGraph {
  getModuleInfo(id: string): {
    readonly importedIds: readonly string[];
    readonly dynamicallyImportedIds?: readonly string[];
    readonly importers?: readonly string[];
    readonly dynamicImporters?: readonly string[];
  } | null;
}

/** The modules `roots` import statically, roots included, without going into or past `stop`. */
export function closure(graph: ModuleGraph, roots: Iterable<string>, stop: ReadonlySet<string> = new Set()): Set<string> {
  const seen = new Set<string>();
  const stack = [...roots];
  while (stack.length) {
    const id = stack.pop()!;
    if (seen.has(id) || stop.has(id)) continue;
    const info = graph.getModuleInfo(id);
    if (!info) continue;
    seen.add(id);
    stack.push(...info.importedIds);
  }
  return seen;
}

/** Where the groups start, as absolute module ids. */
export interface ChunkPlan {
  entries: {
    readonly main: string;
    readonly admin: string;
    readonly sw: string;
    readonly fonts: string;
  };
  /** What main.tsx imports to draw the app's first screen (App and its theme provider). */
  app: readonly string[];
  /** The pages loaded at idle, as startup-preload finds them while it transforms (filled in before chunking starts). */
  idle: ReadonlySet<string>;
  /** The modules-standalone chunk's modules. */
  standalone: ReadonlySet<string>;
  /** The lazy Mermaid package entry. Its dynamically imported diagram types stay independent. */
  mermaid?: string;
  /** Readable chunk names for modules shared by several lazy chunks (module ids: forward slashes on every platform). */
  named?: Readonly<Record<string, readonly string[]>>;
  /** Coalesced lazy buckets merged from fragmented lazy entries beyond startup/app/idle (e.g. `chat-early`, `chat-rare`).
   *  Modules already assigned to earlier groups, modules in `excludeRoots` closures, and other lazy entries stay out. */
  coalesced?: Readonly<Record<string, { readonly roots: readonly string[]; readonly excludeRoots?: readonly string[] }>>;
}

/** Each module's group under `plan` in one graph: "entry-shared", "entry-first", "app-first", "idle-<n>",
 *  "modules-standalone", "mermaid-runtime" or none. Throws when one of the plan's roots is not a module of the graph. */
export function groupOf(plan: ChunkPlan, graph: ModuleGraph): Map<string, string> {
  const entryIds = Object.values(plan.entries);
  const missing = [...entryIds, ...plan.app, ...plan.idle, ...plan.standalone].filter((id) => !graph.getModuleInfo(id));
  if (missing.length) {
    throw new Error(`chunk-groups: ${missing.join(", ")} ${missing.length === 1 ? "is not a module" : "are not modules"} of this build; name a root by its module id, with forward slashes on every platform (vite.config.ts src(), normalizePath)`);
  }
  const out = new Map<string, string>();
  for (const id of plan.standalone) out.set(id, "modules-standalone");
  const loaded = new Set([...closure(graph, entryIds), ...plan.standalone]);
  const { main, admin, sw } = plan.entries;
  const adminLoaded = closure(graph, [admin]);
  const swLoaded = closure(graph, [sw]);
  for (const id of closure(graph, [main])) {
    if (id === main || out.has(id) || swLoaded.has(id)) continue;
    out.set(id, adminLoaded.has(id) ? "entry-shared" : "entry-first");
  }
  const app = closure(graph, plan.app, loaded);
  for (const id of app) out.set(id, "app-first");
  const before = new Set([...loaded, ...app]);
  const clientStartup = new Set([...closure(graph, [main, ...plan.app]), ...plan.standalone]);
  [...plan.idle].sort().forEach((root, i) => {
    for (const id of closure(graph, [root], before)) if (!out.has(id)) out.set(id, `idle-${i}`);
  });

  for (const [group, ids] of Object.entries(plan.named ?? {})) {
    for (const id of ids) if (graph.getModuleInfo(id) && !out.has(id)) out.set(id, group);
  }

  const mermaid = plan.mermaid;
  if (mermaid) {
    const packageDir = mermaid.slice(0, mermaid.lastIndexOf("/") + 1);
    // Keep the package entry and Vite's lazy import facade separate. Skip dependencies shared with startup and idle.
    for (const id of closure(graph, [mermaid], before)) {
      if (id !== mermaid && id.startsWith(packageDir) && !out.has(id)) out.set(id, "mermaid-runtime");
    }
  }

  // Modules statically reachable from any dynamic import made by an idle-tier chunk stay out of coalesced
  // buckets so idle chunks never inherit a merged bucket (and all its transitive imports) in their preload maps.
  const idleDynamicRoots: string[] = [];
  for (const [id, group] of out) {
    if (!group.startsWith("idle-")) continue;
    const dyn = graph.getModuleInfo(id)?.dynamicallyImportedIds;
    if (dyn?.length) idleDynamicRoots.push(...dyn);
  }
  const idleDynamicClosure = idleDynamicRoots.length ? closure(graph, idleDynamicRoots, before) : undefined;

  for (const [group, spec] of Object.entries(plan.coalesced ?? {})) {
    const rootSet = new Set(spec.roots);
    const excluded = spec.excludeRoots?.length ? closure(graph, spec.excludeRoots, before) : undefined;
    const candidates = new Set<string>();
    const stack = spec.roots.filter((id) => Boolean(graph.getModuleInfo(id)));
    while (stack.length) {
      const id = stack.pop()!;
      if (candidates.has(id) || before.has(id) || out.has(id) || excluded?.has(id) || idleDynamicClosure?.has(id)) continue;
      const info = graph.getModuleInfo(id);
      if (!info) continue;
      if (!rootSet.has(id) && (info.dynamicImporters?.length ?? 0) > 0) continue;
      candidates.add(id);
      stack.push(...info.importedIds);
    }
    // Fixed-point self-contained exclusive-ownership pruning:
    // 1) Every static importer of a kept module must be inside `candidates`, so external chunks (Login,
    //    admin, Settings, Inbox, Knowledge, Machines, idle-*) never acquire a static edge into this bucket.
    // 2) Every static dependency of a kept module must already be in `before` (startup/app-first) or
    //    inside `candidates`, so this bucket never pulls unrelated heavy chunks into preload maps.
    let changed = true;
    while (changed) {
      changed = false;
      for (const id of candidates) {
        const info = graph.getModuleInfo(id);
        const hasExternalImporter = info?.importers?.some((imp) => !candidates.has(imp));
        const hasExternalDep = info?.importedIds.some((dep) => !clientStartup.has(dep) && !candidates.has(dep));
        if (hasExternalImporter || hasExternalDep) {
          candidates.delete(id);
          changed = true;
        }
      }
    }
    for (const id of candidates) out.set(id, group);
  }
  return out;
}

/** Rolldown's output.codeSplitting for `plan`: one group that names each module's chunk, computed once per graph. */
export function codeSplitting(plan: ChunkPlan) {
  const cache = new WeakMap<ModuleGraph, Map<string, string>>();
  const name = (id: string, graph: ModuleGraph) => {
    let groups = cache.get(graph);
    if (!groups) cache.set(graph, (groups = groupOf(plan, graph)));
    return groups.get(id) ?? null;
  };
  return { groups: [{ name, includeDependenciesRecursively: false }] };
}
