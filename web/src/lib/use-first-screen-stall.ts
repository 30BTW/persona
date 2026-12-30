import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import type { FirstScreenPhase } from "../lib/first-screen-watchdog-engine";

export interface FirstScreenRouteReadiness {
  routeKey: string;
  routeReady: boolean;
  criticalDataReady: boolean;
}

interface Controller {
  update(input: FirstScreenRouteReadiness): void;
  dispose(): void;
}

/**
 * Loads the watchdog only inside the authenticated Shell. Offline and route-error states dispose it; returning to
 * the Shell creates a fresh controller, so a login-page wait or an offline interval can never consume its budget.
 */
export function useFirstScreenStall({
  enabled,
  routeKey,
  routeReady,
  criticalDataReady,
}: FirstScreenRouteReadiness & { enabled: boolean }): FirstScreenPhase | null {
  const [phase, setPhase] = useState<FirstScreenPhase | null>(null);
  const controller = useRef<Controller | null>(null);
  const latest = useRef({ routeKey, routeReady, criticalDataReady });
  latest.current = { routeKey, routeReady, criticalDataReady };
  const onStall = useCallback((next: FirstScreenPhase) => setPhase(next), []);
  const onClear = useCallback(() => setPhase(null), []);

  useEffect(() => {
    if (!enabled) return;
    let live = true;
    void import("../views/FirstScreenStallController").then((module) => {
      if (!live) return;
      const created = module.createFirstScreenController({ onStall, onClear });
      controller.current = created;
      created.update(latest.current);
    }).catch(() => {
      // A failed optional diagnostics chunk must never affect the route itself.
    });
    return () => {
      live = false;
      controller.current?.dispose();
      controller.current = null;
    };
  }, [enabled, onStall, onClear]);

  useLayoutEffect(() => {
    if (enabled) controller.current?.update(latest.current);
  }, [enabled, routeKey, routeReady, criticalDataReady]);

  useEffect(() => {
    if (!enabled) setPhase(null);
  }, [enabled]);

  return enabled ? phase : null;
}
