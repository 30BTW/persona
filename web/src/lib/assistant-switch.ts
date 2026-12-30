import { t } from "../i18n";
import { chooseManager } from "./manager-choice";
import type { Manager } from "./managers";
import { routeAfterSwitch } from "./persona-nav";
import { refreshReadiness } from "./readiness";
import { navigate, type Route } from "./router";
import { toast } from "../ui/atoms";

/** Makes `m` the current assistant and shows the page that is its own: a page about one thing of the assistant left
 *  behind goes back to that thing's list (lib/persona-nav.ts routeAfterSwitch). */
export function switchAssistant(m: Manager, route: Route) {
  chooseManager(m.id);
  const to = routeAfterSwitch(route);
  if (to) {
    if (route.name === "extension") navigate(to, true);
    else navigate(to);
  }
  void refreshReadiness({ force: true });
  toast(t("sidebar.switched_to", { name: m.name }), "ok");
}
