// The assistant's html component, run on the web (#4215, docs/assistant/assistant-views.md "Free-form HTML
// rendering"; RFC Phases 1 & 3): loaded with the card only where the runtime may run (AssistantCard decides; this
// module and the runtime are lazy chunks).
//
// Execution lanes:
// - Verified Electron Desktop -> Tier 1 (native Chromium isolation + detached `WebContentsView` for side_panel/fullscreen)
// - Pure Web `sensitive` / default -> Lane 2A (QuickJS WASM worker + sanitize.ts + nonce frameShell)
// - Pure Web `non_sensitive` + Lab/user opt-in -> Lane 2B (opaque-origin `srcdoc` + `default-src 'none'` CSP + morphdom + SEP-1865)
// - Pure Web cross-origin `hello.sandbox_origin` -> Lane 2C (SEP-1865 dual-iframe proxy)
//
// `persona.reply` / `persona.open` and SEP-1865 `ui/message` / `ui/open-link` ALWAYS pass through Persona's native
// confirmation modal outside the frame before touching the hub.
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { currentLanguage, t } from "../i18n";
import { htmlRequest, judge, mounted, newBridge, prompted, unmounted, type BridgeAsk, type HtmlInstance } from "../lib/html-bridge";
import { conversationCards, useCards } from "../lib/assistant-views";
import { postHtmlAction } from "../lib/html-actions";
import type { UIItem } from "../lib/extension-ui";
import { uuid } from "../lib/format";
import { claimSlot, releaseSlot, runCard, type RunningCard } from "../lib/html-runtime/host";
import { cardHeight, CONTENT_MOST, FRAME_MIN, frameHeight } from "../lib/html-runtime/height";
import { HIDDEN_GRACE_MS } from "../lib/html-runtime/limits";
import { createMcpAppsHostBridge, type McpAppsHostBridge } from "../lib/html-runtime/mcp-apps-bridge";
import { extractStreamingHtmlParts } from "../lib/html-runtime/morphdom";
import {
  buildLane2CProxyUrl,
  buildNativeSandboxDocument,
  getDesktopHtmlSandbox,
} from "../lib/html-runtime/native-frame";
import { FRAME_SANDBOX, frameNonce } from "../lib/html-runtime/sanitize";
import type { StopReason } from "../lib/html-runtime/protocol";
import { observePageThemeTokens, readPageThemeTokens, type ThemeSnapshot } from "../lib/html-runtime/theme-tokens";
import {
  effectiveDisplayMode,
  isValidCrossOriginSandbox,
  isVerifiedDesktopTier1,
  normalizeDisplayMode,
  resolveHtmlExecutionLane,
  type ExecutionLane,
  type HtmlDisplayMode,
} from "../lib/html-runtime/tier-router";
import { useLinkManager } from "../lib/manager-choice";
import { useStore } from "../lib/store";
import { openTargetOf } from "./AssistantCard";
import { CardDisplayPortal, DetachedDesktopFrame } from "./HtmlCardOverlay";
import { Button, cx, Dialog, toast } from "./atoms";
import { Icon } from "./icons";
import "./intelligent-card.css";

type Phase = { kind: "idle" } | { kind: "queued" } | { kind: "loading" } | { kind: "running" } | { kind: "stopped"; reason: StopReason | "user" };

interface Asking {
  ask: BridgeAsk;
  resolve: (ok: boolean) => void;
}

const REASON: Record<StopReason | "user", string> = {
  user: "ui-htmlcard.stopped_user",
  time: "ui-htmlcard.limit_time",
  memory: "ui-htmlcard.limit_memory",
  size: "ui-htmlcard.limit_size",
  crash: "ui-htmlcard.crash",
};

const LANE_LABEL: Record<ExecutionLane, string> = {
  tier1: "ui-htmlcard.lane_tier1",
  lane2a: "ui-htmlcard.lane_2a",
  lane2b: "ui-htmlcard.lane_2b",
  lane2c: "ui-htmlcard.lane_2c",
};

export interface HtmlCardProps {
  item: UIItem;
  conversation: string;
  cardKey: string;
  version: number;
  page: string;
  fallback: string;
  /** Optional `View.display_mode` override ("inline" | "side_panel" | "fullscreen"). */
  displayMode?: HtmlDisplayMode;
  /** Optional Lab override (used in Demo Showcase / tests; defaults to store `assistant.intelligent_ui_v1`). */
  intelligentUI?: boolean;
  /** Optional Lab override (used in Demo Showcase / tests; defaults to store `assistant.visual_answers_lane2b`). */
  lane2bEnabled?: boolean;
  /** Optional cross-origin sandbox host override (defaults to store `sandboxOrigin`). */
  sandboxOrigin?: string;
  /** Optional local bridge handler for offline Demo Showcase previews (still shows native confirm modal first). */
  onLocalBridge?: (ask: BridgeAsk) => Promise<boolean> | boolean;
  /** Optional external display-mode change observer. */
  onDisplayModeChange?: (mode: HtmlDisplayMode) => void;
  /** Optional callback notified whenever a theme hot-update is pushed to the running frame. */
  onThemeHotUpdate?: (snap: ThemeSnapshot) => void;
  /** When true, omits outer border/radius/shadow so HtmlCard sits flush inside an enclosing unified card. */
  frameless?: boolean;
}

export default function HtmlCard({
  item,
  conversation,
  cardKey,
  version,
  page,
  fallback,
  displayMode: initialDisplayMode,
  intelligentUI: intelligentUIOverride,
  lane2bEnabled: lane2bOverride,
  sandboxOrigin: sandboxOriginOverride,
  onLocalBridge,
  onDisplayModeChange,
  onThemeHotUpdate,
  frameless = false,
}: HtmlCardProps) {
  const raw = item as UIItem & { html?: unknown; height?: unknown; sensitivity?: unknown; display_mode?: unknown };
  const html = typeof raw.html === "string" ? raw.html : "";
  const sensitivity = typeof raw.sensitivity === "string" ? raw.sensitivity : undefined;
  // the frame follows what the card draws, up to this; taller content scrolls inside it
  const most = cardHeight(raw.height);
  const componentKey = item.key ?? "";
  const manager = useLinkManager();
  const answered = useCards((s) => !!conversationCards(conversation, s).actions[cardKey]);
  const answeredRef = useRef(answered);
  answeredRef.current = answered;

  const storeIntelligentUI = useStore((s) => s.assistant?.intelligent_ui_v1 === true);
  const storeLane2b = useStore((s) => s.assistant?.visual_answers_lane2b === true);
  const storeSandboxOrigin = useStore((s) => s.sandboxOrigin);

  const intelligentUI = intelligentUIOverride ?? storeIntelligentUI;
  const lane2bLabEnabled = lane2bOverride ?? storeLane2b;
  const sandboxOrigin = sandboxOriginOverride ?? storeSandboxOrigin;

  const [userApprovedLane2b, setUserApprovedLane2b] = useState(false);
  const [requestedMode, setRequestedMode] = useState<HtmlDisplayMode>(() =>
    normalizeDisplayMode(initialDisplayMode ?? (typeof raw.display_mode === "string" ? raw.display_mode : "inline")),
  );
  const [viewportWidth, setViewportWidth] = useState(() => (typeof window !== "undefined" ? window.innerWidth : 1280));

  useEffect(() => {
    if (initialDisplayMode) setRequestedMode(normalizeDisplayMode(initialDisplayMode));
  }, [initialDisplayMode]);

  useEffect(() => {
    if (typeof window === "undefined") return;
    const onResize = () => setViewportWidth(window.innerWidth);
    window.addEventListener("resize", onResize);
    return () => window.removeEventListener("resize", onResize);
  }, []);

  const displayMode = effectiveDisplayMode(requestedMode, viewportWidth);

  const switchDisplayMode = useCallback(
    (next: HtmlDisplayMode) => {
      const normalized = normalizeDisplayMode(next);
      setRequestedMode(normalized);
      onDisplayModeChange?.(effectiveDisplayMode(normalized, viewportWidth));
    },
    [onDisplayModeChange, viewportWidth],
  );

  const rawDesktopSandbox = getDesktopHtmlSandbox();
  const desktopSandbox = isVerifiedDesktopTier1(rawDesktopSandbox) ? rawDesktopSandbox : null;

  const laneResolution = useMemo(
    () =>
      resolveHtmlExecutionLane({
        desktopSandbox,
        sandboxOrigin,
        sensitivity,
        lane2bLabEnabled,
        userApprovedLane2b,
      }),
    [desktopSandbox, sandboxOrigin, sensitivity, lane2bLabEnabled, userApprovedLane2b],
  );
  const lane = laneResolution.lane;

  const [theme, setTheme] = useState<ThemeSnapshot>(() => readPageThemeTokens());
  const themeRef = useRef(theme);
  themeRef.current = theme;

  const box = useRef<HTMLDivElement>(null);
  const frame = useRef<HTMLIFrameElement>(null);
  const [phase, setPhase] = useState<Phase>({ kind: "idle" });
  const [activeLane, setActiveLane] = useState<ExecutionLane>(lane);
  if (activeLane !== lane) {
    setActiveLane(lane);
    if (phase.kind !== "idle") setPhase({ kind: "idle" });
  }
  const [visible, setVisible] = useState(false);
  const [failed, setFailed] = useState(false);
  // how tall what the running card draws is (frame.js / native resize), null until it says
  const [content, setContent] = useState<number | null>(null);
  const [asking, setAsking] = useState<Asking | null>(null);
  // the question on screen, set as it is asked (onBridge) and cleared as it is answered
  const askingRef = useRef<Asking | null>(null);
  const slot = useRef<ReturnType<typeof claimSlot>>(null);
  const run = useRef<{ card: RunningCard; inst: HtmlInstance; lane: ExecutionLane; mcp?: McpAppsHostBridge } | null>(null);
  const bridge = useRef(newBridge());
  const alive = useRef(true);
  const detachedId = useMemo(() => `html-${cardKey || "local"}-${componentKey || "card"}-${uuid().slice(0, 8)}`, [cardKey, componentKey]);
  const detachedNonce = useMemo(() => frameNonce(), []);

  const halt = useCallback((next: Phase) => {
    const r = run.current;
    run.current = null;
    if (r) {
      bridge.current = unmounted(bridge.current, r.inst.nonce);
      r.mcp?.dispose();
      r.card.stop();
    }
    releaseSlot(slot.current);
    slot.current = null;
    askingRef.current?.resolve(false);
    if (!alive.current) return;
    setAsking(null);
    setPhase(next);
  }, []);

  const begin = useCallback(
    (force: boolean) => {
      if (slot.current) return;
      const s = claimSlot(() => halt({ kind: "queued" }), force);
      if (!s) return setPhase({ kind: "queued" });
      slot.current = s;
      setFailed(false);
      setContent(null);
      setPhase({ kind: "loading" });
    },
    [halt],
  );

  useEffect(() => {
    alive.current = true;
    const el = box.current;
    let hide: ReturnType<typeof setTimeout> | undefined;
    const io = new IntersectionObserver(([e]) => {
      clearTimeout(hide);
      if (e.isIntersecting) setVisible(true);
      else hide = setTimeout(() => setVisible(false), HIDDEN_GRACE_MS);
    });
    if (el) io.observe(el);
    return () => {
      io.disconnect();
      clearTimeout(hide);
      alive.current = false;
      halt({ kind: "idle" });
    };
  }, [halt]);

  // Observe live theme / tone / extension-theme switches and hot-update running cards without reloading them.
  useEffect(() => {
    return observePageThemeTokens((snap) => {
      setTheme(snap);
      const r = run.current;
      if (r) {
        r.card.updateTheme?.(snap.dark, snap.vars);
        r.mcp?.sendHostContextChanged({
          theme: snap.dark ? "dark" : "light",
          themeVars: snap.vars,
          displayMode,
        });
        onThemeHotUpdate?.(snap);
      }
    });
  }, [displayMode, onThemeHotUpdate]);

  // Reset running or loading instance cleanly when lane or portal mount boundary changes so the new iframe mounts cleanly.
  const isPortal = displayMode !== "inline";
  const prevMountKeyRef = useRef(`${lane}:${isPortal}`);
  useEffect(() => {
    const nextMountKey = `${lane}:${isPortal}`;
    if (prevMountKeyRef.current !== nextMountKey) {
      prevMountKeyRef.current = nextMountKey;
      halt({ kind: "idle" });
    }
  }, [lane, isPortal, halt]);

  // on screen (or detached in side_panel/fullscreen): start; off screen: torn down
  const shouldBeActive = visible || displayMode !== "inline";
  useEffect(() => {
    if (shouldBeActive && phase.kind === "idle") begin(false);
    if (!shouldBeActive && (phase.kind === "loading" || phase.kind === "running" || phase.kind === "queued")) halt({ kind: "idle" });
  }, [shouldBeActive, phase.kind, begin, halt]);

  const onBridge = useCallback(
    async (inst: HtmlInstance, kind: "reply" | "open", value: string): Promise<boolean> => {
      const msg = kind === "reply" ? { nonce: inst.nonce, kind, text: value } : { nonce: inst.nonce, kind, url: value };
      const verdict = judge(bridge.current, msg, inst.version, Date.now());
      // one question at a time: the place is taken now, not when React draws it (a card can call 200 times in one turn)
      if (!verdict.ok || askingRef.current) return false;
      if (verdict.ask.kind === "reply" && answeredRef.current && !onLocalBridge) return false;
      const ok = await new Promise<boolean>((resolve) => {
        const a: Asking = {
          ask: verdict.ask,
          resolve: (yes) => {
            if (askingRef.current === a) askingRef.current = null;
            resolve(yes);
          },
        };
        askingRef.current = a;
        setAsking(a);
      });
      bridge.current = prompted(bridge.current, !ok, Date.now());
      if (!ok) return false;
      if (run.current && run.current.inst.nonce !== inst.nonce) return false;
      if (onLocalBridge) {
        return Boolean(await onLocalBridge(verdict.ask));
      }
      const out = await postHtmlAction(inst.conversation, inst.key, htmlRequest(inst, verdict.ask, uuid()));
      if (!out.ok) {
        if (out.outcome === "answered_elsewhere") toast(t("ui-htmlcard.elsewhere"));
        else if (out.outcome === "changed") toast(t("ui-htmlcard.changed"));
        else toast(t("ui-htmlcard.failed", { error: out.message ?? "" }), "error");
        return false;
      }
      if (verdict.ask.kind === "open") openTargetOf(out.open ?? verdict.ask.url, manager);
      return true;
    },
    [manager, onLocalBridge],
  );

  // Use detached Desktop WebContentsView when running verified Desktop Tier 1 in side_panel/fullscreen.
  const useDesktopDetached = Boolean(desktopSandbox && lane === "tier1" && displayMode !== "inline");

  // the frame is in the page once loading: start the selected execution lane in it
  useEffect(() => {
    if (useDesktopDetached) return;
    if (phase.kind !== "loading" || run.current || !frame.current) return;
    const f = frame.current;
    const inst: HtmlInstance = { nonce: uuid(), conversation, key: cardKey, componentKey, page, version };
    bridge.current = mounted(bridge.current, inst);
    const snap = themeRef.current;

    if (lane === "lane2a") {
      f.removeAttribute("name");
      f.removeAttribute("src");
      const card = runCard({
        frame: f,
        html,
        info: { width: Math.round(f.clientWidth) || 320, height: most, dpr: window.devicePixelRatio || 1, lang: currentLanguage(), dark: snap.dark },
        themeVars: snap.vars,
        onBridge: (kind, value) => onBridge(inst, kind, value),
        onState: (s) => {
          if (!alive.current || run.current?.inst.nonce !== inst.nonce) return;
          if (s.kind === "running") setPhase({ kind: "running" });
          if (s.kind === "stopped" && s.reason !== "user") halt({ kind: "stopped", reason: s.reason });
        },
        onHeight: (h) => alive.current && run.current?.inst.nonce === inst.nonce && setContent(h),
        onError: () => alive.current && setFailed(true),
      });
      run.current = { card, inst, lane };
      return;
    }

    // Tier 1 (Desktop inline), Lane 2B (non-sensitive opaque-origin srcdoc), or Lane 2C (cross-origin proxy)
    const fNonce = frameNonce();
    const validatedSandboxOrigin = lane === "lane2c" ? isValidCrossOriginSandbox(sandboxOrigin) : null;
    const targetOrigin = validatedSandboxOrigin ?? "*";
    const postToGuest = (message: Record<string, unknown>) => {
      f.contentWindow?.postMessage(message, targetOrigin);
    };

    const mcp = createMcpAppsHostBridge({
      nonce: fNonce,
      getContext: () => ({
        theme: themeRef.current.dark ? "dark" : "light",
        themeVars: themeRef.current.vars,
        locale: currentLanguage(),
        containerWidth: Math.round(f.clientWidth) || 320,
        displayMode,
        availableDisplayModes: ["inline", "side_panel", "fullscreen"],
        tier: lane,
        networkBlocked: true,
      }),
      postToGuest,
      onMessage: (text) => onBridge(inst, "reply", text),
      onOpenLink: (url) => onBridge(inst, "open", url),
      onSizeChanged: (h) => {
        if (alive.current && run.current?.inst.nonce === inst.nonce) setContent(h);
      },
      onRequestDisplayMode: (next) => {
        switchDisplayMode(next);
        return next;
      },
    });

    let stopped = false;
    const onMessage = (e: MessageEvent) => {
      if (stopped || e.source !== f.contentWindow) return;
      if (validatedSandboxOrigin && e.origin !== validatedSandboxOrigin) return;
      const m = e.data as Record<string, unknown> | null;
      if (!m || typeof m !== "object") return;
      // SEP-1865 JSON-RPC 2.0 request / notification
      if (m.jsonrpc === "2.0" && typeof m.method === "string") {
        void mcp.handleGuestMessage(m);
        return;
      }
      // Persona native bridge envelope (verified by per-frame nonce)
      if (m.__personaBridge === true && m.n === fNonce) {
        if (m.kind === "ready") {
          if (alive.current && run.current?.inst.nonce === inst.nonce) setPhase({ kind: "running" });
          return;
        }
        if (m.kind === "resize" && typeof m.height === "number" && Number.isFinite(m.height) && m.height >= 0 && m.height <= CONTENT_MOST) {
          if (alive.current && run.current?.inst.nonce === inst.nonce) setContent(Math.ceil(m.height));
          return;
        }
        if ((m.kind === "reply" || m.kind === "open") && typeof m.value === "string" && typeof m.id === "number") {
          const reqId = m.id;
          void onBridge(inst, m.kind, m.value).then((ok) => {
            if (!stopped) postToGuest({ __personaSettle: true, id: reqId, ok, n: fNonce });
          });
        }
      }
    };
    window.addEventListener("message", onMessage);

    if (lane === "tier1" && desktopSandbox) {
      f.setAttribute("name", `${desktopSandbox.frameMarker}${fNonce}`);
    } else {
      f.removeAttribute("name");
    }

    if (validatedSandboxOrigin) {
      f.removeAttribute("srcdoc");
      f.src = buildLane2CProxyUrl(validatedSandboxOrigin, fNonce);
      if (alive.current) setPhase({ kind: "running" });
    } else {
      f.removeAttribute("src");
      f.srcdoc = buildNativeSandboxDocument({
        html,
        nonce: fNonce,
        tier: lane,
        dark: snap.dark,
        themeVars: snap.vars,
      });
    }

    const card: RunningCard = {
      stop: () => {
        if (stopped) return;
        stopped = true;
        window.removeEventListener("message", onMessage);
        mcp.dispose();
        f.removeAttribute("src");
        f.srcdoc = "";
      },
      updateTheme: (dark, vars) => {
        if (stopped) return;
        postToGuest({ __personaHost: "theme", n: fNonce, dark, vars });
      },
    };
    run.current = { card, inst, lane, mcp };
    // Expose morphdom push helper for callers / demos that stream incremental HTML updates.
    void extractStreamingHtmlParts;
  }, [
    useDesktopDetached,
    phase.kind,
    html,
    most,
    conversation,
    cardKey,
    componentKey,
    page,
    version,
    lane,
    desktopSandbox,
    sandboxOrigin,
    displayMode,
    onBridge,
    halt,
    switchDisplayMode,
  ]);

  // a frame that never says how tall its content is (no ResizeObserver) is shown at its most after a second
  useEffect(() => {
    if (phase.kind !== "running" || content !== null) return;
    const timer = setTimeout(() => setContent((c) => c ?? most), 1000);
    return () => clearTimeout(timer);
  }, [phase.kind, content, most]);

  const live = phase.kind === "loading" || phase.kind === "running";
  const dark = theme.dark;
  const label = item.title ? t("ui-htmlcard.frame_titled", { title: item.title }) : t("ui-htmlcard.frame");
  const note = phase.kind === "stopped" ? t(REASON[phase.reason]) : phase.kind === "queued" ? t("ui-htmlcard.queued") : phase.kind === "loading" ? t("ui-htmlcard.loading") : "";
  const laneLabel = t(LANE_LABEL[lane]);

  const frameViewport = useDesktopDetached && desktopSandbox ? (
    <DetachedDesktopFrame
      desktopBridge={desktopSandbox}
      id={detachedId}
      nonce={detachedNonce}
      displayMode={displayMode as "side_panel" | "fullscreen"}
      html={html}
      theme={theme}
      onBridge={(kind, value) => {
        const inst: HtmlInstance = { nonce: detachedNonce, conversation, key: cardKey, componentKey, page, version };
        if (bridge.current.current?.nonce !== detachedNonce) {
          bridge.current = mounted(bridge.current, inst);
        }
        return onBridge(inst, kind, value);
      }}
      onCrash={() => halt({ kind: "stopped", reason: "crash" })}
      onClose={() => switchDisplayMode("inline")}
    />
  ) : live ? (
    // As tall as what the card draws, between FRAME_MIN and `most` in inline mode (full height in side_panel/fullscreen);
    // unseen until the frame first says how tall that is, so it never jumps.
    <div
      className={cx("relative", displayMode !== "inline" && "flex min-h-0 flex-1 flex-col p-3")}
      style={displayMode === "inline" ? { height: content === null ? FRAME_MIN : frameHeight(content, most) } : { minHeight: 360 }}
      data-html-frame-height={displayMode === "inline" && content !== null ? frameHeight(content, most) : undefined}
    >
      <iframe
        key={`${lane}-${isPortal ? "portal" : "inline"}`}
        ref={frame}
        sandbox={FRAME_SANDBOX}
        referrerPolicy="no-referrer"
        title={label}
        style={{ colorScheme: dark ? "dark" : "light" }}
        className={cx(
          "block w-full border-0 bg-transparent",
          displayMode === "inline" ? "size-full" : "min-h-0 flex-1",
          displayMode === "inline" && (phase.kind === "loading" || content === null) && "opacity-0",
        )}
      />
    </div>
  ) : (
    // stopped, waiting or not run: the card's words, as tall as they are, up to the same most
    <p className="overflow-auto px-4 py-3 text-[13px] leading-relaxed whitespace-pre-wrap break-words text-ink-2 select-text" style={{ maxHeight: most }}>
      {fallback}
    </p>
  );

  const controlButtons = (
    <>
      {laneResolution.canOfferLane2bUpgrade && (
        <Button
          tone="quiet"
          onClick={() => setUserApprovedLane2b(true)}
          className="h-6 shrink-0 px-2 text-submeta"
          data-html-upgrade-lane2b=""
        >
          <span className="truncate">{t("ui-htmlcard.run_native_sandbox")}</span>
        </Button>
      )}
      {intelligentUI && displayMode === "inline" && (
        <>
          <Button
            tone="quiet"
            onClick={() => switchDisplayMode("side_panel")}
            title={t("ui-htmlcard.mode_side_panel")}
            className="hidden h-6 shrink-0 px-1.5 text-submeta sm:inline-flex"
            data-html-mode="side_panel"
          >
            <span className="truncate">{t("ui-htmlcard.mode_side_panel")}</span>
          </Button>
          <Button
            tone="quiet"
            onClick={() => switchDisplayMode("fullscreen")}
            title={t("ui-htmlcard.mode_fullscreen")}
            className="h-6 shrink-0 px-1.5 text-submeta"
            data-html-mode="fullscreen"
          >
            <span className="truncate">{t("ui-htmlcard.mode_fullscreen")}</span>
          </Button>
        </>
      )}
      {live ? (
        <Button tone="quiet" icon="stop" onClick={() => halt({ kind: "stopped", reason: "user" })} className="shrink-0">
          <span className="truncate">{t("ui-htmlcard.stop")}</span>
        </Button>
      ) : phase.kind === "queued" || phase.kind === "stopped" ? (
        <Button tone="quiet" icon={phase.kind === "queued" ? "play" : "retry"} onClick={() => begin(true)} className="shrink-0">
          <span className="truncate">{t(phase.kind === "queued" ? "ui-htmlcard.run" : "ui-htmlcard.retry")}</span>
        </Button>
      ) : null}
    </>
  );

  const confirmDialog = asking && (
    <Dialog
      open
      onClose={() => {
        asking.resolve(false);
        setAsking(null);
      }}
      width={420}
      title={t(asking.ask.kind === "reply" ? "ui-htmlcard.confirm_reply_title" : "ui-htmlcard.confirm_open_title")}
      footer={
        <>
          <button
            type="button"
            onClick={() => {
              asking.resolve(false);
              setAsking(null);
            }}
            className="p-v14-confirm-cancel"
          >
            <span className="truncate">{t("common.cancel")}</span>
          </button>
          <button
            type="button"
            onClick={() => {
              asking.resolve(true);
              setAsking(null);
            }}
            className="p-v14-confirm-send"
          >
            <span className="truncate">{t(asking.ask.kind === "reply" ? "ui-htmlcard.send" : "ui-htmlcard.open")}</span>
          </button>
        </>
      }
    >
      <div className="flex flex-col gap-2.5 text-[13px] leading-relaxed break-words text-ink-2" data-html-confirm={asking.ask.kind}>
        <p>{t("ui-htmlcard.confirm_from")}</p>
        <p className="text-[12px] text-ink-3">{t(asking.ask.kind === "reply" ? "ui-htmlcard.will_send" : "ui-htmlcard.will_open")}</p>
        <p className={cx("p-v14-confirm-quote max-h-64 overflow-auto select-text", asking.ask.kind === "reply" ? "whitespace-pre-wrap" : "break-all")}>
          {asking.ask.kind === "reply" ? asking.ask.text : asking.ask.url}
        </p>
      </div>
    </Dialog>
  );

  return (
    <div
      ref={box}
      className={cx(
        "card-ui",
        intelligentUI
          ? "p-html-seamless-shell group"
          : frameless
            ? "relative overflow-hidden bg-transparent"
            : "relative overflow-hidden rounded-card bg-surface shadow-card",
      )}
      data-assistant-card="html"
      data-html-state={phase.kind}
      data-html-reason={phase.kind === "stopped" ? phase.reason : undefined}
      data-html-lane={lane}
      data-html-display-mode={displayMode}
      data-html-seamless={intelligentUI ? "1" : undefined}
      data-frameless={frameless ? "1" : undefined}
    >
      {intelligentUI ? (
        displayMode === "inline" ? (
          // Phase 1 Seamless / Flat / Compact de-noised container: whisper-quiet floating pill (inline only).
          <div
            data-html-floating-bar=""
            className="p-html-floating-bar pointer-events-auto transition-opacity"
          >
            <span className="truncate font-medium text-ink-2">{item.title || t("ui-htmlcard.badge_short")}</span>
            {note && <span className="shrink-0 truncate opacity-80" role="status">· {note}</span>}
            {controlButtons}
          </div>
        ) : null
      ) : (
        // Legacy header preserved 100% when intelligent_ui_v1 is off.
        <div className="flex min-w-0 items-center gap-2 border-b border-line py-1 pr-1.5 pl-4 text-[11.5px] text-ink-3">
          <Icon name="read" size={12} className="shrink-0" />
          <span className="min-w-0 flex-1 truncate">{label}</span>
          {note && <span className="min-w-0 shrink truncate" role="status">{note}</span>}
          {controlButtons}
        </div>
      )}

      {displayMode === "inline" ? (
        frameViewport
      ) : (
        <>
          <div className="flex items-center justify-between gap-2 px-1 py-2 text-tree-row text-ink-3">
            <span className="truncate">{item.title || t("ui-htmlcard.badge_short")} · {t(displayMode === "fullscreen" ? "ui-htmlcard.mode_fullscreen" : "ui-htmlcard.mode_side_panel")}</span>
            <button type="button" onClick={() => switchDisplayMode("inline")} className="p-v14-mode-btn shrink-0">
              {t("ui-htmlcard.mode_inline")}
            </button>
          </div>
          <CardDisplayPortal
            mode={displayMode}
            title={item.title || label}
            badge={laneLabel}
            onModeChange={switchDisplayMode}
            actions={live ? (
              <button type="button" onClick={() => halt({ kind: "stopped", reason: "user" })} className="p-v14-mode-btn shrink-0">
                <Icon name="stop" size={11} />
                <span>{t("ui-htmlcard.stop")}</span>
              </button>
            ) : phase.kind === "queued" || phase.kind === "stopped" ? (
              <button type="button" onClick={() => begin(true)} className="p-v14-mode-btn shrink-0">
                <Icon name="retry" size={11} />
                <span>{t("ui-htmlcard.retry")}</span>
              </button>
            ) : null}
          >
            {frameViewport}
          </CardDisplayPortal>
        </>
      )}

      {failed && live && (
        <p className="border-t border-line px-4 py-1.5 text-[11.5px] text-ink-3" role="status">
          {t("ui-htmlcard.error_line")}
        </p>
      )}
      {confirmDialog}
    </div>
  );
}
