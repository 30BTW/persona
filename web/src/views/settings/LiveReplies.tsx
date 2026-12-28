// Settings › Claude Code › Live replies (#1309; docs/integrations/claude-integration.md "Live replies (MessageDisplay)"):
// whether the Claude sessions Persona starts on a computer send their replies as Claude writes them. The web and the
// iPhone and Mac apps draw them (docs/apple/ios.md "An agent's live reply"), so the copy promises those. It
// costs that computer's terminal something (a reply shows a few lines at a time instead of word by word), so it is a
// switch per machine, on by default. GET / PUT /api/v1/machines/{mid}/claude-live-replies {"on"}; the hub keeps
// it and tells the node at once. A change reaches the sessions started after it; a running one keeps what it started
// with until Claude restarts. "Change all online machines" above sends it to each online computer, as the other rows.
import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { applySummary, valueText, type ApplyResult } from "../../lib/agent-settings";
import { api, ApiError, credentialOwner, enc, errorText, isAbort, subscribeCredentialOwner } from "../../lib/api";
import { t } from "../../i18n";
import { Loading, Spinner, toast } from "../../ui/atoms";
import { Group, Row, RowFailed, Switch } from "./SettingsParts";

const path = (mid: string) => `/machines/${enc(mid)}/claude-live-replies`;

/** `others`: the other online computers a change also goes to while "Change all online machines" is on. */
export function LiveReplies({ mid, name, others }: { mid: string; name: (id: string) => string; others: string[] }) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const scope = JSON.stringify([mid, owner]);
  const [renderedScope, setRenderedScope] = useState(scope);
  const [on, setOn] = useState<boolean | null>(null); // null until the hub answered
  const [missing, setMissing] = useState(false); // an older hub without the route: no switch
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [reload, setReload] = useState(0);

  const mountedRef = useRef(true);
  const scopeEpochRef = useRef(0);
  const activeScopeRef = useRef(scope);
  const loadSeqRef = useRef(0);
  const busyRef = useRef(false);
  const getCtrlRef = useRef<AbortController | null>(null);

  if (renderedScope !== scope) {
    setRenderedScope(scope);
    setOn(null);
    setMissing(false);
    setError("");
    setBusy(false);
  }

  useLayoutEffect(() => {
    if (activeScopeRef.current !== scope) {
      activeScopeRef.current = scope;
      scopeEpochRef.current += 1;
      loadSeqRef.current += 1;
      busyRef.current = false;
      getCtrlRef.current?.abort();
      getCtrlRef.current = null;
    }
  }, [scope]);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      scopeEpochRef.current += 1;
      loadSeqRef.current += 1;
      busyRef.current = false;
      getCtrlRef.current?.abort();
      getCtrlRef.current = null;
    };
  }, []);

  useEffect(() => {
    if (!mid) return;
    const epoch = scopeEpochRef.current;
    const seq = ++loadSeqRef.current;
    const targetOwner = owner;
    getCtrlRef.current?.abort();
    const ctrl = new AbortController();
    getCtrlRef.current = ctrl;
    setOn(null);
    setError("");
    setMissing(false);
    const isCurrent = () =>
      mountedRef.current &&
      !ctrl.signal.aborted &&
      scopeEpochRef.current === epoch &&
      loadSeqRef.current === seq &&
      credentialOwner() === targetOwner;
    api<{ on: boolean }>(path(mid), { signal: ctrl.signal })
      .then((r) => {
        if (isCurrent()) setOn(r.on);
      })
      .catch((e) => {
        if (!isCurrent() || isAbort(e)) return;
        if (e instanceof ApiError && e.status === 404) setMissing(true);
        else setError(errorText(e));
      })
      .finally(() => {
        if (getCtrlRef.current === ctrl) getCtrlRef.current = null;
      });
    return () => {
      ctrl.abort();
      if (getCtrlRef.current === ctrl) getCtrlRef.current = null;
    };
  }, [mid, owner, reload]);

  if (missing) return null;

  const title = t("settings-livereplies.label");
  const change = async (next: boolean) => {
    if (!mountedRef.current || busyRef.current || on === null || !mid) return;
    const epoch = scopeEpochRef.current;
    const targetMid = mid;
    const targetOwner = owner;
    const previousOn = on;
    loadSeqRef.current += 1;
    getCtrlRef.current?.abort();
    getCtrlRef.current = null;
    busyRef.current = true;
    setBusy(true);
    setOn(next);
    const isCurrent = () =>
      mountedRef.current &&
      scopeEpochRef.current === epoch &&
      credentialOwner() === targetOwner;
    const results: ApplyResult[] = await Promise.all(
      [targetMid, ...others].map(async (id) => {
        try {
          const r = await api<{ on: boolean }>(path(id), { method: "PUT", json: { on: next } });
          if (id === targetMid && isCurrent()) setOn(r.on);
          return { id, name: name(id) };
        } catch (e) {
          if (id === targetMid && isCurrent()) setOn(previousOn);
          return { id, name: name(id), error: errorText(e) };
        }
      }),
    );
    if (!isCurrent()) return;
    busyRef.current = false;
    setBusy(false);
    const sum = applySummary(results);
    toast(
      sum.ok
        ? t("settings-livereplies.toast_value", { title, value: valueText(next), summary: sum.text })
        : t("settings-livereplies.toast_failed", { title, summary: sum.text }),
      sum.ok ? "ok" : "error",
    );
  };

  return (
    <Group title={t("settings-livereplies.title", { name: name(mid) })} footer={t("settings-livereplies.footer")}>
      {error ? (
        <RowFailed text={t("settings-livereplies.load_failed", { error })} retry={t("settings-livereplies.retry")} onRetry={() => setReload((n) => n + 1)} />
      ) : on === null ? (
        <div className="px-4 py-3">
          <Loading />
        </div>
      ) : (
        <Row label={title} hint={on ? t("settings-livereplies.detail_on") : t("settings-livereplies.detail_off")} wrapHint>
          {busy && <Spinner />}
          <Switch on={on} onChange={(v) => void change(v)} disabled={busy} label={title} />
        </Row>
      )}
    </Group>
  );
}
