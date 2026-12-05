import { useMemo } from "react";
import { t } from "../../../i18n";
import { MermaidBlock } from "../../../ui/Mermaid";
import { traceFlowNodeLabel, traceFlowRelationLabel } from "./traceflow-labels";
import { toMermaidFlowchart } from "./traceflow-mermaid";
import type { TodoJourneyGraph } from "./traceflow-types";

/** Loaded only after the optional Flowchart view is selected; Mermaid itself still loads through ui/Mermaid. */
export function TraceFlowMermaid({ graph }: { graph: TodoJourneyGraph }) {
  const code = useMemo(
    () => toMermaidFlowchart(graph, { nodeLabel: traceFlowNodeLabel, relationLabel: traceFlowRelationLabel }),
    [graph],
  );
  return (
    <div data-testid="todo-traceflow-mermaid" aria-label={t("todo-traceflow.flowchart_view")}>
      <MermaidBlock code={code} />
    </div>
  );
}
