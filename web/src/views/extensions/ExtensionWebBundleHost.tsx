// Unforgeable native host chrome & Tier 1 QuickJS Web sandbox container for extension Web bundles (#22675):
//
// - Renders an unforgeable Persona identity header strip OUTSIDE the sandbox display frame showing the extension's
//   icon & name, verified market publisher badge (or prominent amber "Unsigned / Local" badge),
//   "Sandboxed Web View · Offline" indicator, optional fallback switch, and one-click "Disable / Revoke" control;
// - Runs the extension bundle strictly inside Persona's verified QuickJS Worker + fixed nonce srcdoc display frame
//   (lib/html-runtime/, sandbox="allow-scripts", zero external egress, zero cookies/tokens);
// - Clicking "Disable / Revoke" (or receiving an external state/digest change) immediately terminates the QuickJS
//   worker and tears down the display frame before the network round-trip completes;
// - Keeps the sandbox frame in its own isolated stacking context (`isolate overflow-hidden z-0`) so custom content
//   can never overlap app navigation, header chrome, or native confirmation dialogs.
import { useCallback, useEffect, useRef, useState } from "react";
import { currentLanguage, t } from "../../i18n";
import { errorText } from "../../lib/api";
import {
  canOwnerAuthorize,
  defaultWebBundleClient,
  deriveRiskGateState,
  type ExtensionWebBundleClient,
  type WebBundlePageStatus,
  type WebBundlePayload,
} from "../../lib/extension-web-bundle";
import { runCard } from "../../lib/html-runtime/host";
import type { StopReason } from "../../lib/html-runtime/protocol";
import { FRAME_SANDBOX } from "../../lib/html-runtime/sanitize";
import { Button, cx, Loading, Pill, Spinner } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { nameBesideTitle, navIcon } from "./ExtensionSlots";
import { ExtensionWebRiskCard } from "./ExtensionWebRiskCard";
import { NavPageIcon } from "./NavPageIcon";

type SandboxPhase =
  | { kind: "loading" }
  | { kind: "running" }
  | { kind: "stopped"; reason: StopReason | "user" | "revoked" | "digest_mismatch" };

const STOP_REASON_KEY: Record<StopReason | "user" | "revoked" | "digest_mismatch", string> = {
  user: "extensions-webbundle.runtime_stopped_user",
  revoked: "extensions-webbundle.runtime_stopped_revoked",
  time: "extensions-webbundle.runtime_limit_time",
  memory: "extensions-webbundle.runtime_limit_memory",
  size: "extensions-webbundle.runtime_limit_size",
  crash: "extensions-webbundle.runtime_crash",
  digest_mismatch: "extensions-webbundle.payload_digest_mismatch",
};

export interface ExtensionWebBundleHostProps {
  status: WebBundlePageStatus;
  payload: WebBundlePayload;
  manager?: string;
  revoking?: boolean;
  /** Called immediately after tearing down the sandbox worker and display frame. */
  onRevoke: () => void | Promise<void>;
  onSwitchToFallback?: () => void;
  /** Optional custom worker factory for tests. */
  worker?: () => Worker;
  /** Optional height class override for embedded layouts (defaults to full flexible container). */
  className?: string;
}

export function ExtensionWebBundleHost({
  status,
  payload,
  manager,
  revoking = false,
  onRevoke,
  onSwitchToFallback,
  worker,
  className,
}: ExtensionWebBundleHostProps) {
  const frame = useRef<HTMLIFrameElement | null>(null);
  const [frameEl, setFrameEl] = useState<HTMLIFrameElement | null>(null);
  const setFrameRef = useCallback((el: HTMLIFrameElement | null) => {
    frame.current = el;
    setFrameEl(el);
  }, []);
  const run = useRef<{ stop: () => void; disarm: () => void } | null>(null);
  const mounted = useRef(true);

  const authorized = deriveRiskGateState(status) === "enabled";
  const digestMatches = Boolean(status.digest && payload.digest === status.digest && payload.revision === status.revision);

  const [phase, setPhase] = useState<SandboxPhase>(() => {
    if (!authorized) return { kind: "stopped", reason: "revoked" };
    if (!digestMatches) return { kind: "stopped", reason: "digest_mismatch" };
    return { kind: "loading" };
  });
  const [hasScriptError, setHasScriptError] = useState(false);
  const [runEpoch, setRunEpoch] = useState(0);

  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);

  const teardown = useCallback((reason: StopReason | "user" | "revoked" | "digest_mismatch") => {
    const active = run.current;
    run.current = null;
    if (active) {
      active.disarm();
      active.stop();
    }
    if (frame.current) {
      // Clear the display frame immediately so revoked content cannot linger visually.
      frame.current.srcdoc = "";
    }
    if (mounted.current) setPhase({ kind: "stopped", reason });
  }, []);

  const live = authorized && digestMatches && (phase.kind === "loading" || phase.kind === "running");

  // Re-evaluate sandbox eligibility whenever authorization, digest match, payload, or retry epoch changes.
  // Moving back to "loading" remounts the iframe so the runner effect below can restart QuickJS cleanly.
  useEffect(() => {
    if (!authorized) {
      teardown("revoked");
      return;
    }
    if (!digestMatches) {
      teardown("digest_mismatch");
      return;
    }
    setHasScriptError(false);
    setPhase((prev) => (prev.kind === "loading" ? prev : { kind: "loading" }));
  }, [authorized, digestMatches, payload.html, payload.assets, payload.digest, payload.revision, runEpoch, worker, teardown]);

  // Mount & start the QuickJS Worker runtime only when authorized, digest-verified, and the iframe is mounted.
  useEffect(() => {
    if (!live || !frameEl) return;

    let effectActive = true;
    const disarm = () => {
      effectActive = false;
    };
    const card = runCard({
      frame: frameEl,
      html: payload.html,
      profile: "extension_web",
      bundleAssets: payload.assets,
      info: {
        width: Math.round(frameEl.clientWidth) || 720,
        height: Math.round(frameEl.clientHeight) || 520,
        dpr: typeof window !== "undefined" ? window.devicePixelRatio || 1 : 1,
        lang: currentLanguage(),
        dark: typeof document !== "undefined" && document.documentElement.classList.contains("dark"),
        profile: "extension_web",
        bridge: "none",
      },
      // Tier 1 extension Web bundles are strictly offline: never invoke assistant reply/open bridge.
      onBridge: async () => false,
      onState: (s) => {
        if (!effectActive) return;
        if (s.kind === "running") setPhase({ kind: "running" });
        else if (s.kind === "stopped") {
          run.current = null;
          setPhase({ kind: "stopped", reason: s.reason });
        }
      },
      onError: () => {
        if (effectActive) setHasScriptError(true);
      },
      ...(worker ? { worker } : {}),
    });
    let stopped = false;
    const stopOnce = () => {
      if (stopped) return;
      stopped = true;
      card.stop();
    };
    if (effectActive) {
      run.current = { stop: stopOnce, disarm };
    }

    return () => {
      effectActive = false;
      if (run.current?.stop === stopOnce) run.current = null;
      stopOnce();
      frameEl.srcdoc = "";
    };
  }, [live, frameEl, payload.html, payload.assets, payload.digest, payload.revision, runEpoch, worker]);

  const handleRevoke = useCallback(() => {
    // Immediate local teardown before any network call: worker terminated and frame cleared at once.
    teardown("revoked");
    void onRevoke();
  }, [teardown, onRevoke]);

  const dark = typeof document !== "undefined" && document.documentElement.classList.contains("dark");
  const subtitle = nameBesideTitle(status.extension_name, status.page_title);
  const publisherLabel = status.publisher.verified
    ? status.publisher.name
      ? t("extensions-webbundle.publisher_verified", { name: status.publisher.name })
      : t("extensions-webbundle.publisher_verified_default")
    : t("extensions-webbundle.publisher_unsigned");
  const frameTitle = t("extensions-webbundle.frame_title", {
    extension: status.extension_name || status.extension_id,
    page: status.page_title || status.page_id,
  });

  return (
    <div
      className={cx("flex min-h-[480px] flex-1 flex-col overflow-hidden rounded-card bg-surface shadow-card", className)}
      data-extension-web-host=""
      data-sandbox-state={phase.kind}
      data-sandbox-reason={phase.kind === "stopped" ? phase.reason : undefined}
      data-extension-id={status.extension_id}
      data-page-id={status.page_id}
    >
      {/* Unforgeable native Persona identity bar strictly outside the sandbox frame */}
      <div
        className="relative z-10 flex shrink-0 flex-wrap items-center gap-2 border-b border-line bg-surface px-3.5 py-2 sm:px-4"
        data-extension-web-chrome=""
      >
        <span className="flex size-6 shrink-0 items-center justify-center rounded-[7px] bg-field text-ink-2">
          <NavPageIcon
            icon={navIcon(status.icon)}
            navIconUrl={status.nav_icon_url}
            manager={manager}
            size={13}
            templateSize={14}
          />
        </span>

        <div className="flex min-w-0 items-center gap-1.5">
          <span className="truncate text-meta font-semibold text-ink" data-chrome-extension-name="">
            {status.extension_name}
          </span>
          {subtitle && (
            <span className="hidden truncate text-label text-ink-3 sm:inline">
              · {status.page_title}
            </span>
          )}
        </div>

        <Pill tone={status.publisher.verified ? "green" : "orange"}>
          <span className="inline-flex items-center gap-1" data-chrome-publisher-verified={status.publisher.verified ? "true" : "false"}>
            <Icon name={status.publisher.verified ? "check" : "warning"} size={10.5} stroke={2.2} className="shrink-0" />
            <span>{publisherLabel}</span>
          </span>
        </Pill>

        <Pill>
          <span className="inline-flex items-center gap-1" data-chrome-sandbox-badge="">
            <Icon name="lock" size={10.5} stroke={2.1} className="shrink-0" />
            <span>{t("extensions-webbundle.sandbox_badge")}</span>
          </span>
        </Pill>

        <span className="flex-1" />

        {status.fallback_ui && onSwitchToFallback && (
          <Button
            tone="quiet"
            size="sm"
            icon="arrowRight"
            testId="ext-web-chrome-fallback-btn"
            onClick={onSwitchToFallback}
          >
            <span className="truncate">{t("extensions-webbundle.standard_view")}</span>
          </Button>
        )}

        <Button
          tone="danger"
          size="sm"
          icon="shieldAlert"
          busy={revoking}
          disabled={revoking || (phase.kind === "stopped" && phase.reason === "revoked")}
          testId="ext-web-revoke-btn"
          onClick={handleRevoke}
        >
          <span className="truncate">
            {revoking ? t("extensions-webbundle.revoking") : t("extensions-webbundle.revoke_button")}
          </span>
        </Button>
      </div>

      {/* Strictly isolated sandbox viewport: cannot escape or stack above Persona chrome/dialogs */}
      <div className="relative isolate z-0 flex min-h-[420px] flex-1 flex-col overflow-hidden bg-page" data-extension-web-sandbox="">
        {live ? (
          <>
            {phase.kind === "loading" && (
              <div className="pointer-events-none absolute inset-0 z-10 flex items-center justify-center gap-2 bg-page/80 text-tree-row text-ink-3" role="status">
                <Spinner size={13} />
                <span>{t("extensions-webbundle.runtime_loading")}</span>
              </div>
            )}
            <iframe
              ref={setFrameRef}
              sandbox={FRAME_SANDBOX}
              referrerPolicy="no-referrer"
              title={frameTitle}
              style={{ colorScheme: dark ? "dark" : "light" }}
              className="block size-full min-h-[420px] flex-1 border-0 bg-transparent"
            />
          </>
        ) : (
          <div className="flex flex-1 flex-col items-center justify-center gap-3 px-6 py-10 text-center" role="status">
            <span className="flex size-10 items-center justify-center rounded-full bg-inset text-ink-3 shadow-hairline">
              <Icon name={phase.kind === "stopped" && phase.reason === "revoked" ? "lock" : "shieldAlert"} size={18} />
            </span>
            <p className="max-w-md text-meta leading-relaxed text-ink-2">
              {t(STOP_REASON_KEY[phase.kind === "stopped" ? phase.reason : !authorized ? "revoked" : "digest_mismatch"])}
            </p>
            <div className="flex flex-wrap items-center justify-center gap-2">
              {phase.kind === "stopped" && phase.reason !== "revoked" && phase.reason !== "digest_mismatch" && (
                <Button tone="secondary" size="sm" icon="retry" testId="ext-web-retry-btn" onClick={() => setRunEpoch((n) => n + 1)}>
                  <span className="truncate">{t("extensions-webbundle.runtime_retry")}</span>
                </Button>
              )}
              {status.fallback_ui && onSwitchToFallback && (
                <Button tone="quiet" size="sm" icon="arrowRight" onClick={onSwitchToFallback}>
                  <span className="truncate">{t("extensions-webbundle.open_standard_view")}</span>
                </Button>
              )}
            </div>
          </div>
        )}
      </div>

      {hasScriptError && live && (
        <p className="relative z-10 shrink-0 border-t border-line bg-surface px-4 py-1.5 text-submeta text-ink-3" role="status">
          {t("extensions-webbundle.runtime_error_line")}
        </p>
      )}
    </div>
  );
}

const REVIEW_POLL_MS = 2000;

export interface ExtensionWebBundleViewProps {
  extensionId: string;
  pageId: string;
  manager?: string;
  /** Optional pre-loaded status (skips initial fetch when provided). */
  initialStatus?: WebBundlePageStatus;
  /** Mockable API client adapter matching PR 2/3 endpoints. */
  client?: ExtensionWebBundleClient;
  onSwitchToFallback?: (fallbackUi: string) => void;
  onOpenReviewSession?: (sessionId: string, machineId?: string) => void;
  worker?: () => Worker;
}

/**
 * Full stateful controller for a custom extension Web page:
 * fetches authoritative status, drives the 3-state Risk & Authorization Card until `enabled`,
 * loads the digest-bound bundle payload, mounts `ExtensionWebBundleHost`, and tears down immediately on revoke.
 */
export function ExtensionWebBundleView({
  extensionId,
  pageId,
  manager,
  initialStatus,
  client = defaultWebBundleClient,
  onSwitchToFallback,
  onOpenReviewSession,
  worker,
}: ExtensionWebBundleViewProps) {
  const [status, setStatus] = useState<WebBundlePageStatus | null>(initialStatus ?? null);
  const [payload, setPayload] = useState<WebBundlePayload | null>(null);
  const [loading, setLoading] = useState(!initialStatus);
  const [busyAction, setBusyAction] = useState<"review" | "authorize" | null>(null);
  const [revoking, setRevoking] = useState(false);
  const [error, setError] = useState<string | null>(null);

  // Load status on mount or target change.
  useEffect(() => {
    if (initialStatus) {
      setStatus(initialStatus);
      setLoading(false);
      return;
    }
    let cancelled = false;
    setLoading(true);
    setError(null);
    setPayload(null);
    client
      .getStatus(extensionId, pageId, manager)
      .then((next) => {
        if (!cancelled) {
          setStatus(next);
          setLoading(false);
        }
      })
      .catch((e: unknown) => {
        if (!cancelled) {
          setError(errorText(e));
          setLoading(false);
        }
      });
    return () => {
      cancelled = true;
    };
  }, [extensionId, pageId, manager, initialStatus, client]);

  const gateState = status ? deriveRiskGateState(status) : null;

  // Poll server status while a restricted Agent review job is in flight.
  useEffect(() => {
    if (!status || gateState !== "reviewing") return;
    let cancelled = false;
    const timer = setInterval(() => {
      client
        .getStatus(extensionId, pageId, manager)
        .then((next) => {
          if (!cancelled) setStatus(next);
        })
        .catch(() => {
          /* keep polling cleanly until resolved or unmounted */
        });
    }, REVIEW_POLL_MS);
    return () => {
      cancelled = true;
      clearInterval(timer);
    };
  }, [status, gateState, extensionId, pageId, manager, client]);

  // Fetch the sealed bundle payload ONLY when server state is enabled with a matching PASS receipt.
  useEffect(() => {
    if (revoking || !status || gateState !== "enabled") {
      setPayload(null);
      return;
    }
    if (payload && payload.digest === status.digest && payload.revision === status.revision) return;
    let cancelled = false;
    setError(null);
    client
      .loadBundle(extensionId, pageId, { digest: status.digest, manager })
      .then((next) => {
        if (!cancelled) setPayload(next);
      })
      .catch((e: unknown) => {
        if (!cancelled) setError(errorText(e));
      });
    return () => {
      cancelled = true;
    };
  }, [status, gateState, payload, extensionId, pageId, manager, client, revoking]);

  const handleStartReview = useCallback(async () => {
    if (!status) return;
    setBusyAction("review");
    setError(null);
    try {
      const next = await client.startReview(extensionId, pageId, {
        digest: status.digest,
        revision: status.revision,
        manager,
      });
      setStatus((prev) => prev === status ? next : prev);
    } catch (e: unknown) {
      setError(errorText(e));
    } finally {
      setBusyAction(null);
    }
  }, [status, client, extensionId, pageId, manager]);

  const handleAuthorize = useCallback(async () => {
    if (!status || !canOwnerAuthorize(status)) return;
    setBusyAction("authorize");
    setError(null);
    try {
      const next = await client.authorize(extensionId, pageId, {
        digest: status.digest,
        revision: status.revision,
        manager,
      });
      setStatus((prev) => prev === status ? next : prev);
    } catch (e: unknown) {
      setError(errorText(e));
    } finally {
      setBusyAction(null);
    }
  }, [status, client, extensionId, pageId, manager]);

  const handleRevoke = useCallback(async () => {
    if (!status) return;
    setRevoking(true);
    setError(null);
    // Drop payload immediately so the sandbox unmounts right away.
    setPayload(null);
    try {
      const next = await client.revoke(extensionId, pageId, { digest: status.digest, revision: status.revision, manager });
      setStatus((prev) => prev === status ? next : prev);
    } catch (e: unknown) {
      setError(errorText(e));
      // Fail closed locally even if network fails: drop enabled state so sandbox stays torn down.
      setStatus((prev) => prev === status ? { ...status, state: "unreviewed", authorized_at: undefined } : prev);
    } finally {
      setRevoking(false);
    }
  }, [status, client, extensionId, pageId, manager]);

  const switchToFallback = status?.fallback_ui && onSwitchToFallback
    ? () => onSwitchToFallback(status.fallback_ui!)
    : undefined;

  if (loading) {
    return (
      <div className="flex items-center justify-center py-12">
        <Loading label={t("extensions-webbundle.loading_status")} />
      </div>
    );
  }

  if (!status) {
    return (
      <div className="mx-auto max-w-[600px] rounded-card bg-surface px-4 py-4 text-meta text-red shadow-card" role="alert">
        {error || t("extensions-webbundle.runtime_crash")}
      </div>
    );
  }

  if (gateState === "enabled") {
    if (!payload) {
      return (
        <div className="flex flex-col items-center justify-center gap-3 py-12">
          {error ? (
            <p className="text-meta text-red" role="alert">{error}</p>
          ) : (
            <Loading label={t("extensions-webbundle.runtime_loading")} />
          )}
        </div>
      );
    }
    return (
      <ExtensionWebBundleHost
        status={status}
        payload={payload}
        manager={manager}
        revoking={revoking}
        onRevoke={handleRevoke}
        onSwitchToFallback={switchToFallback}
        worker={worker}
      />
    );
  }

  return (
    <ExtensionWebRiskCard
      status={status}
      busyAction={busyAction}
      error={error}
      manager={manager}
      onStartReview={handleStartReview}
      onAuthorize={handleAuthorize}
      onSwitchToFallback={switchToFallback}
      onOpenReviewSession={onOpenReviewSession}
    />
  );
}
