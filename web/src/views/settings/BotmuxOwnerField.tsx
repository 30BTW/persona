// Settings › Agents › "BotMux Owner Union ID", under "Show botmux sessions" (lazy: only while that switch is on). Who
// the computers' botmux sends speak for when botmux takes actor "owner"; empty sends the usual way. A union_id found in
// the computers' bots.json is offered as a suggestion that only fills the field: nothing is saved until Save.
import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { api, credentialOwner, subscribeCredentialOwner } from "../../lib/api";
import { saveAgentsDisplay } from "../../lib/agents-display";
import { Button } from "../../ui/atoms";
import { Row, SettingsHint, settingsInputClass } from "./SettingsParts";

/** A Feishu / Lark union_id, as the hub checks it (proto.ParseBotmuxOwnerUnionID). */
const UNION_ID = /^on_[A-Za-z0-9_-]{1,125}$/;

interface Candidate { union_id: string; bots: number; sole: number; machines: number }

interface FieldState {
  owner: string;
  saved: string;
  draft: string;
  candidates: Candidate[];
  saving: boolean;
}

const initialFieldState = (owner: string, saved: string): FieldState => ({
  owner,
  saved,
  draft: saved,
  candidates: [],
  saving: false,
});

export function validBotmuxOwnerUnionID(value: string): boolean {
  const id = value.trim();
  return id === "" || UNION_ID.test(id);
}

export function BotmuxOwnerField({ saved, disabled }: { saved: string; disabled: boolean }) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const [state, setState] = useState<FieldState>(() => initialFieldState(owner, saved));
  const active: FieldState = state.owner !== owner
    ? initialFieldState(owner, saved)
    : state.saved !== saved
      ? { ...state, saved, draft: saved }
      : state;
  if (state.owner !== owner || state.saved !== saved) {
    setState(active);
  }
  const { draft, candidates, saving } = active;

  const mountedRef = useRef(true);
  const prevOwnerRef = useRef(owner);
  const scopeEpochRef = useRef(0);
  const readSeqRef = useRef(0);
  const readCtrlRef = useRef<AbortController | null>(null);
  const savingRef = useRef(false);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      savingRef.current = false;
      readSeqRef.current += 1;
      readCtrlRef.current?.abort();
      readCtrlRef.current = null;
    };
  }, []);

  useLayoutEffect(() => {
    if (prevOwnerRef.current !== owner) {
      prevOwnerRef.current = owner;
      scopeEpochRef.current += 1;
      readSeqRef.current += 1;
      savingRef.current = false;
      readCtrlRef.current?.abort();
      readCtrlRef.current = null;
    }
  }, [owner]);

  useEffect(() => {
    const reqOwner = credentialOwner();
    if (reqOwner !== owner) return;
    const reqEpoch = scopeEpochRef.current;
    const reqSeq = ++readSeqRef.current;
    readCtrlRef.current?.abort();
    const controller = new AbortController();
    readCtrlRef.current = controller;
    api<{ candidates?: Candidate[] }>("/agents/botmux-owner-candidates", { signal: controller.signal }).then((res) => {
      if (readCtrlRef.current === controller) readCtrlRef.current = null;
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        prevOwnerRef.current !== reqOwner ||
        scopeEpochRef.current !== reqEpoch ||
        readSeqRef.current !== reqSeq ||
        credentialOwner() !== reqOwner
      ) {
        return;
      }
      if (Array.isArray(res?.candidates)) {
        const next = res.candidates.filter((c) => typeof c?.union_id === "string" && UNION_ID.test(c.union_id));
        setState((cur) => (cur.owner === reqOwner ? { ...cur, candidates: next } : cur));
      }
    }, () => {
      if (readCtrlRef.current === controller) readCtrlRef.current = null;
      /* an older hub or no computer online: no suggestion */
    });
    return () => {
      controller.abort();
      if (readCtrlRef.current === controller) readCtrlRef.current = null;
    };
  }, [owner]);

  const busy = disabled || saving;
  const id = draft.trim();
  const valid = validBotmuxOwnerUnionID(draft);
  const suggestion = candidates[0]?.union_id !== id ? candidates[0] : undefined;

  const setDraft = (nextDraft: string) => {
    setState((cur) => ({
      ...(cur.owner === owner ? cur : initialFieldState(owner, saved)),
      draft: nextDraft,
    }));
  };

  const save = async (value: string) => {
    const reqOwner = credentialOwner();
    if (disabled || saving || savingRef.current || reqOwner !== owner || prevOwnerRef.current !== reqOwner || !validBotmuxOwnerUnionID(value)) {
      return;
    }
    const reqEpoch = scopeEpochRef.current;
    savingRef.current = true;
    setState((cur) => (cur.owner === reqOwner ? { ...cur, saving: true } : cur));
    const isScopeCurrent = () =>
      prevOwnerRef.current === reqOwner &&
      scopeEpochRef.current === reqEpoch &&
      credentialOwner() === reqOwner;
    try {
      await saveAgentsDisplay({ botmux_owner_union_id: value.trim() });
    } catch {
      // Errors are surfaced through the agents-display store.
    } finally {
      if (isScopeCurrent()) {
        savingRef.current = false;
      }
      if (mountedRef.current && isScopeCurrent()) {
        setState((cur) => (cur.owner === reqOwner && cur.saving ? { ...cur, saving: false } : cur));
      }
    }
  };
  const label = t("settings.botmux_owner");
  return <>
    <Row label={label} hint={t("settings.botmux_owner_hint")} wrapHint stackOnNarrow anchor="botmux-owner-union-id">
      <input value={draft} placeholder="on_…" aria-label={label} aria-invalid={!valid} spellCheck={false} autoComplete="off" disabled={busy}
        data-testid="botmux-owner-input" className={`${settingsInputClass} font-mono sm:w-72`}
        onChange={(e) => setDraft(e.target.value)} onKeyDown={(e) => { if (e.key === "Enter" && valid && id !== saved) void save(draft); }} />
      {suggestion && <Button disabled={busy} title={suggestion.union_id} testId="botmux-owner-fill" onClick={() => setDraft(suggestion.union_id)}>
        {t("settings.botmux_owner_fill")}
      </Button>}
      <Button tone="primary" busy={saving} disabled={busy || !valid || id === saved} testId="botmux-owner-save" onClick={() => void save(draft)}>{t("settings.botmux_owner_save")}</Button>
      {saved !== "" && <Button disabled={busy} testId="botmux-owner-clear" onClick={() => void save("")}>{t("settings.botmux_owner_clear")}</Button>}
    </Row>
    {!valid && <SettingsHint alert>{t("settings.botmux_owner_invalid")}</SettingsHint>}
    {suggestion && <SettingsHint><span data-testid="botmux-owner-suggestion">{t("settings.botmux_owner_found", { id: suggestion.union_id })}</span></SettingsHint>}
    <SettingsHint>{t(saved === "" ? "settings.botmux_owner_unset" : "settings.botmux_owner_set")} {t("settings.botmux_owner_source")}</SettingsHint>
  </>;
}
