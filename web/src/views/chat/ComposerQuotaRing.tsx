import { useEffect, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { t } from "../../i18n";
import { composerQuotaTarget, launcherQuotaRoute, type ComposerQuotaTarget, type QuotaSeat } from "../../lib/composer-quota-target";
import { useComposerQuotaWindow } from "../../lib/composer-quota-window";
import { LAUNCHER_DEFAULT_MODEL_ID, modelName, type AgentModel } from "../../lib/launcher-models";
import { queryAGYQuota, readUsageWindows } from "../../lib/manual-quota";
import { rowModelIds, sessionLauncher } from "../../lib/model-switch";
import {
  agentCatalogScope, currentModelRow, machineLauncherList, machineUnavailableLaunchers, modelList, readAgentLauncherNames, sessionDisplayModel, sessionModelHost, useModelLists,
  type AssistantLaunchers, type PillSetup,
} from "../../lib/session-models";
import { useUsageAlertAt } from "../../lib/sidebar-usage";
import { useStore } from "../../lib/store";
import type { Session } from "../../lib/types";
import { refreshUsageWindows } from "../../lib/usage-refresh";
import { displayUsageAccounts, protectReserve, remainingPercent, remainingTone, resetLabel, sampleAge, usageCanRefresh, usageUnreadSeats, useUsageWindows, type RemainingTone, type UsageAccount, type UsageWindow } from "../../lib/usage-windows";
import { countUse } from "../../lib/ui-placement-activation";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { PHONE, useMedia } from "../../lib/viewport";
import { Button, cx } from "../../ui/atoms";
import { placeBeside } from "../../ui/place-beside";
import { useHoverPopover } from "../../ui/useHoverPopover";
import { COMPOSER_QUOTA_RING, projectComposerQuotaRing } from "./composer-quota-ring-placements";
import { TONE_TEXT } from "../UsageBars";

function windowReading(window: UsageWindow, alertAt: number) {
  const remaining = remainingPercent(window.used_percent);
  const tone = remainingTone(remaining, protectReserve(window.protect_percent) ?? 0, alertAt);
  return { remaining, tone };
}

function percent(value: number) {
  return value > 0 && value < 1 ? "<1%" : `${Math.round(value)}%`;
}

const age = (sampledAt?: string) => (Number.isFinite(Date.parse(sampledAt ?? "")) ? t("usage.stale_age", { age: sampleAge(sampledAt!) }) : t("usage.stale_title"));

/** What a Persona chat's pill read of its manager: the launchers it offers, and the model of the chat's setup. */
export interface AssistantQuotaSetup {
  info?: AssistantLaunchers;
  models?: AgentModel[];
  model?: string;
}

/** The model ID an Agent's next message is sent with; "" for the launcher's default, undefined when nothing says. */
function nextModel(session: Session, launcher: string): string | undefined {
  if (launcher !== sessionLauncher(session)) return session.pending_switch?.model ?? "";
  return session.pending_model && !session.pending_model.error ? session.pending_model.model : sessionDisplayModel(session);
}

/** Every ID of the model: a gateway may count it under its alias, its full name or a routed one. */
function modelIds(models: AgentModel[], id: string | undefined, name: string | undefined): string[] {
  const row = id === undefined ? models.find((m) => modelName(m) === name) : currentModelRow(models, id);
  return [id, ...(row ? rowModelIds(row) : [])].filter((v): v is string => Boolean(v) && v !== LAUNCHER_DEFAULT_MODEL_ID);
}

export function ComposerQuotaRing({ machineId, selection, session, assistant }: {
  machineId: string; selection: PillSetup; /** An Agent's own session. */ session?: Session; /** Set for a Persona chat instead. */ assistant?: AssistantQuotaSetup;
}) {
  const accounts = useUsageWindows();
  const machineName = useStore((s) => s.machines.find((m) => m.id === machineId)?.name);
  const windowMode = useComposerQuotaWindow();
  const alertAt = useUsageAlertAt();
  useModelLists();
  const { engine, provider: launcher } = selection;
  const agent = !assistant;
  const scope = agentCatalogScope();
  useEffect(() => {
    if (agent) void readAgentLauncherNames(machineId);
  }, [agent, machineId, scope]);
  const offered = assistant ? assistant.info?.launchers : machineLauncherList(machineId);
  const left = assistant ? assistant.info?.unavailable : machineUnavailableLaunchers(machineId);
  const id = assistant ? assistant.model : session && nextModel(session, launcher);
  const models = assistant ? assistant.models : modelList(machineId, launcher, undefined, session && launcher === sessionLauncher(session) ? sessionModelHost(session) : undefined).list?.models;
  const ids = modelIds(models ?? [], id, selection.model);
  const target = composerQuotaTarget(accounts, usageUnreadSeats() ?? [], {
    machineId, machineName, engine, launcher,
    route: launcherQuotaRoute(launcher, offered && [...offered, ...(left ?? [])]),
    // The default model of a list that does not name it: the one the replies came from.
    modelIds: ids.length || id !== "" || !session?.model ? ids : [session.model],
    // A pending switch names the launcher's default instead of a model.
    model: selection.model === t("chat-modelpill.default_model") ? undefined : selection.model,
  }, windowMode);
  if (!target) return null;
  return (
    <QuotaDisclosure chip={quotaChip(target, alertAt)}>
      {target.kind === "account" && <AccountList accounts={displayUsageAccounts(accounts).filter((a) => a.windows.length)} target={target} alertAt={alertAt} />}
      {target.kind === "pool" && <PoolSeats pool={target} alertAt={alertAt} />}
      {target.kind === "stale" && <StaleReadings stale={target} machineId={machineId} launcher={launcher} />}
    </QuotaDisclosure>
  );
}

interface QuotaChip {
  label: string;
  /** Shown as far as they fit beside the ring, the first one first. */
  text: string[];
  /** Share of the ring that is filled; undefined draws the neutral dashed ring of an unknown share. */
  value?: number;
  tone?: RemainingTone;
}

const poolSummary = ({ available, total, average, reported }: Extract<ComposerQuotaTarget, { kind: "pool" }>) => [
  reported ? t("usage.composer_pool_available", { available, total }) : t("usage.composer_pool_with_quota", { available, total }),
  average !== undefined && (reported ? t("usage.composer_pool_average", { percent: percent(average) }) : t("usage.composer_pool_average_left", { percent: percent(average) })),
].filter(Boolean).join(" · ");

function quotaChip(target: ComposerQuotaTarget, alertAt: number): QuotaChip {
  if (target.kind === "stale") {
    return { label: `${t("usage.remaining_quota")} · ${age(target.sampledAt)}`, text: [t("usage.composer_stale")] };
  }
  if (target.kind === "pool") {
    const { available, total, average } = target;
    return {
      label: `${target.gateway || t("usage.remaining_quota")} · ${poolSummary(target)}`,
      text: [`${available}/${total}`, ...(average === undefined ? [] : [` · ${percent(average)}`])],
      value: average,
      tone: average === undefined ? undefined : remainingTone(average, 0, alertAt),
    };
  }
  const { account, window } = target;
  const { remaining, tone } = windowReading(window, alertAt);
  return {
    label: window.label
      ? t("usage.window_remaining_label", { name: account.name, window: window.label, percent: percent(remaining) })
      : t("usage.remaining_label", { name: account.name, percent: percent(remaining) }),
    text: [percent(remaining)], value: remaining, tone,
  };
}

function QuotaDisclosure({ chip: { label, text, value, tone }, children }: { chip: QuotaChip; children: ReactNode }) {
  const placements = usePublicUIPlacements();
  const compact = useMedia(PHONE);
  const ring = projectComposerQuotaRing(placements, compact ? "compact" : "regular");
  const pop = useHoverPopover();
  const toggleExpanded = pop.toggle;
  const { open, byKeyboard, anchorRef, popRef } = pop;
  useLayoutEffect(() => {
    const panel = popRef.current;
    const anchor = anchorRef.current;
    if (!open || !panel || !anchor) return;
    const position = () => {
      const { left, bottom, top, maxHeight } = placeBeside(anchor.getBoundingClientRect(), panel.offsetWidth, { prefer: "above" });
      Object.assign(panel.style, {
        left: `${left}px`, maxHeight: `${maxHeight}px`,
        top: top === undefined ? "" : `${top}px`,
        bottom: bottom === undefined ? "" : `${bottom}px`,
      });
    };
    position();
    if (byKeyboard) panel.focus({ preventScroll: true });
    window.addEventListener("resize", position);
    return () => window.removeEventListener("resize", position);
  }, [open, byKeyboard, anchorRef, popRef]);
  // A newer reading replaces what the panel shows, the pressed Refresh included. The focus then stays in the panel.
  const focusInside = useRef(false);
  useLayoutEffect(() => {
    if (!open) focusInside.current = false;
    else if (focusInside.current && document.activeElement === document.body) popRef.current?.focus({ preventScroll: true });
  });

  return (
    <>
      {ring.showRing && (
        <button type="button" ref={anchorRef} data-ui-placement={COMPOSER_QUOTA_RING} aria-haspopup="dialog" aria-expanded={!!open}
          aria-label={label}
          className={cx("touch-hit inline-flex h-7 min-w-composer-tool shrink-99999 rounded-full px-1 text-xs tabular-nums whitespace-nowrap hover:bg-hover", open && "bg-hover", tone ? TONE_TEXT[tone] : "text-ink-3")}
          onPointerEnter={pop.enter} onPointerLeave={pop.leave} onClick={(event) => { if (!open) countUse(COMPOSER_QUOTA_RING, false, compact ? "compact" : "regular"); toggleExpanded(event); }}>
          {/* In a crowded row this gives way before any other button does: words with no room beside the ring wrap below it, out of sight. */}
          <span className="flex h-full min-w-0 flex-1 flex-wrap justify-center gap-x-1 overflow-hidden *:h-full">
            <span className="flex items-center">
              <svg viewBox="0 0 22 22" className="size-5 -rotate-90" fill="none" strokeWidth="3" aria-hidden="true">
                <circle cx="11" cy="11" r="9" stroke={value === 0 ? "currentColor" : "var(--line-strong)"} pathLength="100" strokeDasharray={value === undefined ? "6 4" : undefined} />
                {!!value && <circle cx="11" cy="11" r="9" stroke="currentColor" strokeLinecap="round" pathLength="100" strokeDasharray={`${value} 100`} />}
              </svg>
            </span>
            {text.map((words) => <span key={words} className={cx("flex items-center justify-center", text.length === 1 && "min-w-8", tone === "green" && "text-ink-2")}>{words}</span>)}
          </span>
        </button>
      )}
      {open && createPortal(
        <div role="dialog" aria-label={t("usage.remaining_quota")} tabIndex={-1} ref={popRef}
          onPointerEnter={pop.enter} onPointerLeave={pop.leave} onFocus={() => { focusInside.current = true; }}
          className="fixed z-50 w-96 max-w-[95vw] space-y-2 overflow-y-auto rounded-card border border-line-strong bg-surface p-3 text-xs text-ink shadow-overlay">
          <strong className="block font-medium">{t("usage.remaining_quota")}</strong>
          {children}
        </div>, document.body)}
    </>
  );
}

function AccountList({ accounts, target: { account: active, window: selected, seat }, alertAt }: {
  accounts: UsageAccount[]; target: Extract<ComposerQuotaTarget, { kind: "account" }>; alertAt: number;
}) {
  return accounts.map((account) => (
    <section key={account.id} aria-current={account.id === active.id}
      className={cx("space-y-1 rounded-control px-2 py-1.5", account.id === active.id && "bg-green/5 ring-1 ring-green/40")}>
      <div className="break-words font-medium">{account.name} {account.account_label} {account.stale && t("usage.stale_title")}</div>
      {account.windows.map((w) => (
        <WindowRow
          key={[w.model, w.label, w.window_minutes, w.group].join(":")}
          window={w}
          alertAt={alertAt}
          active={account.id === active.id && w === selected}
        />
      ))}
      {account.id === active.id && seat && <SeatStatus seat={seat} />}
    </section>
  ));
}

const SEAT_STATE = {
  available: () => t("usage.composer_seat_available"),
  cooling: () => t("usage.composer_seat_cooling"),
  paused: () => t("usage.composer_seat_paused"),
  stale: () => t("usage.stale_title"),
  unread: () => t("usage.composer_seat_unread"),
  off: () => t("usage.composer_seat_off"),
} satisfies Record<QuotaSeat["state"], () => string>;

/** Whether what is left of the seat's quota matters now; the rest are drawn without a tone. */
const inPlay = (seat: QuotaSeat) => seat.state === "available" || seat.state === "cooling";

function PoolSeats({ pool, alertAt }: { pool: Extract<ComposerQuotaTarget, { kind: "pool" }>; alertAt: number }) {
  // Those without a reading come without a name: only how many there are, and what the gateway says of them.
  const unnamed = new Map<QuotaSeat["state"], number>();
  for (const { account, state } of pool.seats) if (!account) unnamed.set(state, (unnamed.get(state) ?? 0) + 1);
  return (
    <>
      <div className="space-y-1">
        {pool.gateway && <div className="break-words font-medium">{pool.gateway}</div>}
        <p>{poolSummary(pool)}</p>
        <p className="text-submeta text-ink-2">{pool.reported ? t("usage.composer_pool_note") : t("usage.composer_pool_unreported")}</p>
      </div>
      <ul className="space-y-1">
        {pool.seats.map((seat) => seat.account && (
          <li key={seat.key} data-quota-seat={seat.state} className={cx("space-y-1 px-2 py-1.5", !inPlay(seat) && "text-ink-3")}>
            <div className="break-words font-medium">{seat.account.name} {seat.account.account_label}</div>
            {seat.window && <WindowRow window={seat.window} alertAt={alertAt} seat={seat} schedulable={pool.reported} />}
            <SeatStatus seat={seat} />
          </li>
        ))}
        {[...unnamed].map(([state, count]) => (
          <li key={state} data-quota-seat={state} className="px-2 py-1.5 text-submeta text-ink-2">
            {[...(state === "unread" ? [] : [SEAT_STATE.unread()]), t("usage.composer_seat_count", { label: SEAT_STATE[state](), count })].join(" · ")}
          </li>
        ))}
      </ul>
    </>
  );
}

/** Says why a seat rests and until when, what the protection reserve holds back of its quota, and how old its reading is. */
function SeatStatus({ seat: { state, stale, account, window: w, headroom, remaining, recovery } }: { seat: QuotaSeat }) {
  const back = resetLabel(recovery?.at);
  const parts = [
    state !== "available" && state !== "stale" && SEAT_STATE[state](),
    // The window's own row already says when it starts over.
    state === "cooling" && (!back ? t("usage.composer_seat_recovery_unknown") : recovery?.atLeast ? t("usage.composer_seat_at_least", { reset: back }) : recovery?.at !== w?.resets_at && back),
    headroom !== undefined && remaining !== undefined && headroom !== remaining && t("usage.composer_seat_schedulable", { headroom: percent(headroom), remaining: percent(remaining) }),
    state === "available" && !w && SEAT_STATE.unread(),
    (stale || state === "stale") && age(account?.sampled_at),
  ].filter(Boolean);
  return parts.length ? <div className={cx("text-submeta", state === "cooling" ? TONE_TEXT.red : "text-ink-2")}>{parts.join(" · ")}</div> : null;
}

function StaleReadings({ stale: { accounts, sampledAt, refresh }, machineId, launcher }: {
  stale: Extract<ComposerQuotaTarget, { kind: "stale" }>; machineId: string; launcher: string;
}) {
  const [status, setStatus] = useState<"loading" | "unchanged" | "error">();
  // A newer reading replaces this panel, so whoever still sees it afterwards got none.
  const retry = () => {
    setStatus("loading");
    // The ordinary refresh makes neither Antigravity nor a gateway read its quota again (docs/server/usage-windows.md).
    (refresh === "native" ? queryAGYQuota(machineId, launcher) : refresh === "gateway" ? readUsageWindows() : refreshUsageWindows(() => {})).then(
      () => setStatus("unchanged"),
      (error: unknown) => setStatus(error instanceof DOMException && error.name === "AbortError" ? undefined : "error"),
    );
  };
  return (
    <>
      <div className="space-y-1 text-ink-2">
        <p>{age(sampledAt)}</p>
        <p className="text-submeta">{t("usage.composer_stale_note")}</p>
        {refresh === "gateway" && <p className="text-submeta">{t("usage.composer_gateway_note")}</p>}
      </div>
      <ul>
        {accounts.map((account) => (
          <li key={account.id} data-quota-seat="stale" className="flex flex-wrap justify-between gap-x-2 px-2 py-1.5 text-ink-3">
            <span className="min-w-0 break-words">{account.name} {account.account_label}</span>
            <span className="text-submeta">{age(account.sampled_at)}</span>
          </li>
        ))}
      </ul>
      {(refresh !== "computers" || usageCanRefresh()) && (
        <div className="flex flex-wrap items-center gap-2">
          <Button size="sm" tone="quiet" icon="retry" busy={status === "loading"} onClick={retry}>{t("usage.refresh_now")}</Button>
          <span role="status" className="min-w-0 text-submeta text-ink-2">
            {status === "loading" ? t("usage.refresh_loading") : status === "error" ? t("usage.refresh_error_no_quota")
              : status && (refresh === "gateway" ? t("usage.composer_gateway_unchanged") : t("usage.refresh_partial"))}
          </span>
        </div>
      )}
    </>
  );
}

/** A pool's `seat` draws what its average is made of, `schedulable` or simply left, so that the rows add up to it. */
function WindowRow({ window: w, alertAt, active = false, seat, schedulable = false }: { window: UsageWindow; alertAt: number; active?: boolean; seat?: QuotaSeat; schedulable?: boolean }) {
  const reading = windowReading(w, alertAt);
  const remaining = (schedulable ? seat?.headroom : undefined) ?? reading.remaining;
  const tone = seat?.state === "cooling" ? "red" : reading.tone;
  const color = seat && !inPlay(seat) ? undefined : TONE_TEXT[tone];
  return (
    <div data-active-window={active || undefined} className="flex items-center gap-2 text-submeta text-ink-2">
      <span className={cx("w-1/4 break-words", active && "font-medium text-ink")}>{w.title || [w.model, w.label].filter(Boolean).join(" ")}</span>
      <span className="h-1.5 flex-1 rounded-full bg-hover">
        <span className={cx("block h-full rounded-full bg-current", color)} style={{ width: `${remaining}%` }} />
      </span>
      <span className={cx("w-10 text-right tabular-nums", tone !== "green" ? color : active && "font-medium text-ink")}>{percent(remaining)}</span>
      <span className="w-1/3 text-right">{resetLabel(w.resets_at)}</span>
    </div>
  );
}
