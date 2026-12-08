import { useEffect, useId, useRef, useState } from "react";
import { t } from "../../i18n";
import { ApiError, api, enc, errorText } from "../../lib/api";
import { defaultManager, messageManager, withManager } from "../../lib/manager-choice";
import { onHello, onHubEvent } from "../../lib/store";
import { toast } from "../../ui/atoms";
import { Row, RowFailed, Switch } from "../settings/SettingsParts";

const LEGACY_PATH = "/machines/persona-session-filter";
type FilterSource = "machine" | "default";
interface MachineFilterState { on: boolean; source: FilterSource }
interface LegacyFilterState { on: boolean; configured: boolean }
type FilterState =
  | { scope: "machine"; on: boolean; source: FilterSource }
  | { scope: "hub"; on: boolean; configured: boolean };

function isMissingRoute(e: unknown): boolean {
  return e instanceof ApiError && (e.status === 404 || e.status === 405);
}

export function PersonaSessionFilter({ machineID, manager }: { machineID: string; manager?: string }) {
  const hintID = useId();
  const [value, setValue] = useState<FilterState | null>(null);
  const [pending, setPending] = useState<boolean | null>(null);
  const [error, setError] = useState("");
  const [retry, setRetry] = useState(0);
  const refresh = () => setRetry((attempt) => attempt + 1);
  const machinePath = `/machines/${enc(machineID)}/persona-session-filter`;
  const legacyPath = withManager(LEGACY_PATH, manager);
  const currentTarget = useRef("");
  currentTarget.current = `${machinePath}\0${legacyPath}`;

  useEffect(() => {
    setValue(null);
    setPending(null);
    setError("");
  }, [machinePath, legacyPath]);

  useEffect(() => {
    const offEvent = onHubEvent("persona_session_filter", (msg) => {
      const eventMachine = typeof msg?.machine_id === "string" ? msg.machine_id : "";
      if (eventMachine) {
        if (eventMachine === machineID) refresh();
        return;
      }
      if (messageManager(msg) === (manager || defaultManager())) refresh();
    });
    const offHello = onHello(refresh);
    return () => { offEvent(); offHello(); };
  }, [machineID, manager]);

  useEffect(() => {
    if (pending !== null) return;
    const controller = new AbortController();
    api<MachineFilterState>(machinePath, { signal: controller.signal }).then((state) => {
      if (controller.signal.aborted) return;
      setValue({ scope: "machine", on: state.on, source: state.source });
      setError("");
    }).catch((e) => {
      if (controller.signal.aborted) return;
      if (!isMissingRoute(e)) {
        setValue(null);
        setError(errorText(e));
        return;
      }
      // Older hubs and managers expose only the manager-wide route; fall back and keep its hub-wide explanation.
      api<LegacyFilterState>(legacyPath, { signal: controller.signal }).then((state) => {
        if (controller.signal.aborted) return;
        setValue({ scope: "hub", on: state.on, configured: state.configured });
        setError("");
      }).catch((legacyErr) => {
        if (controller.signal.aborted) return;
        setValue(null);
        // Hubs and managers from before either setting have neither route.
        setError(isMissingRoute(legacyErr) ? "" : errorText(legacyErr));
      });
    });
    return () => controller.abort();
  }, [machinePath, legacyPath, retry, pending]);

  async function change(on: boolean) {
    if (!value) return;
    const target = currentTarget.current;
    const scope = value.scope;
    setPending(on);
    try {
      if (scope === "machine") {
        const next = await api<MachineFilterState>(machinePath, { method: "PUT", json: { on } });
        if (currentTarget.current === target) setValue({ scope: "machine", on: next.on, source: next.source });
      } else {
        const next = await api<LegacyFilterState>(legacyPath, { method: "PUT", json: { on } });
        if (currentTarget.current === target) setValue({ scope: "hub", on: next.on, configured: next.configured });
      }
    } catch (e) {
      toast(t("machines-machinedetail.persona_sessions_save_failed", { error: errorText(e) }), "error");
    } finally {
      if (currentTarget.current === target) setPending(null);
    }
  }

  if (!value && !error) return null;
  const label = t("machines-machinedetail.persona_sessions_only");
  return <div className="my-3 rounded-card bg-surface shadow-card">
    {value ? <Row label={label} wrapHint hint={<span id={hintID}>
      {value.scope === "machine" ? t("machines-machinedetail.persona_sessions_machine_hint") : <>
        {t("machines-machinedetail.persona_sessions_hint")}
        {!value.configured && <> {t("machines-machinedetail.persona_sessions_defaults")}</>}
      </>}
    </span>}>
      <Switch on={pending ?? value.on} disabled={pending !== null}
        label={label} describedBy={hintID} onChange={(on) => void change(on)} />
    </Row> : <RowFailed text={t("machines-machinedetail.persona_sessions_load_failed", { error })}
      retry={t("app.retry")} onRetry={refresh} />}
  </div>;
}
