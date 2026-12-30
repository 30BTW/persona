// Existing Health data stays in the permanent Core read-only archive (#13430, #41609).
// This file owns the Health routing rule and reads only the hub's `module.health` flag; it never imports a feature module.
import { useSyncExternalStore } from "react";
import { hubServes, moduleFeature, subscribeHubState } from "../core/module-host";
import type { Route } from "./router";

export const HEALTH_TRACK = "health";

const healthFeature = moduleFeature(HEALTH_TRACK);

function healthServed(): boolean {
  // Default-off like the retired built-in module: only a live hello (or the selected manager's list) advertising both
  // MODULES_FEATURE and module.health unlocks the writable space. The browser's old `persona.modules.off` switch is
  // intentionally not read: no Web Health module is registered, and a stale value cannot lock the space.
  return hubServes(healthFeature, undefined, undefined, true);
}

/** Whether the built-in Health space must use its read-only default-panel view. The legacy built-in Web Health
 *  module is retired (#41609), so stored Health conversations, reports, memory, and history always stay readable,
 *  while a live hub advertising `module.health` (claimed Health extension) unlocks the writable Health space. */
export function healthReadOnly(slug: string): boolean {
  return slug === HEALTH_TRACK && !healthServed();
}

/** Whether the permanent Health archive guard is active, without a session row or its space in hand.
 *  Cold-start entry points (/s/..., /persona/...) wait for the initial session list (`!s.loaded`) before mounting
 *  a writable chat view so stored Health conversations redirect cleanly to the read-only archive. */
export function healthModuleOff(): boolean {
  return !healthServed();
}

/** Re-renders callers as the hub flag (or selected manager's flags) changes without a page reload. */
export function useHealthServed(): boolean {
  return useSyncExternalStore(subscribeHubState, healthServed, healthServed);
}

/** The track route for a Health address under both `/health/…` and `/tracks/health/…`; a real conversation keeps its
 *  message anchor (`?at=`), while the space home never carries one. */
export function healthTrackRoute(path: readonly string[], at?: string): Route {
  const fresh = !path.length || (path[0] === "new" && !path[1]);
  return {
    name: "track",
    slug: HEALTH_TRACK,
    ...(fresh ? { fresh: true } : { sid: path[0] }),
    ...(at && !fresh ? { at } : {}),
  };
}

/** The read-only route for an old Health address, or null when the hub serves Health (or it is not Health).
 *  Both /health and its /tracks/health alias are accepted so bookmarks always land on the permanent archive.
 *  A message link's `at` survives the move, so the archive opens at that message. */
export function healthReadOnlyRoute(segments: readonly string[], at?: string): Route | null {
  if (!healthReadOnly(HEALTH_TRACK)) return null;
  if (segments[0] === HEALTH_TRACK) return healthTrackRoute(segments.slice(1), at);
  if (segments[0] === "tracks" && segments[1] === HEALTH_TRACK) return healthTrackRoute(segments.slice(2), at);
  return null;
}
