// Minimal first-screen wrapper for Agent multi-select.
// Keeps a single stable AgentSelectionContext.Provider mounted across idle -> active transitions
// while lazy-loading the controller + batch bar as a sibling so the Agents list never remounts.
import { lazy, Suspense, useCallback, useMemo, useState, type ReactNode, type RefObject } from "react";
import { AgentSelectionContext, type AgentSelectionController } from "../../lib/agent-selection-context";
import type { Session } from "../../lib/types";

const LazyRuntime = lazy(() => import("./AgentSelectionRuntime").then((m) => ({ default: m.AgentSelectionRuntime })));

export function AgentSelectionScope({
  disabled,
  visibleSessions,
  scopeKey,
  containerRef,
  compact = false,
  children,
}: {
  disabled?: boolean;
  visibleSessions?: readonly Session[];
  scopeKey?: string;
  containerRef?: RefObject<HTMLElement | null>;
  compact?: boolean;
  children: (selection: AgentSelectionController, bar: ReactNode) => ReactNode;
}) {
  const [entry, setEntry] = useState<{ on: boolean; s: Session | null }>({ on: false, s: null });
  const [live, setLive] = useState<AgentSelectionController | null>(null);
  const start = useCallback((s: Session) => setEntry({ on: true, s }), []);
  const clear = useCallback(() => setEntry((prev) => (prev.s ? { on: prev.on, s: null } : prev)), []);
  const idle = useMemo(() => ({ active: false, isSelected: () => false, enter: start, toggle: () => {} }) as unknown as AgentSelectionController, [start]);
  const controller = live ?? idle;

  return (
    <AgentSelectionContext.Provider value={controller}>
      {children(
        controller,
        entry.on ? (
          <Suspense fallback={null}>
            <LazyRuntime
              initial={entry.s}
              onConsumedInitial={clear}
              onController={setLive}
              disabled={disabled}
              visibleSessions={visibleSessions}
              scopeKey={scopeKey}
              containerRef={containerRef}
              compact={compact}
            />
          </Suspense>
        ) : null,
      )}
    </AgentSelectionContext.Provider>
  );
}
