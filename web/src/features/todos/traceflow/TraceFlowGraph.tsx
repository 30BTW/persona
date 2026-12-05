import { t } from "../../../i18n";
import { safeWebURL } from "../../../lib/format";
import { conversationPage } from "../../../lib/conversation-page";
import { href, onLinkClick, routeAt, type Route } from "../../../lib/router";
import { cx } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { traceFlowKindLabel, traceFlowNodeLabel, traceFlowRelationLabel, traceFlowStatusLabel } from "./traceflow-labels";
import {
  buildTraceFlowLayout,
  TRACE_FLOW_STATUS_TOKENS,
  traceFlowStatusTone,
  type TraceFlowPresentationNode,
} from "./traceflow-model";
import type { TodoJourneyGraph } from "./traceflow-types";

function safeDeepLink(raw?: string): string | undefined {
  const web = safeWebURL(raw);
  if (web) return web;
  const value = raw?.trim();
  if (!value || /[\u0000-\u001f\u007f]/.test(value)) return undefined;
  if (!value.startsWith("/") || value.startsWith("//") || value.startsWith("/\\")) return undefined;
  return value;
}

function scopedDeepLinkRoute(route: Route | null, manager?: string): Route | null {
  if (!route || !manager) return route;
  if (route.name === "todos" && route.id) return { ...route, manager: route.manager ?? manager };
  if (route.name === "persona" && route.sid) {
    const owner = route.manager ?? manager;
    return conversationPage(route.sid, route.mid, owner, route.at, Boolean(route.mid || owner));
  }
  return route;
}

function TraceFlowNode({ item, column, manager }: { item: TraceFlowPresentationNode; column: string; manager?: string }) {
  const { node, relation, current } = item;
  const label = traceFlowNodeLabel(node);
  const tone = TRACE_FLOW_STATUS_TOKENS[traceFlowStatusTone(node.status)];
  const isTodo = node.kind.trim().toLowerCase() === "todo";
  const deepLink = safeDeepLink(node.deep_link);
  const deepLinkRoute = scopedDeepLinkRoute(deepLink?.startsWith("/") ? routeAt(deepLink) : null, manager);
  // Backend todo ids are globally namespaced (todo:<id>); prefer its real /todos/<id> deep link, with a legacy-id fallback.
  const route: Route | null = isTodo
    ? deepLinkRoute?.name === "todos" ? deepLinkRoute : { name: "todos", id: node.id.replace(/^todo:/, ""), ...(manager ? { manager } : {}) }
    : null;
  const clickableDeepLink = !route && deepLink && (!deepLink.startsWith("/") || deepLinkRoute !== null) ? deepLink : undefined;
  const classes = cx(
    "block min-h-11 min-w-0 rounded-control border px-2.5 py-2 text-left transition-colors focus-visible:outline-2 focus-visible:outline-accent",
    current ? "border-accent bg-accent-tint/40 ring-1 ring-accent/40" : "border-line bg-surface",
    (route || clickableDeepLink) && "hover:bg-hover",
  );
  const content = (
    <>
      <span className="flex min-w-0 items-center gap-2">
        <span aria-hidden className={cx("size-2 shrink-0 rounded-full", tone.dot)} />
        <span className={cx("min-w-0 flex-1 truncate text-meta", current ? "font-semibold text-ink" : "font-medium text-ink")} title={label}>
          {label}
        </span>
        {clickableDeepLink && (
          <Icon name={deepLinkRoute ? "chevronRight" : "external"} size={11} stroke={2} className="shrink-0 text-ink-3" />
        )}
      </span>
      <span className="mt-1.5 flex min-w-0 items-center gap-1.5 pl-4">
        <span className="shrink-0 rounded-chip bg-field px-1.5 py-0.5 text-submeta whitespace-nowrap text-ink-2">
          {traceFlowKindLabel(node.kind)}
        </span>
        {relation && (
          <span className="min-w-0 truncate text-submeta text-ink-3" title={traceFlowRelationLabel(relation)}>
            {traceFlowRelationLabel(relation)}
          </span>
        )}
        <span className={cx("ml-auto shrink-0 text-submeta whitespace-nowrap", tone.text)}>
          {traceFlowStatusLabel(node.status)}
        </span>
      </span>
    </>
  );

  if (route) {
    return (
      <a
        href={href(route)}
        onClick={(event) => onLinkClick(event, route)}
        aria-current={current ? "page" : undefined}
        data-testid="todo-traceflow-node"
        data-node-id={node.id}
        data-column={column}
        data-current={current || undefined}
        className={classes}
      >
        {content}
      </a>
    );
  }
  if (clickableDeepLink) {
    return (
      <a
        href={deepLinkRoute ? href(deepLinkRoute) : clickableDeepLink}
        target={deepLinkRoute ? undefined : "_blank"}
        rel={deepLinkRoute ? undefined : "noreferrer noopener"}
        onClick={deepLinkRoute ? (event) => onLinkClick(event, deepLinkRoute) : undefined}
        data-testid="todo-traceflow-node"
        data-node-id={node.id}
        data-column={column}
        data-current={current || undefined}
        className={classes}
      >
        {content}
      </a>
    );
  }
  return (
    <div data-testid="todo-traceflow-node" data-node-id={node.id} data-column={column} data-current={current || undefined} className={classes}>
      {content}
    </div>
  );
}

function TraceFlowColumn({ column, title, items, manager }: { column: string; title: string; items: TraceFlowPresentationNode[]; manager?: string }) {
  if (items.length === 0) return <div aria-hidden className="hidden md:block" />;
  return (
    <section aria-label={title} data-testid={`todo-traceflow-column-${column}`} className="min-w-0 rounded-control bg-canvas p-2">
      <h3 className="mb-2 px-1 text-submeta font-medium text-ink-3">{title}</h3>
      <div className="flex flex-col gap-2">
        {items.map((item) => <TraceFlowNode key={item.node.id} item={item} column={column} manager={manager} />)}
      </div>
    </section>
  );
}

function FlowConnector({ show, testId }: { show: boolean; testId: string }) {
  if (!show) return <div aria-hidden className="hidden md:block" />;
  return (
    <div aria-hidden data-testid={testId} className="flex items-center justify-center text-ink-3">
      <span className="h-3 w-px bg-line-strong md:hidden" />
      <span className="hidden h-px w-3 bg-line-strong md:block" />
      <Icon name="chevronRight" size={12} stroke={2} className="rotate-90 md:rotate-0" />
    </div>
  );
}

/** Structured, keyboard-accessible default view: origin/blockers → current to-do → outcomes/links. */
export function TraceFlowGraph({ graph, todoId, manager }: { graph: TodoJourneyGraph; todoId: string; manager?: string }) {
  const layout = buildTraceFlowLayout(graph, todoId);
  if (!layout.current) {
    return (
      <div data-testid="todo-traceflow-empty" className="rounded-control bg-canvas p-4 text-center text-meta text-ink-3">
        <p>{t("todo-traceflow.empty")}</p>
        {graph.truncated && <p className="mt-2 text-submeta">{t("todo-traceflow.truncated_hint")}</p>}
      </div>
    );
  }

  return (
    <div role="group" data-testid="todo-traceflow-graph" aria-label={t("todo-traceflow.title")} className="py-2">
      <div className="grid gap-3 md:grid-cols-[minmax(0,1fr)_auto_minmax(0,1fr)_auto_minmax(0,1fr)] md:gap-2">
        <TraceFlowColumn column="origin" title={t("todo-traceflow.origin_column")} items={layout.origin} manager={manager} />
        <FlowConnector show={layout.origin.length > 0} testId="todo-traceflow-origin-connector" />
        <TraceFlowColumn column="current" title={t("todo-traceflow.current_column")} items={[layout.current]} manager={manager} />
        <FlowConnector show={layout.outcomes.length > 0} testId="todo-traceflow-outcome-connector" />
        <TraceFlowColumn column="outcomes" title={t("todo-traceflow.outcomes_column")} items={layout.outcomes} manager={manager} />
      </div>
      {graph.truncated && (
        <div role="status" data-testid="todo-traceflow-truncated" className="mt-3 flex flex-wrap items-center justify-center gap-1.5 text-submeta text-ink-3">
          <span className="rounded-chip bg-field px-1.5 py-0.5 font-medium text-ink-2">{t("todo-traceflow.truncated_more")}</span>
          <span>{t("todo-traceflow.truncated_hint")}</span>
        </div>
      )}
    </div>
  );
}
