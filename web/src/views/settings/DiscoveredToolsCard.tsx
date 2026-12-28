// Settings › Models › Computers › Discovered Local Tools: external tools auto-scanned on each computer
// (runtime sockets, non-core CLIs, desktop apps, custom shell/PATH wrappers) stay inactive by default until
// explicitly enabled here. Existing bindings are auto-grandfathered on first upgrade and flagged clearly.
import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { ApiError, credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";
import {
  executionDiscovered, saveExecutionDiscovered,
  type DiscoveredSourceKind, type DiscoveredToolsResponse, type DiscoveredToolView,
} from "../../lib/execution";
import { Loading, Pill, Switch, toast } from "../../ui/atoms";
import { Group, SettingsHint } from "./SettingsParts";

interface CardState {
  owner: string;
  view: DiscoveredToolsResponse | null;
  error: string;
  missing: boolean;
  busyKey: string | null;
}

const emptyState = (owner: string): CardState => ({
  owner,
  view: null,
  error: "",
  missing: false,
  busyKey: null,
});

function sourceKindLabel(kind: DiscoveredSourceKind): string {
  switch (kind) {
    case "runtime_socket":
      return t("execution.discovered_source_runtime");
    case "desktop_app":
      return t("execution.discovered_source_desktop");
    default:
      return t("execution.discovered_source_shell");
  }
}

function isCoreAutoEnabledTool(tool: DiscoveredToolView): boolean {
  const launcher = tool.launcher.trim();
  const agent = (tool.agent ?? "").trim();
  const source = tool.source.trim();
  return (
    launcher === "cursor" &&
    (agent === "" || agent === "cursor") &&
    (source === "" || source === "builtin" || source === "zshrc" || source === "path")
  );
}

export function DiscoveredToolsCard() {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const [state, setState] = useState<CardState>(() => emptyState(owner));
  const active = state.owner === owner ? state : emptyState(owner);

  const mountedRef = useRef(true);
  const prevOwnerRef = useRef(owner);
  const scopeEpochRef = useRef(0);
  const readSeqRef = useRef(0);
  const busyRef = useRef(false);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      busyRef.current = false;
      readSeqRef.current += 1;
    };
  }, []);

  useLayoutEffect(() => {
    if (prevOwnerRef.current !== owner) {
      prevOwnerRef.current = owner;
      scopeEpochRef.current += 1;
      readSeqRef.current += 1;
      busyRef.current = false;
    }
  }, [owner]);

  useEffect(() => {
    const reqOwner = credentialOwner();
    if (reqOwner !== owner) return;
    const reqEpoch = scopeEpochRef.current;
    const reqSeq = ++readSeqRef.current;
    setState(emptyState(reqOwner));
    const isReadCurrent = () =>
      mountedRef.current &&
      prevOwnerRef.current === reqOwner &&
      scopeEpochRef.current === reqEpoch &&
      readSeqRef.current === reqSeq &&
      credentialOwner() === reqOwner;

    executionDiscovered()
      .then((res) => {
        if (!isReadCurrent()) return;
        setState((cur) => ({
          ...(cur.owner === reqOwner ? cur : emptyState(reqOwner)),
          view: {
            version: res.version ?? 1,
            tools: res.tools ?? [],
            machines: res.machines ?? [],
            entries: res.entries ?? [],
          },
          error: "",
          missing: false,
        }));
      })
      .catch((e) => {
        if (!isReadCurrent()) return;
        if (e instanceof ApiError && e.status === 404) {
          setState((cur) => ({
            ...(cur.owner === reqOwner ? cur : emptyState(reqOwner)),
            missing: true,
            error: "",
          }));
        } else {
          setState((cur) => ({
            ...(cur.owner === reqOwner ? cur : emptyState(reqOwner)),
            error: errorText(e),
          }));
        }
      });
  }, [owner]);

  if (active.missing) return null;

  const toggle = async (tool: DiscoveredToolView, next: boolean) => {
    const reqOwner = credentialOwner();
    if (busyRef.current || active.busyKey !== null || reqOwner !== owner || prevOwnerRef.current !== reqOwner) return;
    const reqEpoch = scopeEpochRef.current;
    const rowKey = `${tool.machine}\u0000${tool.source}\u0000${tool.launcher}`;
    busyRef.current = true;
    // Supersede any in-flight read so an older GET cannot overwrite this mutation's authoritative snapshot.
    readSeqRef.current += 1;
    setState((cur) => ({ ...(cur.owner === reqOwner ? cur : emptyState(reqOwner)), busyKey: rowKey }));
    const isScopeCurrent = () =>
      prevOwnerRef.current === reqOwner &&
      scopeEpochRef.current === reqEpoch &&
      credentialOwner() === reqOwner;
    const isLocalCurrent = () => mountedRef.current && isScopeCurrent();
    try {
      const updated = await saveExecutionDiscovered({
        machine: tool.machine,
        source: tool.source,
        launcher: tool.launcher,
        enabled: next,
      });
      if (!isLocalCurrent()) return;
      setState((cur) => ({
        ...(cur.owner === reqOwner ? cur : emptyState(reqOwner)),
        view: {
          version: updated.version ?? 1,
          tools: updated.tools ?? [],
          machines: updated.machines ?? [],
          entries: updated.entries ?? [],
        },
        error: "",
        missing: false,
        busyKey: null,
      }));
      toast(
        next
          ? t("execution.discovered_enabled_toast", { tool: tool.display_name || tool.launcher })
          : t("execution.discovered_disabled_toast", { tool: tool.display_name || tool.launcher }),
        "ok",
      );
    } catch (e) {
      if (isLocalCurrent()) toast(errorText(e), "error");
    } finally {
      if (isScopeCurrent()) busyRef.current = false;
      if (isLocalCurrent()) {
        setState((cur) => (cur.owner === reqOwner && cur.busyKey !== null ? { ...cur, busyKey: null } : cur));
      }
    }
  };

  const { view, error, busyKey } = active;
  const machinesWithTools = (view?.machines ?? [])
    .map((m) => ({ ...m, tools: m.tools.filter((tool) => !isCoreAutoEnabledTool(tool)) }))
    .filter((m) => m.tools.length > 0);

  return (
    <Group title={t("execution.discovered_title")} footer={t("execution.discovered_footer")} anchor="discovered-tools">
      {!view && !error && <Loading />}
      {error && <SettingsHint alert>{error}</SettingsHint>}
      {view && machinesWithTools.length === 0 && <SettingsHint>{t("execution.discovered_empty")}</SettingsHint>}
      {machinesWithTools.map((machine) => (
        <div key={machine.machine} data-discovered-machine={machine.machine} className="divide-y divide-line">
          <div className="flex flex-wrap items-center gap-2 bg-inset/50 px-4 py-2">
            <span className="text-submeta font-medium text-ink-2">{machine.name || machine.machine}</span>
            {machine.name && machine.name !== machine.machine && (
              <span className="font-mono text-submeta text-ink-3">{machine.machine}</span>
            )}
            <span className="flex-1" />
            <Pill tone={machine.online ? "green" : "orange"} size="sm">
              {machine.online ? t("execution.discovered_online") : t("execution.discovered_offline")}
            </Pill>
          </div>
          {machine.tools.map((tool) => {
            const rowKey = `${tool.machine}\u0000${tool.source}\u0000${tool.launcher}`;
            const title = tool.display_name || tool.launcher;
            return (
              <div
                key={rowKey}
                data-discovered-tool={`${tool.machine}:${tool.launcher}`}
                className="flex items-start gap-3 px-4 py-3"
              >
                <div className="flex min-w-0 flex-1 flex-col gap-1">
                  <div className="flex flex-wrap items-center gap-1.5">
                    <span className="text-meta font-medium text-ink">{title}</span>
                    {tool.display_name && tool.display_name !== tool.launcher && (
                      <span className="font-mono text-submeta text-ink-3">{tool.launcher}</span>
                    )}
                    <Pill size="sm">{sourceKindLabel(tool.source_kind)}</Pill>
                    <span className="font-mono text-submeta text-ink-3">{tool.source}</span>
                    {tool.auto_grandfathered && (
                      <Pill tone="orange" size="sm">{t("execution.discovered_grandfathered")}</Pill>
                    )}
                    {tool.hidden && (
                      <Pill tone="orange" size="sm">{t("execution.discovered_hidden")}</Pill>
                    )}
                  </div>
                  {(tool.references?.length ?? 0) > 0 && (
                    <div className="text-submeta text-ink-2">
                      {t("execution.discovered_references", { refs: tool.references!.join(", ") })}
                    </div>
                  )}
                  {tool.auto_grandfathered && (
                    <div className="text-submeta text-ink-3">
                      {t("execution.discovered_grandfathered_hint")}
                    </div>
                  )}
                </div>
                <div className="shrink-0 pt-0.5">
                  <Switch
                    on={tool.enabled}
                    disabled={busyKey !== null || Boolean(tool.hidden)}
                    label={t("execution.discovered_toggle_label", { tool: title, machine: machine.name || machine.machine })}
                    onChange={(next) => void toggle(tool, next)}
                  />
                </div>
              </div>
            );
          })}
        </div>
      ))}
    </Group>
  );
}
