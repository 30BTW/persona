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

/** One tier in the DAG of consolidated static-only shared buckets (`ChunkPlan.sharedTiers`).
 *  Tiers run in order; modules in a tier may only statically depend on `clientStartup`, modules already placed in
 *  earlier tiers (or `allowGroups`), or modules in the same bucket (fixed-point pruned). */
export interface SharedTier {
  /** Maps an eligible module id to its shared bucket name, or null/undefined to leave it unassigned in this tier. */
  readonly match: (id: string) => string | null | undefined;
  /** Optional already-assigned group names (e.g. small named chunks like `parts`) that this tier may statically import. */
  readonly allowGroups?: readonly string[];
  /** When set, restricts this tier to static-only modules inside the static closure of these roots (e.g. `earlyEntryIds`),
   *  exempting them from `sharedExcludes.protectedRoots` while still enforcing `strictProtectedRoots`, `admin`, `sw`,
   *  `idle`, and `heavy*` exclusions. */
  readonly onlyWithinRoots?: readonly string[];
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
  /** Modules whose static closures or matching ids stay out of `sharedTiers`. */
  sharedExcludes?: {
    /** First-screen / standalone roots whose static closures never enter ANY `sharedTiers` bucket (not even
     *  `onlyWithinRoots` tiers) so startup budgets and `startupGaps` remain completely isolated. */
    readonly strictProtectedRoots?: readonly string[];
    /** Roots whose static closures must not enter general `sharedTiers` (e.g. early/after-paint roots so those
     *  tiers never pull `client-rest` shared buckets). An explicit `onlyWithinRoots` tier may still coalesce modules
     *  within its own root closure. */
    readonly protectedRoots?: readonly string[];
    /** Modules whose own `dynamicallyImportedIds` closures also stay in `protectedRoots` (e.g. `views/after-paint.tsx`). */
    readonly protectedDynamicRoots?: readonly string[];
    /** Heavy or isolated module ids that neither enter `sharedTiers` nor may be statically imported by any
     *  `sharedTiers` bucket. Unlike `protectedRoots`, this does not taint their tiny leaf dependencies. */
    readonly heavyIds?: readonly string[];
    /** Predicate matching heavy/isolated module ids that neither enter `sharedTiers` nor may be statically imported
     *  by any `sharedTiers` bucket. */
    readonly heavyTest?: (id: string) => boolean;
  };
  /** Ordered DAG tiers for consolidating fragmented static-only modules beyond startup, idle, admin, sw and coalesced
   *  buckets into cohesive, cacheable shared chunks without cycles or unrelated heavy pull-ins. */
  sharedTiers?: readonly SharedTier[];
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

  if (plan.sharedTiers?.length) {
    // Walk the reachable module graph from entries (following static and dynamic edges) so we can classify
    // unassigned static-only modules into ordered DAG shared tiers without touching startup/idle/admin/sw/heavy code.
    const reachable = new Set<string>();
    const walkStack = [...entryIds, ...plan.app, ...plan.idle, ...plan.standalone];
    while (walkStack.length) {
      const id = walkStack.pop()!;
      if (reachable.has(id)) continue;
      const info = graph.getModuleInfo(id);
      if (!info) continue;
      reachable.add(id);
      walkStack.push(...info.importedIds);
      if (info.dynamicallyImportedIds?.length) walkStack.push(...info.dynamicallyImportedIds);
    }

    // Keep modules reachable from main / standalone / admin / strict protected roots out of ALL shared tiers so
    // first-screen, standalone pages, and admin assets never pull any shared bucket.
    const strictDynamicSeed: string[] = [];
    for (const id of [main, ...plan.standalone]) {
      const dyn = graph.getModuleInfo(id)?.dynamicallyImportedIds;
      if (dyn?.length) strictDynamicSeed.push(...dyn);
    }
    const mainLoaded = closure(graph, [main]);
    const adminDynamicSeed: string[] = [];
    for (const id of adminLoaded) {
      if (mainLoaded.has(id)) continue;
      const dyn = graph.getModuleInfo(id)?.dynamicallyImportedIds;
      if (dyn?.length) adminDynamicSeed.push(...dyn);
    }
    const adminDynamicClosure = adminDynamicSeed.length ? closure(graph, adminDynamicSeed, before) : undefined;
    const strictSeed = [
      ...strictDynamicSeed,
      ...(plan.sharedExcludes?.strictProtectedRoots ?? []),
    ].filter((id) => Boolean(graph.getModuleInfo(id)));
    const strictProtectedClosure = strictSeed.length ? closure(graph, strictSeed, before) : undefined;

    const protectedDynamicSeed: string[] = [];
    for (const id of plan.sharedExcludes?.protectedDynamicRoots ?? []) {
      const dyn = graph.getModuleInfo(id)?.dynamicallyImportedIds;
      if (dyn?.length) protectedDynamicSeed.push(...dyn);
    }
    const protectedSeed = [
      ...protectedDynamicSeed,
      ...(plan.sharedExcludes?.protectedRoots ?? []),
    ].filter((id) => Boolean(graph.getModuleInfo(id)));
    const protectedClosure = protectedSeed.length ? closure(graph, protectedSeed, before) : undefined;
    const heavyIds = new Set(plan.sharedExcludes?.heavyIds ?? []);
    const heavyTest = plan.sharedExcludes?.heavyTest;
    const isHeavy = (id: string) => heavyIds.has(id) || Boolean(heavyTest?.(id));

    // Helper: compute non-heavy subset of a static closure that can be safely depended on by shared tiers without
    // cycles or heavy pull-ins (since the closure itself never statically imports any later shared tier).
    const safeFromClosure = (c: ReadonlySet<string> | undefined, baseAllowed: ReadonlySet<string>): Set<string> => {
      const safe = new Set<string>();
      if (!c) return safe;
      for (const id of c) {
        if (out.has(id) || idleDynamicClosure?.has(id) || adminDynamicClosure?.has(id)) continue;
        if (isHeavy(id)) continue;
        safe.add(id);
      }
      let pruned = true;
      while (pruned) {
        pruned = false;
        for (const id of safe) {
          const info = graph.getModuleInfo(id);
          const reachesUnsafe = info?.importedIds.some((dep) => !baseAllowed.has(dep) && !safe.has(dep));
          if (reachesUnsafe) {
            safe.delete(id);
            pruned = true;
          }
        }
      }
      return safe;
    };

    const safeStrict = safeFromClosure(strictProtectedClosure, clientStartup);
    const allowedDeps = new Set<string>([...clientStartup, ...safeStrict]);
    const byGroup = new Map<string, string[]>();
    for (const [id, g] of out) {
      let list = byGroup.get(g);
      if (!list) byGroup.set(g, (list = []));
      list.push(id);
    }

    for (const tier of plan.sharedTiers) {
      const withinClosure = tier.onlyWithinRoots?.length
        ? closure(graph, tier.onlyWithinRoots.filter((id) => Boolean(graph.getModuleInfo(id))), before)
        : undefined;
      const tierAllowed = new Set<string>(allowedDeps);
      // General (non-scoped) tiers may also depend on remaining non-heavy modules in `protectedClosure`, since those
      // modules will never enter any general tier.
      if (!withinClosure && protectedClosure) {
        for (const id of safeFromClosure(protectedClosure, tierAllowed)) tierAllowed.add(id);
      }
      for (const g of tier.allowGroups ?? []) {
        for (const id of byGroup.get(g) ?? []) tierAllowed.add(id);
      }

      const buckets = new Map<string, Set<string>>();
      for (const id of reachable) {
        if (
          before.has(id) ||
          out.has(id) ||
          idleDynamicClosure?.has(id) ||
          adminDynamicClosure?.has(id) ||
          strictProtectedClosure?.has(id) ||
          isHeavy(id)
        ) continue;
        if (withinClosure ? !withinClosure.has(id) : protectedClosure?.has(id)) continue;
        const info = graph.getModuleInfo(id);
        if (!info) continue;
        // Static-only modules only: dynamic import entries stay in their own lazy chunks (or explicit coalesced buckets).
        if ((info.dynamicImporters?.length ?? 0) > 0) continue;
        // Never absorb a module statically imported by admin, sw, idle, or strict protected closures (nor by
        // `protectedClosure` in a general tier).
        if (
          info.importers?.some(
            (imp) =>
              adminLoaded.has(imp) ||
              adminDynamicClosure?.has(imp) ||
              swLoaded.has(imp) ||
              idleDynamicClosure?.has(imp) ||
              strictProtectedClosure?.has(imp) ||
              (!withinClosure && protectedClosure?.has(imp)),
          )
        ) {
          continue;
        }
        const bucketName = tier.match(id);
        if (!bucketName) continue;
        let set = buckets.get(bucketName);
        if (!set) buckets.set(bucketName, (set = new Set()));
        set.add(id);
      }

      // Fixed-point dependency closure per bucket: every static dependency of a kept module must already live in
      // `tierAllowed` (clientStartup + strictly earlier tiers + allowGroups) or inside this same bucket.
      // This guarantees zero circular chunk dependencies and prevents pulling heavy/excluded libraries into shared buckets.
      for (const [bucketName, set] of buckets) {
        let changed = true;
        while (changed) {
          changed = false;
          for (const id of set) {
            const info = graph.getModuleInfo(id);
            const hasDisallowedDep = info?.importedIds.some((dep) => !tierAllowed.has(dep) && !set.has(dep));
            if (hasDisallowedDep) {
              set.delete(id);
              changed = true;
            }
          }
        }
        if (set.size < 2) continue;
        for (const id of set) {
          out.set(id, bucketName);
          allowedDeps.add(id);
          let list = byGroup.get(bucketName);
          if (!list) byGroup.set(bucketName, (list = []));
          list.push(id);
        }
      }
    }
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
