// Collapsible "Snoozed" section rendered at the bottom of the Agents sidebar (#44352).
import { t } from "../../i18n";
import { sessionRowKey } from "../../lib/child-sessions";
import { formatSnoozeWakeTime } from "../../lib/session-snooze";
import type { Session } from "../../lib/types";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { PHONE, useMedia } from "../../lib/viewport";
import { Icon } from "../../ui/icons";
import { rowKey, Section, type GoFn, type RegFn, type RowMenuFn } from "../SidebarParts";
import { NAV_SIDEBAR_AGENTS_SNOOZED, projectSidebarAgents } from "../sidebar-placements";
import { useSidebarRows } from "../sidebar-rows-surface";
import { WindowedRows } from "../WindowedRows";

export interface SnoozedAgentsSectionProps {
  sessions: Session[];
  folded: boolean;
  onToggle: () => void;
  activeKey: string;
  reg: RegFn;
  hover: (k: string | null) => void;
  go: GoFn;
  onRowMenu: RowMenuFn;
  "data-ui-placement"?: string;
}

export function SnoozedAgentsSection({
  sessions,
  folded,
  onToggle,
  activeKey,
  reg,
  hover,
  go,
  onRowMenu,
}: SnoozedAgentsSectionProps) {
  const { SessionRow } = useSidebarRows();
  const placements = usePublicUIPlacements();
  const formFactor = useMedia(PHONE) ? "compact" : "regular";
  const agentsPlacement = projectSidebarAgents(placements, formFactor);
  if (!agentsPlacement.showSnoozed || sessions.length === 0) return null;
  return (
    <>
      {agentsPlacement.showSnoozed && (
        <Section
          placementId={NAV_SIDEBAR_AGENTS_SNOOZED}
          title={<span className="flex items-center gap-1"><Icon name="clock" size={10} stroke={2.2} />{t("sidebar.snoozed_section")}</span>}
          folded={folded}
          onToggle={onToggle}
          right={
            <span title={t("sidebar.agent_count", { count: sessions.length })} className="inline-block min-w-4 text-right text-label text-ink-3 tabular-nums">
              <span aria-hidden>{sessions.length}</span>
              <span className="sr-only">{t("sidebar.agent_count", { count: sessions.length })}</span>
            </span>
          }
        >
          <WindowedRows items={sessions} holds={(s) => rowKey(s) === activeKey} render={(s) => {
            const key = sessionRowKey(s.machine_id, s.session_id);
            const wake = formatSnoozeWakeTime(s.snoozed_until);
            return (
              <SessionRow
                key={key}
                s={s}
                k={key}
                reg={reg}
                hover={hover}
                active={activeKey === key}
                to={{ name: "session", mid: s.machine_id, sid: s.session_id }}
                go={go}
                onMenu={onRowMenu}
                hint={wake ? t("sidebar.snoozed_until_hint", { time: wake }) : undefined}
              />
            );
          }} />
        </Section>
      )}
    </>
  );
}
