import { Suspense, useEffect, useState } from "react";
import { t } from "../../../i18n";
import { lazyPage } from "../../../lib/lazy-page";
import { Button, Spinner } from "../../../ui/atoms";
import { shouldOfferTraceFlowMermaid } from "./traceflow-model";
import { TraceFlowGraph } from "./TraceFlowGraph";
import type { TodoJourneyGraph } from "./traceflow-types";

const TraceFlowMermaid = lazyPage(() => import("./TraceFlowMermaid").then((module) => module.TraceFlowMermaid));

type View = "layers" | "flowchart";

/**
 * Fetch-free relationship content for VisualCanvas. The canvas owns the section shell, collapse and fullscreen;
 * this component owns only the relationship perspective's local structured/flowchart presentation choice.
 */
export function TodoTraceFlowSection({ graph, todoId, manager }: { graph: TodoJourneyGraph; todoId: string; manager?: string }) {
  const [view, setView] = useState<View>("layers");
  useEffect(() => setView("layers"), [todoId, manager]);

  const complex = shouldOfferTraceFlowMermaid(graph, todoId);
  const shownView: View = complex ? view : "layers";

  return (
    <div data-testid="todo-traceflow-section">
      {complex && (
        <div className="mb-2 flex justify-end">
          <div role="group" aria-label={t("todo-traceflow.view_label")} className="flex shrink-0 gap-1 rounded-control bg-field p-0.5">
            <Button
              tone="quiet"
              size="sm"
              testId="todo-traceflow-layers-view"
              aria-pressed={shownView === "layers"}
              onClick={() => setView("layers")}
              className={shownView === "layers" ? "bg-surface text-ink shadow-btn" : undefined}
            >
              {t("todo-traceflow.layers_view")}
            </Button>
            <Button
              tone="quiet"
              size="sm"
              testId="todo-traceflow-flowchart-view"
              aria-pressed={shownView === "flowchart"}
              onClick={() => setView("flowchart")}
              className={shownView === "flowchart" ? "bg-surface text-ink shadow-btn" : undefined}
            >
              {t("todo-traceflow.flowchart_view")}
            </Button>
          </div>
        </div>
      )}

      {shownView === "flowchart" ? (
        <Suspense fallback={
          <div role="status" className="flex items-center gap-2 rounded-control bg-canvas p-4 text-meta text-ink-3">
            <Spinner size={12} />
            <span>{t("todo-traceflow.loading")}</span>
          </div>
        }>
          <TraceFlowMermaid graph={graph} />
        </Suspense>
      ) : (
        <TraceFlowGraph graph={graph} todoId={todoId} manager={manager} />
      )}
    </div>
  );
}
