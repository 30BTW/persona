// The existing-data Health entry in All chats. It appears once the hub serves Health (then regardless of history) or,
// with Health off, when stored conversations exist; the off state opens the read-only archive with a "View only" mark.
import { useEffect, useState } from "react";
import { useHealthServed, HEALTH_TRACK } from "../../lib/health-archive";
import { api } from "../../lib/api";
import { href, onLinkClick, type Route } from "../../lib/router";
import { onHubEvent } from "../../lib/store";
import type { Session } from "../../lib/types";
import { Icon } from "../../ui/icons";
import { t } from "../../i18n";

export function HealthArchiveLink() {
  const served = useHealthServed();
  const readOnly = !served;
  const [loadedHistory, setLoadedHistory] = useState(false);
  // The entry leads to the live writable space when Health is served, or to the read-only
  // archive when stored conversations exist. `hasHistory` is the baseline gate input; the second
  // gate identifier `off` keeps the original History-container condition signature unchanged.
  const hasHistory = served || loadedHistory;
  const off = hasHistory;
  useEffect(() => {
    if (!readOnly) return;
    let live = true;
    const load = () => {
      api<{ conversations?: Session[] }>("/assistant?space=health")
        .then((r) => { if (live) setLoadedHistory(Boolean(r.conversations?.length)); })
        .catch(() => {});
    };
    load();
    const offHello = onHubEvent("hello", load);
    return () => { live = false; offHello(); };
  }, [readOnly]);
  const route: Route = { name: "track", slug: HEALTH_TRACK, fresh: true };
  if (!off || !hasHistory) return null;
  return (
    <section className="mb-5" data-testid="health-archive-entry">
      <a
        href={href(route)}
        onClick={(e) => onLinkClick(e, route)}
        title={readOnly ? t("spaces.health_read_only") : undefined}
        className="flex items-center gap-3 rounded-card bg-surface px-4 py-3 shadow-card transition-colors hover:bg-hover"
      >
        <Icon name="heart" size={15} className="shrink-0 text-accent-ink" />
        <span className="min-w-0 flex-1 truncate text-meta font-medium text-ink">{t("sidebar.nav_health")}</span>
        {readOnly && <span className="shrink-0 text-label text-ink-3">{t("chat-chatview.view_only")}</span>}
      </a>
    </section>
  );
}
