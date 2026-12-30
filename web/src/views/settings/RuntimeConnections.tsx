import { formatList, t } from "../../i18n";
import { agentName } from "../../lib/agent-kind";
import { engineName } from "../../lib/engine-names";
import { runtimeLabel } from "../../lib/execution";
import type { RuntimeConnection } from "../../lib/launcher-list";
import { Group } from "./SettingsParts";

function runtimeTitle(source: RuntimeConnection): string {
  const label = runtimeLabel(source.runtime);
  return label !== source.runtime ? label : engineName(source.runtime);
}

export function matchingRuntimeConnections(sources: RuntimeConnection[], search: string): RuntimeConnection[] {
  const query = search.trim().toLowerCase();
  if (!query) return sources;
  return sources.filter((source) => [source.machine_name, source.machine_id, source.runtime, runtimeTitle(source), source.name, source.display_name, source.agent]
    .some((value) => value?.toLowerCase().includes(query)));
}

/** Machine inventory, not a provider configuration. No edits, credential checks, or shell detail reads. */
export function RuntimeConnections({ sources }: { sources: RuntimeConnection[] }) {
  if (!sources.length) return null;
  return (
    <Group title={t("settings.runtime_sources_title")} footer={t("settings.runtime_sources_footer")} anchor="runtime-sources">
      {sources.map((source) => {
        const runtime = runtimeTitle(source);
        const label = source.display_name?.trim() || source.name;
        const agent = source.agent && source.agent !== source.runtime ? agentName(source.agent) : undefined;
        const supported = [
          source.assistant && t("settings.runtime_source_assistant"),
          source.agent_start && t("settings.runtime_source_agent_start"),
          source.single_call && t("settings.runtime_source_single_call"),
        ].filter((item): item is string => Boolean(item));
        return (
          <div key={JSON.stringify([source.machine_id, source.runtime, source.name, source.agent])} data-runtime-connection className="px-4 py-2.5">
            <p className="break-words text-meta font-medium text-ink">
              {t("settings.runtime_source_row", { machine: source.machine_name || source.machine_id, runtime })}
            </p>
            {label !== runtime && label !== source.runtime && <p className="mt-0.5 break-words text-submeta text-ink-2">{label}</p>}
            {agent && agent !== label && agent !== runtime && (
              <p className="mt-0.5 break-words text-submeta text-ink-2">{agent}</p>
            )}
            {supported.length > 0 && <p className="mt-0.5 text-submeta text-ink-2">{t("settings.runtime_source_supports", { uses: formatList(supported) })}</p>}
            {source.single_call === false && <p className="mt-0.5 text-submeta text-ink-3">{t("settings.runtime_source_no_single_call")}</p>}
          </div>
        );
      })}
    </Group>
  );
}
