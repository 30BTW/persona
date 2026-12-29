import { OAuthStep } from "../OAuthStep";
import { useCallback, useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../../i18n";
import { credentialOwner, errorText, subscribeCredentialOwner } from "../../../lib/api";
import {
  canSendStep, connectorLogin, connectorLoginStartValues, fieldInput, isPolledStep, stepView,
  type ConnectorPrompt, type HubConnector,
} from "../../../lib/connectors";
import { safeLink } from "../../../lib/extension-auth";
import type { ScopedAssistantClient } from "../../../lib/scoped-assistant-api";
import { Button, copyText, cx, IconButton, Spinner, toast } from "../../../ui/atoms";
import { QRCode, QRLinkStep, QRStep, UnsupportedStep, useStepPolling } from "../LoginSteps";
import { Group } from "../SettingsParts";

export const connectorInputClass = "h-8 w-full rounded-control bg-field px-2.5 text-tree-row text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)] disabled:opacity-60";

/** Guided sign-in for connectors that supply their own steps. */
export function SignInSteps({ c, reload, footer, startLabel, startTone = "accent", bare, autoStart, client }: {
  c: HubConnector;
  client: ScopedAssistantClient;
  reload: () => Promise<void>;
  footer?: string;
  startLabel?: string;
  /** The start button's tone: the default accent, or quiet where signing in is a secondary action. */
  startTone?: "accent" | "quiet";
  /** Draw only the step content so a caller can place it inside its own section. */
  bare?: boolean;
  /** Start signing in once, as soon as this is drawn: the step that follows another the user just finished (#5818). */
  autoStart?: boolean;
}) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const scope = JSON.stringify([c.id, client.key, owner]);
  const [renderedScope, setRenderedScope] = useState(scope);
  const [prompt, setPrompt] = useState<ConnectorPrompt | null>(null);
  const [values, setValues] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const [includeSendAsUser, setIncludeSendAsUser] = useState(false);
  const [pollStopped, setPollStopped] = useState(false);
  const [startingKind, setStartingKind] = useState<"" | "default" | "send_as_user">("");

  const live = useRef(true);
  const scopeEpochRef = useRef(0);
  const flowEpochRef = useRef(0);
  const stepSeqRef = useRef(0);
  const activeScopeRef = useRef(scope);
  const busyRef = useRef(false);
  const currentPromptRef = useRef<ConnectorPrompt | null>(null);
  const startValuesRef = useRef<Record<string, string>>({});
  const reloadRef = useRef(reload);
  const startedScopeRef = useRef<string | null>(null);

  if (renderedScope !== scope) {
    setRenderedScope(scope);
    setPrompt(null);
    setValues({});
    setBusy(false);
    setIncludeSendAsUser(false);
    setPollStopped(false);
    setStartingKind("");
  }

  useLayoutEffect(() => {
    reloadRef.current = reload;
  }, [reload]);

  useLayoutEffect(() => {
    if (activeScopeRef.current !== scope) {
      activeScopeRef.current = scope;
      scopeEpochRef.current += 1;
      flowEpochRef.current += 1;
      stepSeqRef.current += 1;
      busyRef.current = false;
      currentPromptRef.current = null;
      startValuesRef.current = {};
      startedScopeRef.current = null;
    }
  }, [scope]);

  useLayoutEffect(() => {
    live.current = true; // again after StrictMode's extra unmount in development
    return () => {
      live.current = false;
      scopeEpochRef.current += 1;
      flowEpochRef.current += 1;
      stepSeqRef.current += 1;
      busyRef.current = false;
      currentPromptRef.current = null;
      startValuesRef.current = {};
    };
  }, []);

  /** True when signing in is done (or this flow has been superseded/cancelled so polling should stop). */
  const send = useCallback(async (step: string, vals: Record<string, string>, quiet = false): Promise<boolean> => {
    if (!live.current || busyRef.current) return false;
    const scopeEpoch = scopeEpochRef.current;
    const flowEpoch = flowEpochRef.current;
    const seq = ++stepSeqRef.current;
    const targetOwner = owner;
    const targetId = c.id;
    const targetName = c.name;
    const targetClient = client;
    if (!quiet) {
      busyRef.current = true;
      setBusy(true);
    }
    const isCurrent = () =>
      live.current &&
      scopeEpochRef.current === scopeEpoch &&
      flowEpochRef.current === flowEpoch &&
      stepSeqRef.current === seq &&
      credentialOwner() === targetOwner;
    try {
      const p = await connectorLogin(targetId, step, vals, targetClient);
      if (!isCurrent()) return true;
      if (p.done) {
        currentPromptRef.current = null;
        startValuesRef.current = {};
        setPrompt(null);
        setValues({});
        setPollStopped(false);
        toast(t("settings-hubconnector.signed_in", { name: p.account || targetName }), "ok");
        await reloadRef.current();
        return true;
      }
      const prev = currentPromptRef.current;
      const samePolledError = Boolean(
        quiet &&
        p.error &&
        prev &&
        p.step === prev.step &&
        p.user_code === prev.user_code &&
        p.url === prev.url,
      );
      if (p.step !== prev?.step) setValues({}); // a new step: its fields start empty
      currentPromptRef.current = p;
      setPrompt(p);
      if (samePolledError) {
        setPollStopped(true);
        await reloadRef.current();
        return true;
      }
      setPollStopped(false);
      if (!quiet) await reloadRef.current(); // the status above follows (credentials saved: api_id shown)
    } catch (e) {
      if (isCurrent()) toast(errorText(e), "error");
    } finally {
      if (!quiet && live.current && scopeEpochRef.current === scopeEpoch && flowEpochRef.current === flowEpoch && stepSeqRef.current === seq) {
        busyRef.current = false;
        setBusy(false);
        setStartingKind("");
      }
    }
    return false;
  }, [c.id, c.name, client, owner]);

  useEffect(() => {
    if (!autoStart || startedScopeRef.current === scope) return;
    startedScopeRef.current = scope;
    startValuesRef.current = {};
    void send("", {});
  }, [autoStart, scope, send]);

  // A code on screen (GitHub's device flow) or a QR code to scan (WeChat): ask again every interval the hub gave
  // until the user has entered / scanned it, or a terminal poll error stops the active code.
  useStepPolling(!pollStopped && isPolledStep(prompt) ? prompt : null, (step) => send(step, {}, true), prompt?.kind === "qr" ? 3 : 5);

  const start = (vals: Record<string, string>, kind: "default" | "send_as_user" = "default") => {
    if (!live.current || busyRef.current) return;
    startValuesRef.current = vals;
    setPollStopped(false);
    setStartingKind(kind);
    void send("", vals);
  };
  const cancel = () => {
    flowEpochRef.current += 1;
    stepSeqRef.current += 1;
    busyRef.current = false;
    currentPromptRef.current = null;
    startValuesRef.current = {};
    setBusy(false);
    setStartingKind("");
    setPollStopped(false);
    setPrompt(null);
    setValues({});
  };
  const restart = () => {
    if (!live.current || busyRef.current) return;
    const retryValues = startValuesRef.current;
    cancel();
    start(retryValues, retryValues.extra_scopes ? "send_as_user" : "default");
  };
  const isLarkCLI = c.id === "larkcli";
  const signedIn = c.status === "ok";
  const body = !prompt ? (
    isLarkCLI && signedIn ? (
      <div className="flex flex-col gap-2 px-4 py-3">
        <div className="flex flex-wrap items-center gap-2">
          <Button
            tone={startTone}
            busy={busy && startingKind !== "send_as_user"}
            disabled={busy}
            onClick={() => start({}, "default")}
          >
            {startLabel ?? t("settings-hubconnector.sign_in_to", { name: c.name })}
          </Button>
          <Button
            tone="secondary"
            busy={busy && startingKind === "send_as_user"}
            disabled={busy}
            onClick={() => start(connectorLoginStartValues(c.id, true), "send_as_user")}
          >
            {t("settings-hubconnector.larkcli_send_as_user_button")}
          </Button>
        </div>
        <p className="text-submeta leading-relaxed text-ink-3">{t("settings-hubconnector.larkcli_send_as_user_hint")}</p>
      </div>
    ) : isLarkCLI ? (
      <div className="flex flex-col gap-2.5 px-4 py-3">
        <div>
          <Button
            tone={startTone}
            busy={busy}
            onClick={() => start(connectorLoginStartValues(c.id, includeSendAsUser), includeSendAsUser ? "send_as_user" : "default")}
          >
            {startLabel ?? t("settings-hubconnector.sign_in_to", { name: c.name })}
          </Button>
        </div>
        <label className="flex items-start gap-2 text-tree-row text-ink-2">
          <input
            type="checkbox"
            checked={includeSendAsUser}
            disabled={busy}
            onChange={(e) => setIncludeSendAsUser(e.target.checked)}
            className="mt-0.5 shrink-0 accent-[var(--accent)]"
          />
          <span className="min-w-0 flex-1">
            <span className="block text-ink">{t("settings-hubconnector.larkcli_send_as_user_toggle")}</span>
            <span className="mt-0.5 block text-submeta leading-relaxed text-ink-3">{t("settings-hubconnector.larkcli_send_as_user_hint")}</span>
          </span>
        </label>
      </div>
    ) : (
      <div className="px-4 py-3">
        <Button tone={startTone} busy={busy} onClick={() => start({}, "default")}>{startLabel ?? t("settings-hubconnector.sign_in_to", { name: c.name })}</Button>
      </div>
    )
  ) : (
    <SignInStep
      name={c.name}
      prompt={prompt}
      values={values}
      busy={busy}
      pollStopped={pollStopped}
      onChange={(name, v) => setValues((cur) => ({ ...cur, [name]: v }))}
      onSubmit={() => void send(prompt.step ?? "", values)}
      onRestart={restart}
      onCancel={cancel}
    />
  );
  if (bare) return body;
  return (
    <Group title={t("settings-hubconnector.sign_in")} footer={footer}>
      {body}
    </Group>
  );
}

/** One sign-in step as the hub sent it: its hint and error, then fields, a device code, a QR code, or why it can't be drawn. */
export function SignInStep({ name, prompt, values, busy, pollStopped = false, onChange, onSubmit, onRestart, onCancel }: {
  name: string;
  prompt: ConnectorPrompt;
  values: Record<string, string>;
  busy: boolean;
  pollStopped?: boolean;
  onChange: (field: string, value: string) => void;
  onSubmit: () => void;
  onRestart: () => void;
  onCancel: () => void;
}) {
  const view = stepView(prompt);
  const canSend = canSendStep(prompt, values) && !busy;
  const deviceUrl = safeLink(prompt.url);
  const actionLink = safeLink(prompt.link);
  return (
    <>
      {(prompt.hint || prompt.error) && (
        <div className="flex flex-col gap-1 px-4 py-2.5">
          {prompt.hint && <p className="text-tree-row leading-relaxed text-ink-2">{prompt.hint}</p>}
          {prompt.error && <p role="alert" className="text-label text-red">{prompt.error}</p>}
        </div>
      )}
      {view === "oauth2" ? <OAuthStep prompt={prompt} /> : view === "device_code" ? (
        pollStopped ? (
          <div className="flex flex-wrap items-center gap-2 px-4 py-3">
            {actionLink && (
              <Button tone="secondary" icon="external" onClick={() => window.open(actionLink, "_blank", "noopener,noreferrer")}>
                {prompt.link_text || t("settings-hubconnector.open_platform_permissions")}
              </Button>
            )}
            <Button tone="secondary" icon="retry" disabled={busy} onClick={onRestart}>{t("settings-loginsteps.restart")}</Button>
            <Button tone="quiet" disabled={busy} onClick={onCancel}>{t("common.cancel")}</Button>
          </div>
        ) : (
          <div className="flex flex-col gap-3 px-4 py-3">
            {prompt.qr?.rows.length ? (
              // The link carries the code (Lark's, #5818): scanning it on the phone needs nothing typed; the code and
              // the link stay below for doing it on this computer.
              <div className="flex flex-col items-center gap-2 pb-1">
                <QRCode rows={prompt.qr.rows} label={t("settings-hubconnector.qr_label")} />
                <p className="text-center text-tree-row text-ink-2">{t("settings-hubconnector.scan_to_authorize")}</p>
              </div>
            ) : null}
            <div className="flex items-center gap-3">
              <span className="min-w-0 flex-1 truncate font-mono text-[26px] font-semibold tracking-[0.12em] text-ink select-all">{prompt.user_code}</span>
              <IconButton
                icon="copy"
                label={t("settings-hubconnector.copy_code")}
                onClick={() => void copyText(prompt.user_code ?? "", { done: t("settings-hubconnector.code_copied"), failed: t("settings-hubconnector.copy_failed") })}
              />
            </div>
            <p className="flex items-center gap-2 text-tree-row text-ink-3"><Spinner size={11} />{t("settings-hubconnector.waiting_auth", { name })}</p>
            {deviceUrl && (
              <div>
                <Button tone={prompt.qr?.rows.length ? "secondary" : "accent"} icon="external" onClick={() => window.open(deviceUrl, "_blank", "noopener,noreferrer")}>{t("settings-hubconnector.open_to_enter_code", { name })}</Button>
              </div>
            )}
          </div>
        )
      ) : view === "qr" ? (
        <QRStep rows={prompt.qr!.rows} app={name} label={t("settings-hubconnector.qr_label")} onCancel={onCancel} />
      ) : view === "qr_link" ? (
        <QRLinkStep url={prompt.url!} app={name} onCancel={onCancel} />
      ) : view === "unsupported" ? (
        <UnsupportedStep onRestart={onRestart} onCancel={onCancel} />
      ) : (
        <form
          className="flex flex-col"
          onSubmit={(e) => {
            e.preventDefault();
            if (canSend) onSubmit();
          }}
        >
          {(prompt.fields ?? []).map((f) => {
            const input = fieldInput(f);
            return (
              <label key={f.name} className="flex items-center gap-3 border-b border-line px-4 py-2">
                <span className="w-[96px] shrink-0 truncate text-meta text-ink">{f.label}</span>
                <input
                  value={values[f.name] ?? ""}
                  onChange={(e) => onChange(f.name, e.target.value)}
                  type={input.type}
                  inputMode={input.inputMode}
                  autoComplete={input.autoComplete}
                  placeholder={f.placeholder ?? f.label}
                  spellCheck={false}
                  autoCapitalize="off"
                  disabled={busy}
                  className={cx(connectorInputClass, "font-mono")}
                />
              </label>
            );
          })}
          <div className="flex items-center gap-2 px-4 py-2.5">
            <Button type="submit" tone="accent" disabled={!canSend} busy={busy}>{busy ? t("settings-hubconnector.verifying") : t("settings-hubconnector.next")}</Button>
            <Button tone="quiet" onClick={onCancel} disabled={busy}>{t("common.cancel")}</Button>
          </div>
        </form>
      )}
    </>
  );
}
