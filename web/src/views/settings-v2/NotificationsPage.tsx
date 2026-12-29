// Settings v2 consolidated Notifications page (#23352):
// Replaces legacy NotificationSettings's 6 fragmented cards (4 untitled) + 5 outer footers + separate MessagesSettings
// with 4 high-cohesion titled cards, 1:1 SSOT right-rail TOC alignment, and inline single-line compact hints:
// 1. Browser & Offline (browser notification permission, always-show, Web Push status/test, MacBook notch)
// 2. Sound & Quiet Hours (alert sound, urgent calls ring computers, quiet hours schedule)
// 3. Agent Alerts (when something needs you, when an agent finishes, all-device low-distraction rule + held pushes)
// 4. Unread (manual mark as read, synced on the Persona server; moved here from Persona Server in #44167)
// 5. Message Sources (lazy-loaded Messages sidebar entry, discovered sources, AI assistants & coding Agents mix)
import { Suspense, useCallback, useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { formatDate, t } from "../../i18n";
import { api, credentialOwner, isAbort, onCredentialChange, subscribeCredentialOwner } from "../../lib/api";
import { setAttentionSoundEnabled, useAttentionSoundSetting } from "../../lib/attention";
import { setIslandOn } from "../../lib/desktop-island";
import type { DesktopIsland } from "../../lib/desktop-types";
import { lazyPage } from "../../lib/lazy-page";
import {
  DEFAULT_QUIET,
  durationText,
  loadNotifyPrefs,
  notifyPrefsGeneration,
  saveNotifyPrefs,
  setSystemNotify,
  setSystemNotifyAlways,
  useNotifyPrefs,
  useNotifyPrefsGeneration,
  useSystemNotify,
  type DonePref,
  type Permission,
  type QuietHours,
} from "../../lib/notify";
import { lnModeEnabled } from "../../lib/push-intercepts";
import { setPushGrading } from "../../lib/store";
import {
  loadWebPush,
  turnOffWebPush,
  turnOnWebPush,
  useWebPush,
  WebPushError,
  webPushFlag,
  webPushSupport,
  type WebPushState,
} from "../../lib/web-push";
import { Button, cx, Loading, Spinner, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { HeldPushesDialog } from "../assistant/HeldPushes";
import { AttentionDecaySettings } from "../settings/AttentionDecaySettings";
import { ExtensionAlertSettings } from "../settings/ExtensionAlertSettings";
import { ReadGroup } from "../settings/ReadGroup";
import {
  Group,
  Pill,
  Row,
  RowFailed,
  SettingMetaBadge,
  settingsFieldClass,
  Switch,
} from "../settings/SettingsParts";
import { WebPushSettings } from "../settings/WebPushSettings";
import { plainErrorText } from "./plain-error-text";

export { plainErrorText };

const NotificationsMessagesCard = lazyPage(() =>
  import("./NotificationsMessagesCard").then((m) => m.NotificationsMessagesCard),
);

const DONE: readonly { v: DonePref; key: string }[] = [
  { v: "off", key: "settings-notifications.done_off" },
  { v: "long", key: "settings-notifications.done_long" },
  { v: "always", key: "settings-notifications.done_always" },
];

const SOUND_QUIET_HASHES = new Set([
  "notify-sound-quiet",
  "notify-sound",
  "notify-quiet",
  "notify-quiet-start",
  "notify-quiet-end",
]);

type UrgentSettings = Record<string, unknown> & { ring_computers?: boolean };
type LowDistractionState = "loading" | "unsupported" | { on: boolean } | { error: string };

function missingRoute(e: unknown): boolean {
  return (
    typeof e === "object" &&
    e !== null &&
    "status" in e &&
    (e.status === 404 || e.status === 405)
  );
}

function browserZone(): string | undefined {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || undefined;
  } catch {
    return undefined;
  }
}

function clockText(hhmm: string): string {
  const [h, m] = hhmm.split(":").map(Number);
  return formatDate(new Date(2000, 0, 1, h, m), { timeStyle: "short" });
}

function permissionHint(p: Permission, on: boolean, always: boolean): string {
  if (p === "unsupported") return t("settings-notifications.system_unsupported");
  if (p === "denied") return t("settings-notifications.system_denied");
  if (p === "default" || !on) return t("settings-notifications.system_ask");
  return t(always ? "settings-notifications.system_on_always" : "settings-notifications.system_on");
}

function pushFailure(e: unknown): string {
  if (e instanceof WebPushError) {
    return t(
      e.reason === "denied"
        ? "settings-notifications.webpush_denied"
        : "settings-notifications.webpush_no_worker",
    );
  }
  return t("settings-notifications.webpush_auto_failed", { error: plainErrorText(e) });
}

export function NotificationsPage() {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const prefs = useNotifyPrefs();
  const generation = useNotifyPrefsGeneration();
  const system = useSystemNotify();
  const sound = useAttentionSoundSetting();
  const [pushSupport] = useState(webPushSupport);
  const rawPush = useWebPush();
  const push: WebPushState =
    rawPush.owner === undefined || rawPush.owner === owner
      ? rawPush
      : { loaded: false, owner, working: rawPush.working };
  const [loaded, setLoaded] = useState<{
    generation: typeof generation;
    state: "loading" | "ready" | { error: string };
  }>({ generation, state: "loading" });
  const state = loaded.generation === generation ? loaded.state : "loading";
  const [asking, setAsking] = useState(false);
  const [urgentAvailable, setUrgentAvailable] = useState(false);
  const markUrgentAvailable = useCallback(() => setUrgentAvailable(true), []);
  const reconciled = useRef(false);
  const mountedRef = useRef(true);
  const askingRef = useRef(false);
  const scopeKey = JSON.stringify([generation ?? null, owner]);
  const activeScopeRef = useRef(scopeKey);

  useLayoutEffect(() => {
    if (activeScopeRef.current !== scopeKey) {
      activeScopeRef.current = scopeKey;
      askingRef.current = false;
      reconciled.current = false;
      setAsking(false);
    }
  }, [scopeKey]);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      askingRef.current = false;
    };
  }, []);

  const load = useCallback(() => {
    setLoaded({ generation, state: "loading" });
    loadNotifyPrefs().then(
      () => {
        if (mountedRef.current && generation === notifyPrefsGeneration()) setLoaded({ generation, state: "ready" });
      },
      (e) => {
        if (mountedRef.current && generation === notifyPrefsGeneration() && !isAbort(e)) {
          setLoaded({ generation, state: { error: plainErrorText(e) } });
        }
      },
    );
  }, [generation]);

  useEffect(load, [load]);

  useEffect(() => {
    if (pushSupport !== "ok" || credentialOwner() !== owner) return;
    void loadWebPush();
  }, [pushSupport, generation, owner]);

  useEffect(() => {
    if (reconciled.current || asking || system.permission !== "granted" || credentialOwner() !== owner) return;
    const pushOptIn = !!push.status?.subscribed || webPushFlag();
    if (pushSupport === "ok" && !push.loaded) return;
    if (!system.on && !pushOptIn) {
      reconciled.current = true;
      return;
    }
    if (system.on && pushSupport !== "ok") {
      reconciled.current = true;
      return;
    }
    reconciled.current = true;
    const targetGen = generation;
    const targetOwner = owner;
    const isCurrent = () =>
      mountedRef.current &&
      notifyPrefsGeneration() === targetGen &&
      credentialOwner() === targetOwner;
    if (!system.on && pushOptIn) {
      void setSystemNotify(true).catch((e) => {
        if (isCurrent()) toast(t("settings-notifications.system_toggle_failed", { error: plainErrorText(e) }), "error");
      });
    }
    if (pushSupport === "ok" && !push.hubMissing && !push.status?.subscribed) {
      void turnOnWebPush().catch((e) => {
        if (isCurrent()) toast(pushFailure(e), "error");
      });
    }
  }, [
    asking,
    generation,
    owner,
    system.on,
    system.permission,
    push.loaded,
    push.hubMissing,
    push.status?.subscribed,
    pushSupport,
  ]);

  const save = (patch: Parameters<typeof saveNotifyPrefs>[0]) => {
    const targetGen = generation;
    return saveNotifyPrefs(patch).catch((e) => {
      if (mountedRef.current && notifyPrefsGeneration() === targetGen && !isAbort(e)) {
        toast(t("settings-notifications.save_failed", { error: plainErrorText(e) }), "error");
      }
    });
  };

  const toggleSystem = async (on: boolean) => {
    if (!mountedRef.current || askingRef.current || credentialOwner() !== owner) return;
    const targetScope = scopeKey;
    const targetGen = generation;
    const targetOwner = owner;
    const isCurrent = () =>
      mountedRef.current &&
      activeScopeRef.current === targetScope &&
      notifyPrefsGeneration() === targetGen &&
      credentialOwner() === targetOwner;
    reconciled.current = true;
    askingRef.current = true;
    setAsking(true);
    try {
      const p = await setSystemNotify(on);
      if (!isCurrent()) return;
      if (on) {
        if (p === "denied") {
          toast(t("settings-notifications.system_denied"), "error");
          return;
        }
        if (p !== "granted" || pushSupport !== "ok" || push.status?.subscribed) return;
        try {
          const current = push.loaded && (!push.owner || push.owner === targetOwner) ? push : await loadWebPush();
          if (!isCurrent()) return;
          if (current.owner && current.owner !== targetOwner) return;
          if (!current.hubMissing && !current.status?.subscribed) await turnOnWebPush();
        } catch (e) {
          if (isCurrent()) toast(pushFailure(e), "error");
        }
      } else if (pushSupport === "ok" || push.status?.subscribed || webPushFlag()) {
        try {
          await turnOffWebPush();
        } catch (e) {
          if (isCurrent()) {
            toast(
              t("settings-notifications.webpush_toggle_failed", { error: plainErrorText(e) }),
              "error",
            );
          }
        }
      }
    } catch (e) {
      if (isCurrent()) {
        toast(t("settings-notifications.system_toggle_failed", { error: plainErrorText(e) }), "error");
      }
    } finally {
      if (activeScopeRef.current === targetScope) {
        askingRef.current = false;
        if (mountedRef.current) setAsking(false);
      }
    }
  };

  const ready = state === "ready";
  const systemActive = system.on && system.permission === "granted";
  const pushActive = !!push.status?.subscribed;
  const browserActive = systemActive || pushActive;
  const quiet = prefs.quiet ?? DEFAULT_QUIET;
  const hash = typeof window === "undefined" ? "" : window.location.hash.slice(1);
  // The urgent row arrives after its own request; also rerender the parent for Group's hash scan.
  const revealSoundQuiet =
    sound ||
    quiet.enabled ||
    quiet.start !== DEFAULT_QUIET.start ||
    quiet.end !== DEFAULT_QUIET.end ||
    typeof state === "object" ||
    SOUND_QUIET_HASHES.has(hash) ||
    (urgentAvailable && hash === "notify-urgent-computers");
  const saveQuiet = (patch: Partial<QuietHours>) =>
    void save({ quiet: { ...quiet, tz: browserZone(), ...patch } });
  const long = durationText(prefs.long_turn_seconds, {
    s: (count) => t("settings-notifications.seconds", { count }),
    m: (count) => t("settings-notifications.minutes", { count }),
  });

  return (
    <>
      <Group title={t("settings-v2.section_notify_browser")} anchor="system">
        <Row
          icon="bell"
          anchor="notify-system"
          label={t("settings-notifications.system")}
          hint={permissionHint(system.permission, browserActive, system.always)}
          wrapHint
        >
          {system.permission === "denied" && (
            <Pill tone="orange">{t("settings-notifications.denied_pill")}</Pill>
          )}
          <Switch
            on={browserActive}
            onChange={(on) => void toggleSystem(on)}
            disabled={
              asking ||
              push.working ||
              system.permission === "unsupported" ||
              (system.permission === "denied" && !pushActive)
            }
            label={t("settings-notifications.system")}
          />
        </Row>

        <Row
          icon="appWindow"
          anchor="notify-system-always"
          label={t("settings-notifications.system_always")}
          hint={t(
            systemActive
              ? "settings-notifications.system_always_hint"
              : "settings-notifications.system_always_needs",
          )}
          wrapHint
        >
          <Switch
            on={systemActive && system.always}
            onChange={setSystemNotifyAlways}
            disabled={!systemActive}
            label={t("settings-notifications.system_always")}
          />
        </Row>

        <WebPushSettings
          active={browserActive}
          support={pushSupport}
          state={push}
          permission={system.permission}
        />

        <DesktopIslandRow />
      </Group>

      <Group
        title={t("settings-v2.section_notify_sound_quiet")}
        anchor="notify-sound-quiet"
        collapsible
        reveal={revealSoundQuiet}
      >
        <Row
          icon="volume"
          anchor="notify-sound"
          label={t("settings-notifications.sound")}
          hint={t("settings-notifications.sound_hint")}
          wrapHint
        >
          <Switch
            on={sound}
            onChange={setAttentionSoundEnabled}
            label={t("settings-notifications.sound")}
          />
        </Row>

        <UrgentCallRingRow onAvailable={markUrgentAvailable} />

        {state === "loading" && (
          <Row
            icon="moon"
            anchor="notify-quiet"
            label={t("settings-notifications.quiet")}
            hint={t("settings-notifications.quiet_hint")}
            wrapHint
          >
            <Spinner />
          </Row>
        )}

        {typeof state === "object" && (
          <Row
            icon="moon"
            anchor="notify-quiet"
            label={t("settings-notifications.load_failed")}
            hint={state.error}
            wrapHint
          >
            <Button tone="secondary" onClick={load}>
              {t("settings-notifications.retry")}
            </Button>
          </Row>
        )}

        {ready && (
          <>
            <Row
              icon="moon"
              anchor="notify-quiet"
              label={t("settings-notifications.quiet")}
              hint={
                quiet.enabled
                  ? t("settings-v2.notify_quiet_active_hint", {
                      start: clockText(quiet.start),
                      end: clockText(quiet.end),
                    })
                  : t("settings-notifications.quiet_hint")
              }
              wrapHint
            >
              <Switch
                on={quiet.enabled}
                onChange={(enabled) => saveQuiet({ enabled })}
                label={t("settings-notifications.quiet")}
              />
            </Row>
            {quiet.enabled && (
              <>
                <Row label={t("settings-notifications.quiet_start")} anchor="notify-quiet-start">
                  <input
                    type="time"
                    className={cx(settingsFieldClass, "sv2-time-field")}
                    aria-label={t("settings-notifications.quiet_start")}
                    value={quiet.start}
                    onChange={(e) =>
                      e.target.value && saveQuiet({ start: e.target.value.slice(0, 5) })
                    }
                  />
                </Row>
                <Row label={t("settings-notifications.quiet_end")} anchor="notify-quiet-end">
                  <input
                    type="time"
                    className={cx(settingsFieldClass, "sv2-time-field")}
                    aria-label={t("settings-notifications.quiet_end")}
                    value={quiet.end}
                    onChange={(e) =>
                      e.target.value && saveQuiet({ end: e.target.value.slice(0, 5) })
                    }
                  />
                </Row>
              </>
            )}
          </>
        )}
      </Group>

      <Group title={t("settings-v2.section_notify_agents")} anchor="done">
        {state === "loading" && (
          <Row
            icon="hand"
            anchor="notify-input"
            label={t("settings-notifications.input")}
            hint={t("settings-notifications.input_hint")}
            wrapHint
          >
            <Spinner />
          </Row>
        )}

        {typeof state === "object" && (
          <Row
            icon="hand"
            anchor="notify-input"
            label={t("settings-notifications.load_failed")}
            hint={state.error}
            wrapHint
          >
            <Button tone="secondary" onClick={load}>
              {t("settings-notifications.retry")}
            </Button>
          </Row>
        )}

        {ready && (
          <>
            <Row
              icon="hand"
              anchor="notify-input"
              label={t("settings-notifications.input")}
              hint={t("settings-notifications.input_hint")}
              wrapHint
            >
              <Switch
                on={prefs.input}
                onChange={(input) => void save({ input })}
                label={t("settings-notifications.input")}
              />
            </Row>

            <div
              data-row=""
              data-settings-row="notify-done"
              className="flex flex-col items-stretch gap-3 px-4 py-2.5 sm:flex-row sm:items-center"
            >
              <div className="flex min-w-0 flex-1 items-center gap-3">
                <span className="flex size-7 shrink-0 items-center justify-center rounded-control bg-inset text-ink-2 shadow-hairline">
                  <Icon name="check" size={14} />
                </span>
                <div className="min-w-0 flex-1">
                  <div data-row-label="" className="truncate text-meta text-ink">
                    {t("settings-notifications.done_title")}
                  </div>
                  <div
                    data-row-hint=""
                    data-compact-hint=""
                    title={t("settings-notifications.done_footer", { long })}
                    className="mt-0.5 truncate text-submeta text-ink-3"
                  >
                    {t("settings-notifications.done_footer", { long })}
                  </div>
                </div>
              </div>
              <div
                role="radiogroup"
                aria-label={t("settings-notifications.done_title")}
                className="sv2-segmented shrink-0 max-sm:w-full"
              >
                {DONE.map((option) => {
                  const on = prefs.done === option.v;
                  return (
                    <button
                      key={option.v}
                      type="button"
                      role="radio"
                      aria-checked={on}
                      onClick={() => !on && void save({ done: option.v })}
                      className="sv2-segment-btn"
                    >
                      {t(option.key)}
                    </button>
                  );
                })}
              </div>
            </div>
          </>
        )}

        <LowDistractionRows />
      </Group>

      <ReadGroup />

      <AttentionDecaySettings />

      <ExtensionAlertSettings />

      <Group title={t("settings-v2.section_notify_messages")} anchor="messages-sources" collapsible>
        <Suspense
          fallback={
            <div className="px-4 py-3">
              <Loading />
            </div>
          }
        >
          <NotificationsMessagesCard />
        </Suspense>
      </Group>
    </>
  );
}

function DesktopIslandRow() {
  const desktop = typeof window === "undefined" ? undefined : window.personaDesktop;
  const [island, setIsland] = useState<DesktopIsland | null>(null);
  const [busy, setBusy] = useState(false);
  const mountedRef = useRef(true);
  const busyRef = useRef(false);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      busyRef.current = false;
    };
  }, []);

  useEffect(() => {
    if (!desktop?.getIsland) return;
    let live = true;
    desktop.getIsland().then(
      (v: DesktopIsland) => {
        if (!live) return;
        setIsland(v);
        setIslandOn(v.enabled);
      },
      () => {},
    );
    return () => {
      live = false;
    };
  }, [desktop]);

  if (!island?.supported || !desktop?.setIslandEnabled) return null;

  const toggle = async (on: boolean) => {
    if (!mountedRef.current || busyRef.current) return;
    busyRef.current = true;
    setBusy(true);
    try {
      const next = await desktop.setIslandEnabled!(on);
      setIslandOn(next.enabled);
      if (mountedRef.current) setIsland(next);
    } catch (e) {
      if (mountedRef.current) {
        toast(t("settings-notifications.island_failed", { error: plainErrorText(e) }), "error");
      }
    } finally {
      busyRef.current = false;
      if (mountedRef.current) setBusy(false);
    }
  };

  return (
    <Row
      icon="machine"
      anchor="notify-island"
      label={t("settings-notifications.island")}
      hint={t("settings-notifications.island_hint")}
      wrapHint
    >
      <Switch
        on={island.enabled}
        onChange={(on) => void toggle(on)}
        disabled={busy}
        label={t("settings-notifications.island")}
      />
    </Row>
  );
}

function UrgentCallRingRow({ onAvailable }: { onAvailable: () => void }) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const [renderedOwner, setRenderedOwner] = useState(owner);
  const [urgent, setUrgent] = useState<UrgentSettings | null>(null);
  const [saving, setSaving] = useState(false);
  const mountedRef = useRef(true);
  const latest = useRef(0);
  const savingRef = useRef(false);
  const putController = useRef<AbortController | null>(null);
  const onAvailableRef = useRef(onAvailable);

  if (renderedOwner !== owner) {
    setRenderedOwner(owner);
    setUrgent(null);
    setSaving(false);
  }

  useLayoutEffect(() => {
    onAvailableRef.current = onAvailable;
  }, [onAvailable]);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      latest.current += 1;
      savingRef.current = false;
      putController.current?.abort();
      putController.current = null;
    };
  }, []);

  useEffect(() => {
    let live = true;
    const targetOwner = owner;
    latest.current += 1;
    savingRef.current = false;
    putController.current?.abort();
    putController.current = null;
    const controller = new AbortController();
    api<{ settings?: UrgentSettings; can_write?: boolean }>("/assistant/urgent-call", {
      signal: controller.signal,
    }).then(
      (r) => {
        if (
          !live ||
          !mountedRef.current ||
          credentialOwner() !== targetOwner ||
          r.can_write === false ||
          typeof r.settings?.ring_computers !== "boolean"
        ) {
          return;
        }
        setUrgent(r.settings);
        onAvailableRef.current();
      },
      () => {},
    );
    return () => {
      live = false;
      latest.current += 1;
      savingRef.current = false;
      controller.abort();
      putController.current?.abort();
      putController.current = null;
    };
  }, [owner]);

  if (!urgent) return null;

  const change = async (on: boolean) => {
    if (!mountedRef.current || savingRef.current) return;
    const targetOwner = owner;
    const id = ++latest.current;
    putController.current?.abort();
    const controller = new AbortController();
    putController.current = controller;
    const previous = urgent;
    savingRef.current = true;
    setSaving(true);
    setUrgent({ ...previous, ring_computers: on });
    const isCurrent = () =>
      mountedRef.current &&
      id === latest.current &&
      !controller.signal.aborted &&
      credentialOwner() === targetOwner;
    try {
      const r = await api<{ settings?: UrgentSettings }>("/assistant/urgent-call", {
        method: "PUT",
        json: { ...previous, ring_computers: on },
        signal: controller.signal,
      });
      if (!isCurrent()) return;
      if (r.settings) setUrgent(r.settings);
    } catch (e) {
      if (!isCurrent() || isAbort(e)) return;
      // The hub rejected the change: move the switch back and say so instead of swallowing it.
      setUrgent(previous);
      toast(t("settings-notifications.save_failed", { error: plainErrorText(e) }), "error");
    } finally {
      if (putController.current === controller) putController.current = null;
      if (id === latest.current) {
        savingRef.current = false;
        if (mountedRef.current) setSaving(false);
      }
    }
  };

  return (
    <Row
      icon="call"
      anchor="notify-urgent-computers"
      label={t("settings-notifications.urgent_computers")}
      hint={t("settings-v2.notify_urgent_hint")}
      wrapHint
    >
      <Switch
        on={urgent.ring_computers === true}
        onChange={(on) => void change(on)}
        disabled={saving}
        label={t("settings-notifications.urgent_computers")}
      />
    </Row>
  );
}

function LowDistractionRows() {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const [renderedOwner, setRenderedOwner] = useState(owner);
  const [state, setState] = useState<LowDistractionState>("loading");
  const [busy, setBusy] = useState(false);
  const [heldOpen, setHeldOpen] = useState(false);
  const mountedRef = useRef(true);
  const latest = useRef(0);
  const busyRef = useRef(false);
  const abort = useRef<AbortController | null>(null);

  if (renderedOwner !== owner) {
    setRenderedOwner(owner);
    setState("loading");
    setBusy(false);
    setHeldOpen(false);
  }

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      latest.current += 1;
      busyRef.current = false;
      abort.current?.abort();
      abort.current = null;
    };
  }, []);

  const load = useCallback(() => {
    const id = ++latest.current;
    const targetOwner = credentialOwner();
    abort.current?.abort();
    const controller = new AbortController();
    abort.current = controller;
    busyRef.current = false;
    setBusy(false);
    setHeldOpen(false);
    setState("loading");
    api<unknown>("/push/grading", { signal: controller.signal }).then(
      (r) => {
        if (!mountedRef.current || id !== latest.current || credentialOwner() !== targetOwner) return;
        const on = lnModeEnabled(r);
        setState({ on });
        setPushGrading(on);
      },
      (e) => {
        if (!mountedRef.current || id !== latest.current || credentialOwner() !== targetOwner || isAbort(e)) return;
        setState(missingRoute(e) ? "unsupported" : { error: plainErrorText(e) });
      },
    );
  }, []);

  useEffect(() => {
    load();
    const stop = onCredentialChange(load);
    return () => {
      stop();
      latest.current++;
      busyRef.current = false;
      abort.current?.abort();
    };
  }, [load, owner]);

  const toggle = async (on: boolean) => {
    if (!mountedRef.current || busyRef.current) return;
    const targetOwner = credentialOwner();
    const id = ++latest.current;
    abort.current?.abort();
    busyRef.current = true;
    setBusy(true);
    setState({ on });
    setPushGrading(on);
    try {
      const r = await api<unknown>("/push/grading", { method: "PUT", json: { enabled: on } });
      if (mountedRef.current && id === latest.current && credentialOwner() === targetOwner) {
        const next = lnModeEnabled(r);
        setState({ on: next });
        setPushGrading(next);
      }
    } catch (e) {
      if (!mountedRef.current || id !== latest.current || credentialOwner() !== targetOwner) return;
      setState({ on: !on });
      setPushGrading(!on);
      if (!isAbort(e)) {
        toast(t("settings-notifications.save_failed", { error: plainErrorText(e) }), "error");
      }
    } finally {
      if (id === latest.current) {
        busyRef.current = false;
        if (mountedRef.current) setBusy(false);
      }
    }
  };

  const label = t("settings-notifications.low_distraction");
  const scopedLabel = (
    <span className="inline-flex flex-wrap items-center gap-1.5">
      <span>{label}</span>
      <SettingMetaBadge kind="synced" />
    </span>
  );
  const enabled = typeof state === "object" && "on" in state && state.on;

  return (
    <>
      {typeof state === "object" && "error" in state ? (
        <div data-settings-row="low-distraction">
          <RowFailed
            text={t("settings-notifications.low_distraction_load_failed")}
            retry={t("settings-notifications.retry")}
            onRetry={load}
          />
        </div>
      ) : state === "unsupported" ? (
        <Row
          icon="bellOff"
          anchor="low-distraction"
          label={scopedLabel}
          hint={t("settings-notifications.low_distraction_unsupported")}
          wrapHint
        />
      ) : (
        <>
          <Row
            icon="bellOff"
            anchor="low-distraction"
            label={scopedLabel}
            hint={t("settings-notifications.low_distraction_hint")}
            wrapHint
          >
            {state === "loading" ? (
              <Spinner />
            ) : (
              <Switch
                on={state.on}
                onChange={(next) => void toggle(next)}
                disabled={busy}
                label={label}
              />
            )}
          </Row>
          {enabled && (
            <Row
              icon="bell"
              anchor="held-pushes"
              label={t("push-intercepts.held_entry")}
              hint={t("push-intercepts.held_entry_hint")}
              onClick={() => setHeldOpen(true)}
            />
          )}
        </>
      )}
      <HeldPushesDialog open={enabled && heldOpen} onClose={() => setHeldOpen(false)} />
    </>
  );
}
