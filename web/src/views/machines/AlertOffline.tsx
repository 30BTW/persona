// The alert sheet's section for a computer that is not connected (#8037): why, in our words (the hub's error_code, else
// what its error says: lib/node-health.ts), when it was last seen, a numbered checklist for that reason, the hub's raw
// error under Details, and Reconnect (the card's own call); Redeploy when the reason is the version and the hub can
// update it. A computer bound to a cloud instance gets the cloud panel before the checklist instead (CloudOffline.tsx, its
// own chunk; docs/design/machine-cloud-ops.md "The web"); without a binding the section is as it always was.
import { lazy, Suspense, useState } from "react";
import { t } from "../../i18n";
import { machineErrorText } from "../../lib/add-computer";
import type { OfflineReason } from "../../lib/machine-alerts";
import { bindingOf, useCloudStore } from "../../lib/cloud-hosts";
import { machineDeployment } from "../../lib/machine-deploy";
import { classifyConnection } from "../../lib/node-health";
import { relativeTime } from "../../lib/relative-time";
import type { Machine, MachineMetrics } from "../../lib/types";
import { Button, Collapse, Loading } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { SheetPart } from "./AlertParts";

const OfflineCloud = lazy(() => import("./CloudOffline").then((m) => ({ default: m.OfflineCloud })));

/** How many checklist lines each reason has (machines-alerts.check_<reason>_<n>). */
const CHECKS: Record<Exclude<OfflineReason, "node_outdated">, number> = {
  auth: 3, unreachable: 4, timeout: 3, version: 3, node_service_down: 3, link_offline: 3, never_connected: 2, unknown: 4,
};

export function checklist(reason: OfflineReason): string[] {
  const r = reason === "node_outdated" ? "version" : reason;
  return Array.from({ length: CHECKS[r] }, (_, i) => t(`machines-alerts.check_${r}_${i + 1}`));
}

export function OfflineSection({ machine, reason, onReconnect, onRedeploy, onHandoff, machines = [], metrics = null, launcherIssues }: { machine: Machine; reason: OfflineReason; onReconnect: (id: string) => Promise<void> | void; onRedeploy: () => void; onHandoff?: () => void; machines?: readonly Machine[]; metrics?: readonly MachineMetrics[] | null; launcherIssues?: (mid: string) => number }) {
  const [details, setDetails] = useState(false);
  const [busy, setBusy] = useState(false);
  const failure = classifyConnection({ ...machine, online: false });
  const title = machineErrorText(machine.error_code, machine) || failure?.title || t("machines-alerts.offline_unknown");
  const seen = relativeTime(machine.last_seen);
  const deployment = machineDeployment(machine);
  const version = reason === "version" || reason === "node_outdated";
  const bound = !!bindingOf(useCloudStore(), machine.id);
  const reconnect = async () => {
    setBusy(true);
    try {
      await onReconnect(machine.id);
    } finally {
      setBusy(false);
    }
  };
  const redeploy = version && deployment.supported && (
    <Button tone="secondary" disabled={!deployment.canDeploy} title={deployment.reason || undefined} onClick={onRedeploy} testId="offline-redeploy">
      {t("lib-machine-deploy.redeploy")}
    </Button>
  );
  const act = (
    <SheetPart part="do">
      {bound ? (
        <Suspense fallback={<Loading />}>
          <OfflineCloud machine={machine} machines={machines} metrics={metrics} launcherIssues={launcherIssues} onHandoff={onHandoff} more={redeploy} />
        </Suspense>
      ) : (
        <div className="flex flex-wrap gap-2">
          <Button tone="primary" icon="retry" busy={busy} onClick={() => void reconnect()} testId="reconnect">
            {t("machines.reconnect")}
          </Button>
          {onHandoff && <Button tone="secondary" icon="forward" onClick={onHandoff} testId="handoff">
            {t("machines-alerts.handoff")}
          </Button>}
          {redeploy}
        </div>
      )}
      {version && deployment.reason && <p className="mt-1.5 text-submeta text-ink-3">{deployment.reason}</p>}
    </SheetPart>
  );
  // brought back while the sheet is open: what was wrong and what to check no longer hold. The cloud panel keeps its
  // place among the parts, so it keeps the steps it followed.
  const back = bound && machine.online;
  return (
    <>
      {!back && <SheetPart part="what">
        <p className="text-card-title font-medium text-ink" data-reason={reason}>{title}</p>
        {!bound && failure?.next && <p className="mt-0.5 text-meta text-ink-2">{failure.next}</p>}
        {!bound && <p className="mt-1 text-submeta text-ink-3">{seen ? t("machines-alerts.last_seen", { time: seen }) : t("machines-alerts.last_seen_unknown")}</p>}
      </SheetPart>}
      {bound && act}
      {!back && <SheetPart part="why">
        <ol className="space-y-1.5" data-testid="offline-checklist">
          {checklist(reason).map((line, i) => (
            <li key={i} className="flex gap-2 text-meta leading-relaxed text-ink">
              <span className="flex size-5 shrink-0 items-center justify-center rounded-full bg-field text-submeta text-ink-2 tabular-nums">{i + 1}</span>
              <span className="min-w-0 flex-1">{line}</span>
            </li>
          ))}
        </ol>
        {machine.error && (
          <div className="mt-2">
            <button type="button" className="inline-flex items-center gap-1 rounded-control text-submeta text-ink-3 hover:text-ink" aria-expanded={details} onClick={() => setDetails(!details)}>
              <Icon name="chevron" size={11} className={details ? "transition-transform" : "-rotate-90 transition-transform"} />
              {t("machines-alerts.details")}
            </button>
            <Collapse open={details}>
              <pre className="mt-1 whitespace-pre-wrap break-words rounded-control bg-field px-2.5 py-2 font-mono text-submeta text-ink-2" data-testid="raw-error">{machine.error}</pre>
            </Collapse>
          </div>
        )}
      </SheetPart>}
      {!bound && act}
    </>
  );
}
