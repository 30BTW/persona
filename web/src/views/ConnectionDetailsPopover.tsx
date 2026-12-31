// Connection details popover for ConnectionPill: why the socket dropped, next retry countdown, last online time,
// and "Retry now". Loaded off the first screen via views/after-paint.tsx so its helpers and lib-connection.* detail
// strings stay out of app-first and client-startup.
import { useEffect, useRef, useState } from "react";
import { t } from "../i18n";
import { BREATHING, connPhase, phaseTitle, phaseTone, type ConnLink, type ConnPhase } from "../lib/connection";
import type { DesktopHubGroup } from "../../../spec/desktop-bridge";
import { connFacts, phaseExplanation } from "../lib/connection-details";
import { availableAddresses, useHubGroups } from "../lib/desktop-hub-session";
import { hostOf } from "../lib/hubs";
import { reconnectNow, type Conn } from "../lib/store";
import { Button, cx, EASE, useNow } from "../ui/atoms";

export interface ConnectionDetailsDeps {
  /** Trigger an immediate reconnect attempt (defaults to `store.reconnectNow`). */
  reconnectNow?: () => void;
  /** Fixed timestamp or clock reader (ms) for relative timing facts (disables `useNow` interval when supplied). */
  now?: number | (() => number);
}

export interface ConnectionDetailsViewProps {
  conn: Conn;
  link: ConnLink;
  now: number;
  trying: boolean;
  onRetry: () => void;
  group?: DesktopHubGroup;
  onOpenSettings?: () => void;
}

function Dot({ phase }: { phase: ConnPhase }) {
  const tone = phaseTone(phase);
  return <span aria-hidden className={cx("size-1.5 shrink-0 rounded-full", tone.color)} style={tone.breathing ? BREATHING : undefined} />;
}

/** Pure presentational view for the connection details popover. */
export function ConnectionDetailsView({ conn, link, now, trying, onRetry, group, onOpenSettings }: ConnectionDetailsViewProps) {
  const phase = connPhase(conn, link);
  const facts = connFacts(phase, link, now);
  return (
    <div
      role="dialog"
      aria-label={phaseTitle(phase)}
      data-connection-details
      className="absolute top-full z-20 mt-2 w-[300px] max-w-[calc(100vw-32px)] rounded-card bg-surface p-4 text-left shadow-overlay"
      style={{ animation: `pop-in 160ms ${EASE} both`, transformOrigin: "top center" }}
    >
      <div className="flex flex-col gap-3">
        <div className="flex items-center gap-2">
          <Dot phase={phase} />
          <span className="min-w-0 truncate text-sm font-medium text-ink">{phaseTitle(phase)}</span>
        </div>
        <p className="text-meta leading-relaxed text-ink-2">{phaseExplanation(phase)}</p>
        {facts.length > 0 && (
          <ul className="flex flex-col gap-1 text-label text-ink-3 tabular-nums">
            {facts.map((f) => <li key={f}>{f}</li>)}
          </ul>
        )}
        {group?.activeUrl && (
          <div className="flex flex-col gap-2 text-label">
            <div>
              <p className="break-words font-mono text-ink">{hostOf(group.activeUrl)}</p>
              <p className="text-ink-3">{t("hubs.addresses_available", { count: availableAddresses(group) })}</p>
            </div>
            {onOpenSettings ? (
              <Button tone="secondary" onClick={onOpenSettings} className="w-full">{t("hubs.manage_addresses")}</Button>
            ) : null}
          </div>
        )}
        {phase !== "online" && (
          /* host-protected reconnect control inside connection details */
          <Button tone="primary" icon="retry" busy={trying} onClick={onRetry} className="w-full">
            {t("lib-connection.retry_now")}
          </Button>
        )}
      </div>
    </div>
  );
}

/** Why the pill says what it says, the next try and since when, and "Retry now". `now` fixed: tests and screenshots. */
export function ConnectionDetails({ conn, link, now: fixed, deps }: { conn: Conn; link: ConnLink; now?: number; deps?: ConnectionDetailsDeps }) {
  const fixedNow = fixed ?? deps?.now;
  const tick = useNow(1000, fixedNow === undefined);
  const now = fixedNow === undefined ? tick : typeof fixedNow === "function" ? fixedNow() : fixedNow;
  // a click shows that it is trying for a moment (the socket answers within that, or the next try's line says when)
  const [trying, setTrying] = useState(false);
  const group = useHubGroups().find((known) => known.current);
  const openLocalSettings = typeof window === "undefined" ? undefined : window.personaDesktop?.openLocalSettings;
  const tryingRef = useRef(false);
  useEffect(() => {
    if (!trying) {
      tryingRef.current = false;
      return;
    }
    const id = setTimeout(() => {
      tryingRef.current = false;
      setTrying(false);
    }, 900);
    return () => clearTimeout(id);
  }, [trying]);
  useEffect(() => () => { tryingRef.current = false; }, []);
  const onRetry = () => {
    if (tryingRef.current) return;
    tryingRef.current = true;
    setTrying(true);
    (deps?.reconnectNow ?? reconnectNow)();
  };
  return <ConnectionDetailsView conn={conn} link={link} now={now} trying={trying} onRetry={onRetry} group={group} onOpenSettings={openLocalSettings && (() => openLocalSettings())} />;
}
