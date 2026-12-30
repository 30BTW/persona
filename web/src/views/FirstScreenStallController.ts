import { appSocketReady, isOpen, onAppSocket, onAppSocketOpen } from "../lib/store";
import {
  FirstScreenWatchdog,
  firstScreenPhase,
  newAnonymousNavigationID,
  type FirstScreenPhase,
} from "../lib/first-screen-watchdog-engine";
import {
  DiagnosticReportQueue,
  startDiagnosticReportQueue,
} from "../lib/diagnostic-report-queue";
import type { FirstScreenRouteReadiness } from "../lib/use-first-screen-stall";

export interface FirstScreenController {
  update(input: FirstScreenRouteReadiness): void;
  dispose(): void;
}

/** Event-driven Shell controller. No DOM polling, global interval or unauthenticated page mount. */
export function createFirstScreenController({
  onStall,
  onClear,
}: {
  onStall: (phase: FirstScreenPhase) => void;
  onClear: () => void;
}): FirstScreenController {
  const queue = new DiagnosticReportQueue();
  const stopQueue = startDiagnosticReportQueue(queue);
  let disposed = false;
  let routeKey = "";
  let input: FirstScreenRouteReadiness = { routeKey: "", routeReady: false, criticalDataReady: false };

  const watchdog = new FirstScreenWatchdog({
    navigationId: newAnonymousNavigationID(),
    visible: document.visibilityState === "visible",
    onStall: (phase, id) => {
      onStall(phase);
      queue.enqueue(
        { reason: "first_screen_stall", phase, nav_id: id },
        `first_screen_stall:${id}`,
      );
    },
  });

  const sync = () => {
    if (disposed) return;
    const readiness = {
      routeReady: input.routeReady,
      socketOpen: isOpen(),
      helloReceived: appSocketReady(),
      criticalDataReady: input.criticalDataReady,
    };
    watchdog.update(readiness);
    if (firstScreenPhase(readiness) === null) onClear();
  };

  const offHello = onAppSocket(() => sync());
  const offOpen = onAppSocketOpen(sync);
  const onVisibility = () => watchdog.setVisible(document.visibilityState === "visible");
  document.addEventListener("visibilitychange", onVisibility);

  return {
    update(next) {
      if (disposed) return;
      if (routeKey !== next.routeKey) {
        routeKey = next.routeKey;
        watchdog.setNavigation(newAnonymousNavigationID());
        onClear();
      }
      input = next;
      sync();
    },
    dispose() {
      if (disposed) return;
      disposed = true;
      offHello();
      offOpen();
      document.removeEventListener("visibilitychange", onVisibility);
      watchdog.dispose();
      stopQueue();
    },
  };
}
