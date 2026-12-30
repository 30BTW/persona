// A page that reads the current assistant's things once when it opens (lib/persona-nav.ts reopensOnSwitch) opens again
// for another assistant made current, or for the default when a kept pick left the roster: what it shows and what it
// sends are the current one's, never the last one's.
import { Fragment, useLayoutEffect, type ReactNode } from "react";
import { useChosenManager } from "../lib/manager-choice";
import { reopensOnSwitch } from "../lib/persona-nav";
import type { Route } from "../lib/router";

export function PerAssistant({ route, children, commitRouteKey, onRouteCommit }: {
  route: Route;
  children: ReactNode;
  /** Shell readiness probe: these props commit only with the route content inside Suspense. */
  commitRouteKey?: string;
  onRouteCommit?: (routeKey: string) => void;
}) {
  const picked = useChosenManager();
  useLayoutEffect(() => {
    if (commitRouteKey !== undefined) onRouteCommit?.(commitRouteKey);
  }, [commitRouteKey, onRouteCommit]);
  return reopensOnSwitch(route) ? <Fragment key={picked ?? ""}>{children}</Fragment> : <>{children}</>;
}
