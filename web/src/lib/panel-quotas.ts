// Quota answers for the unified model panel's rail (SessionModelPanel, AssistantModelPanel): each provider's gateway
// quota from GET /api/v1/launchers/{name}/quota, falling back to the live local subscription window (useUsageWindows)
// for plain local `codex` / `claude` / `agy` launchers so the rail matches the sidebar's subscription bars.
import { useEffect, useMemo, useRef, useState } from "react";
import { api, enc, pastHub } from "./api";
import { isExecutionProviderId } from "./execution-id";
import type { LauncherQuotaAnswer } from "./quota";
import { useStore } from "./store";
import { canonicalUsageProvider, liveAccounts, tightestRemaining, useUsageWindows, type UsageAccount, type UsageWindow } from "./usage-windows";

export interface QuotaLauncher {
  name: string;
  agent?: string;
  agent_type?: string;
  base_url?: string;
  /** Where the launcher comes from ("zshrc" | "path" | "persona" | "builtin" | "orca" | "external" | …). */
  source?: string;
  /** "api" for a Persona-managed direct API provider. */
  kind?: string;
}

/**
 * Launcher sources whose quota the core endpoint cannot infer a gateway+key for: runtime/bridge launchers (Orca's
 * orca-* synthesized by the Orca bridge), the built-in default Claude, external adapters and the desktop-app
 * launchers. The rail skips these requests and uses the local subscription-window fallback (localSubscriptionQuota).
 * A known plain `claude` entry without one of those sources is still queried: its machine snapshot or shell wrapper
 * may provide cached quota, and the manager answers 200 `{unsupported:true}` when no gateway exists. Before the
 * launcher list is available, plain `claude` is the common built-in default, so the speculative poll is skipped.
 * A launcher that advertises a base_url is always queried: it has a gateway the node can read.
 */
const GATEWAYLESS_QUOTA_SOURCES = new Set(["orca", "builtin", "external", "claude_desktop", "codex_app", "agy", "agy-remote", "antigravity-desktop"]);

/** True when the panel should not poll GET /launchers/{name}/quota for this provider's known gatewayless state. */
export function quotaFetchSkipped(name: string, launcher?: QuotaLauncher | null): boolean {
  if (!name || isExecutionProviderId(name)) return true;
  if (launcher?.base_url) return false;
  if (launcher?.source && GATEWAYLESS_QUOTA_SOURCES.has(launcher.source)) return true;
  const agent = (launcher?.agent_type || launcher?.agent || "").toLowerCase();
  if (agent === "agy" || agent === "antigravity") return true;
  if (name === "claude" && !launcher) return true;
  return false;
}

/** Provider name for matching a local subscription account ("codex" | "claude" | "agy" | "antigravity"), matching unconnectedUsageProviders. */
export function localLauncherProvider(id: string, launcher?: QuotaLauncher): string {
  return (launcher?.agent_type || launcher?.agent || id).toLowerCase();
}

const WEEKLY_LABEL_RE = /^(?:7d|1w)$|week|周|週/i;

function canonicalLocalProvider(provider: string): string {
  const canonical = canonicalUsageProvider(provider);
  return canonical === "antigravity-desktop" ? "antigravity" : canonical;
}

function selectLocalWindows(windows: readonly UsageWindow[]): readonly UsageWindow[] {
  const plan = windows.filter((w) => !w.model?.trim());
  if (plan.length) return plan;
  const byModel = new Map<string, UsageWindow[]>();
  for (const w of windows) {
    const key = w.model!.trim().toLowerCase();
    const list = byModel.get(key);
    if (list) list.push(w);
    else byModel.set(key, [w]);
  }
  let bestPool: UsageWindow[] | undefined;
  let bestTight: ReturnType<typeof tightestRemaining> | undefined;
  let bestWeekly = false;
  for (const pool of byModel.values()) {
    const tight = tightestRemaining({ windows: pool });
    const hasWeekly = pool.some((w) => WEEKLY_LABEL_RE.test(w.label.trim()));
    if (
      !bestPool ||
      tight.headroom > bestTight!.headroom ||
      (tight.headroom === bestTight!.headroom &&
        (tight.remaining > bestTight!.remaining ||
          (tight.remaining === bestTight!.remaining &&
            ((!tight.paused && bestTight!.paused) ||
              (tight.paused === bestTight!.paused && hasWeekly && !bestWeekly)))))
    ) {
      bestPool = pool;
      bestTight = tight;
      bestWeekly = hasWeekly;
    }
  }
  return bestPool ?? [];
}

/** Converts an unambiguous live local subscription account for `provider` ("codex" | "claude" | "antigravity") on
 *  `machineName` into a `LauncherQuotaAnswer` for the model panel rail. When `options` supplies `(machineId, launcherName)`
 *  and accounts advertise server-owned `machine_launchers` bindings, prefers an unambiguous launcher binding before
 *  falling back to the single-account rule. Never guesses when multiple local accounts match. */
export function localSubscriptionQuota(
  accounts: readonly UsageAccount[],
  provider: string,
  machineName?: string,
  options?: { machineId?: string; launcherName?: string },
): LauncherQuotaAnswer | undefined {
  const canonical = canonicalLocalProvider(provider);
  if (canonical !== "codex" && canonical !== "claude" && canonical !== "antigravity") return undefined;
  const live = accounts.filter((a) => a.local && !a.stale && canonicalUsageProvider(a.provider) === canonical);
  const machineId = options?.machineId?.trim();
  const launcherName = options?.launcherName?.trim();
  const bound = machineId && launcherName
    ? live.filter((a) => a.machine_launchers?.[machineId]?.includes(launcherName))
    : [];
  const matched = bound.length > 0
    ? bound
    : live.filter((a) => !machineName || !a.machines?.length || a.machines.includes(machineName));
  if (matched.length !== 1) return undefined;
  const acct = matched[0];
  const budget = selectLocalWindows(acct.windows).map((w) => ({
    label: w.label,
    used_ratio: Math.min(Math.max(w.used_percent, 0), 100) / 100,
    resets_at: w.resets_at,
  }));
  if (!budget.length) return undefined;
  return {
    checked_at: acct.sampled_at,
    quota: {
      gateway: acct.provider,
      gateway_name: acct.name,
      budget,
    },
  };
}

export function usePanelQuotas(mid: string, providers: readonly { id: string }[], launchers?: readonly QuotaLauncher[] | null): Readonly<Record<string, LauncherQuotaAnswer>> {
  const [fetched, setFetched] = useState<Readonly<Record<string, LauncherQuotaAnswer>>>({});
  const usage = useUsageWindows();
  const machineName = useStore((s) => s.machines.find((m) => m.id === mid)?.name);
  const providerIDs = JSON.stringify(providers.map((p) => p.id));
  // The effect's identity stays on the provider ids (a launcher-list refresh must not refetch every quota); the
  // latest launcher metadata is read through the ref to decide which providers have no inferable gateway.
  const launchersRef = useRef(launchers);
  launchersRef.current = launchers;

  useEffect(() => {
    if (!mid) return;
    let dead = false;
    setFetched({});
    for (const name of JSON.parse(providerIDs) as string[]) {
      const launcher = launchersRef.current?.find((x) => x.name === name);
      if (quotaFetchSkipped(name, launcher)) continue; // unsupported source: the local subscription fallback draws the rail
      // No refresh=1: the hub's one-minute answer is the cheap read; unsupported gateways simply draw no bar.
      api<LauncherQuotaAnswer>(`/launchers/${enc(name)}/quota?machine=${enc(mid)}`, { timeout: pastHub(45_000) })
        .then((answer) => {
          if (!dead) setFetched((was) => ({ ...was, [name]: answer }));
        })
        .catch(() => {});
    }
    return () => {
      dead = true;
    };
    // providerIDs stands for the launchers, not every model-list refresh.
  }, [mid, providerIDs]);

  return useMemo(() => {
    const live = liveAccounts(usage);
    if (!live.length) return fetched;
    const out: Record<string, LauncherQuotaAnswer> = { ...fetched };
    for (const { id } of providers) {
      if (!id || isExecutionProviderId(id) || out[id]?.quota) continue;
      const l = launchers?.find((x) => x.name === id);
      if (l?.base_url) continue;
      const local = localSubscriptionQuota(live, localLauncherProvider(id, l), machineName, { machineId: mid, launcherName: id });
      if (local) out[id] = local;
    }
    return out;
  }, [fetched, usage, providers, launchers, machineName, mid]);
}
