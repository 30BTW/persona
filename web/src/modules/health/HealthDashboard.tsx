import { useEffect, useId, useState, type ReactNode, type RefObject } from "react";
import { t } from "../../i18n";
import type { Track } from "../../lib/tracks";
import { Button, IconButton, Menu, useMenu } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { lazyOverlay } from "../../views/LazyOverlay";
import { HealthItemsAsk, HealthItemsEditor } from "./HealthItems";
import { HealthMemory } from "./HealthMemory";
import { HealthReports } from "./HealthReports";
import { HealthTodayCards } from "./HealthToday";
import type { HealthIntake } from "./useHealthIntake";
import type { HealthItems } from "./useHealthItems";

const HealthDispatchDialog = lazyOverlay(() => import("./HealthDispatchDialog").then((m) => m.HealthDispatchDialog));

export function HealthDashboard({ panel, overlay, onClose, items, intake, mid, error, reportsVersion, uploadButton, healthTrack, onTrackChange, pillMid, reload }: {
  panel: RefObject<HTMLElement | null>;
  overlay: boolean;
  onClose: () => void;
  items: HealthItems;
  intake: HealthIntake;
  mid?: string;
  error: string;
  reportsVersion: number;
  uploadButton: ReactNode;
  healthTrack?: Track;
  onTrackChange?: (track: Track) => void;
  pillMid?: string;
  reload: () => void;
}) {
  const menu = useMenu();
  const [editing, setEditing] = useState(false);
  const [editingDispatch, setEditingDispatch] = useState(false);
  useEffect(() => {
    if (!items.state) setEditing(false);
  }, [items.state]);
  useEffect(() => {
    if (!healthTrack?.dispatch_editable) setEditingDispatch(false);
  }, [healthTrack?.dispatch_editable]);
  const menuItems = [
    ...(items.enabled ? [{ key: "items", label: t("health.items_edit"), disabled: !items.state, onSelect: () => setEditing(true) }] : []),
    ...(healthTrack?.dispatch_editable ? [{ key: "model", label: t("health.dispatch_edit"), onSelect: () => setEditingDispatch(true) }] : []),
    { key: "refresh", label: t("health.refresh"), onSelect: reload },
  ];

  return (
    <aside
      id="health-dashboard"
      className="health-dashboard"
      ref={panel}
      role={overlay ? "dialog" : undefined}
      aria-modal={overlay || undefined}
      aria-labelledby="health-dashboard-heading"
      tabIndex={overlay ? -1 : undefined}
    >
      <header className="health-dashboard-header">
        <h2 id="health-dashboard-heading">{t("health.dashboard")}</h2>
        <IconButton icon="x" label={t("health.close_dashboard")} onClick={onClose} />
      </header>
      <div className="health-dashboard-body">
        {items.enabled && items.ask && <HealthItemsAsk items={items} />}
        <HealthTodayCards workspace intake={intake} items={items.enabled ? { kinds: items.shown, error: items.error, reload: items.reload } : undefined} />
        <section className="health-resources">
          <Disclosure title={t("health.reports")}>
            {uploadButton}
            <HealthReports mid={mid} unavailable={error} version={reportsVersion} />
          </Disclosure>
          <Disclosure title={t("health.memory")}>
            <HealthMemory />
          </Disclosure>
          <Disclosure title={t("health.sources_privacy")}>
            <div className="health-privacy">
              <dl>
                <dt>{t("health.source_phone")}</dt><dd>{t("health.source_phone_body")}</dd>
                <dt>{t("health.source_write")}</dt><dd>{t("health.source_write_body")}</dd>
                <dt>{t("health.source_upload")}</dt><dd>{t("health.source_upload_body")}</dd>
              </dl>
              <ul>
                <li>{t("health.privacy_separate")}</li>
                <li>{t("health.privacy_memory")}</li>
                <li>{t("health.privacy_where")}</li>
                <li>{t("health.privacy_doctor")}</li>
              </ul>
            </div>
          </Disclosure>
        </section>
        <div className="health-management">
          <Button tone="quiet" icon="gear" onClick={menu.open}>{t("health.manage")}</Button>
          {menu.anchor && <Menu anchor={menu.anchor} onClose={menu.close} align="right" items={menuItems} />}
        </div>
      </div>
      {items.enabled && items.state && <HealthItemsEditor items={items} open={editing} onClose={() => setEditing(false)} />}
      {healthTrack?.dispatch_editable && editingDispatch && (
        <HealthDispatchDialog open={editingDispatch} track={healthTrack} mid={pillMid} onTrackChange={onTrackChange} onClose={() => setEditingDispatch(false)} />
      )}
    </aside>
  );
}

/** Mount private resources only when requested, and keep their state while the workspace is open. */
function Disclosure({ title, children }: { title: string; children: ReactNode }) {
  const id = useId();
  const [open, setOpen] = useState(false);
  const [visited, setVisited] = useState(false);
  return (
    <div>
      <button type="button" className="health-disclosure" aria-expanded={open} aria-controls={id} onClick={() => {
        setVisited(true);
        setOpen(!open);
      }}>
        <span>{title}</span>
        <Icon name={open ? "chevron" : "chevronRight"} size={14} />
      </button>
      <div className="health-resource-content" id={id} hidden={!open}>{visited && children}</div>
    </div>
  );
}
