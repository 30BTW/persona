// What only the layout settings ask of the public UI placements: the server's plan for a scope, and whether it can make
// one. The first screen reads and saves placements through ui-placements-client.ts.
import { useSyncExternalStore } from "react";
import { ApiError, api, credentialOwner } from "./api";
import {
  PUBLIC_PATH, capabilities, capabilityListeners, ownerKey, publicPlacementsCapabilities, publicStore, type PublicPlacementCapabilities,
} from "./ui-placements-client";
import { publicPlacementOwner } from "./ui-placements-legacy-compat";
import type { UIPlacementPlan, UIPlacementScope, UIPlacementTemplateState } from "./ui-placements-wire";

function subscribePublicUIPlacementCapabilities(listener: () => void): () => void {
  capabilityListeners.add(listener);
  return () => { capabilityListeners.delete(listener); };
}

export function usePublicUIPlacementsCapabilities(): PublicPlacementCapabilities {
  return useSyncExternalStore(
    subscribePublicUIPlacementCapabilities,
    publicPlacementsCapabilities,
    publicPlacementsCapabilities,
  );
}

/** Read from the public placements for a page that is open. The answer counts only while the same hub and sign-in last. */
async function readPublic<T>(connection: NonNullable<typeof publicStore.live>, path: string, pageSignal?: AbortSignal): Promise<T> {
  const controller = new AbortController();
  const abort = () => controller.abort();
  const signals = [connection.lifetime.signal, pageSignal];
  if (signals.some((signal) => signal?.aborted)) abort();
  else signals.forEach((signal) => signal?.addEventListener("abort", abort, { once: true }));
  try {
    return await api<T>(PUBLIC_PATH + path, {
      signal: controller.signal,
      priority: "low",
      skipManagerSelection: true,
      isAuthContextCurrent: () =>
        !controller.signal.aborted && connection.credential === credentialOwner() && publicStore.live === connection,
    });
  } finally {
    signals.forEach((signal) => signal?.removeEventListener("abort", abort));
  }
}

/** What Web shows with each of the two built-in templates, for a hub that offers them. */
export async function fetchWebTemplates(signal?: AbortSignal): Promise<Required<Pick<UIPlacementTemplateState, "standard" | "compact">>> {
  const connection = publicStore.live;
  if (!connection?.readView.includes("&templates=1") || publicStore.readOnly) {
    throw new ApiError(404, "Layout templates are unavailable", { code: "unsupported" });
  }
  const answer = await readPublic<{ web_template?: UIPlacementTemplateState }>(
    connection, connection.readView.replace("&templates=1", "&templates=layouts"), signal,
  );
  const { standard, compact } = answer?.web_template ?? {};
  if (!Array.isArray(standard) || !Array.isArray(compact)) throw new Error("Invalid layout templates response");
  return { standard, compact };
}

/**
 * Fetch a stateless server-computed diff plan (`ui_placements_plan_v1`) for one scope against the current
 * recommendation. Preserves the active public GET negotiation parameters.
 */
export async function fetchPublicUIPlacementPlan(options: {
  scope: UIPlacementScope;
  signal?: AbortSignal;
}): Promise<UIPlacementPlan> {
  const connection = publicStore.live;
  if (!capabilities.planV1 || !connection || publicStore.readOnly) {
    throw new ApiError(404, "UI placement plans are unavailable", { code: "unsupported" });
  }
  const params = new URLSearchParams(connection.view.startsWith("?") ? connection.view.slice(1) : "");
  params.set("scope", options.scope);
  params.set("source", "recommendation");
  const plan = await readPublic<UIPlacementPlan>(connection, `/plan?${params.toString()}`, options.signal);
  const planOwner = publicPlacementOwner(plan?.owner);
  if (
    !plan ||
    !planOwner ||
    ownerKey(planOwner) !== ownerKey(connection.owner) ||
    typeof plan.revision !== "string" ||
    plan.revision === "" ||
    typeof plan.plan_digest !== "string" ||
    plan.plan_digest === "" ||
    plan.scope !== options.scope ||
    plan.source?.kind !== "recommendation" ||
    !Array.isArray(plan.changes) ||
    (plan.timeline_changes !== undefined && !Array.isArray(plan.timeline_changes))
  ) {
    throw new Error("Invalid public UI placement plan response");
  }
  return plan;
}
