import { t } from "../../../i18n";
import {
  INTEGRATION_STATES, type IntegrationDetail, type IntegrationKind, type IntegrationSection, type IntegrationSectionKind,
} from "../../../lib/integrations-projection-wire";
import { readProjectedConnectors } from "../../../lib/integrations-projection";
import type { IntegrationDetailModel } from "./detailModel";
import type { IntegrationTarget } from "./model";
import { capabilityLabel, projectedCatalogItem, projectionSourceErrors, projectionStatus } from "./projectedCatalog";

function readable(section: IntegrationSection) {
  return INTEGRATION_STATES.includes(section.availability.state) && section.availability.state !== "module_off" &&
    section.availability.reason !== "read_failed";
}

export function editableSection(section: IntegrationSection): boolean {
  // credentials_read_only is carried on the section for credential fields. Service controls follow edit.
  return readable(section) && section.edit === "settings" && section.availability.state !== "read_only";
}

const configurationSectionKinds: readonly IntegrationSectionKind[] = [
  "connection", "conversation_and_push", "inbox_and_sync", "extension_configuration",
];

export function projectedIntegrationTarget(model: IntegrationDetailModel, requestedChannel?: string): IntegrationTarget | null {
  const { kind, id, manager } = model.ref;
  const name = model.item?.name;
  if (kind === "push_source" || kind === "subscription") return null;
  const channels = model.relatedIds("conversation_and_push", "channel", []);
  const channelId = requestedChannel && channels.includes(requestedChannel) ? requestedChannel : channels[0];
  if (kind === "extension") return { kind, id, manager, name, channelId };
  const connectorId = kind === "service" && (id === "mail" || id === "lark") ? null
    : model.relatedIds("connection", "connector", [])[0] ?? null;
  return { kind: "builtin", id, manager, name, channelId, connectorId };
}

export function projectedDetailModel(detail: IntegrationDetail, refresh: () => void, loading: boolean): IntegrationDetailModel {
  const { item, sections } = detail;
  const matching = (kind: IntegrationSectionKind, resource?: IntegrationKind) =>
    sections.filter((section) => section.kind === kind && (!resource || section.ref.kind === resource) && readable(section));
  const configurationSections = sections.filter(({ kind, ref }) => item.ref.kind === "extension" &&
    ref.kind === item.ref.kind && ref.id === item.ref.id && ref.manager === item.ref.manager && configurationSectionKinds.includes(kind));
  const groups = (include: (section: IntegrationSection) => boolean) =>
    [...new Set(configurationSections.filter(include).flatMap((section) => section.configuration_groups ?? []))];
  return {
    ref: item.ref,
    item: projectedCatalogItem(item),
    moduleOff: item.availability.state === "module_off",
    status: projectionStatus(item.availability, item.ref),
    canShow: (kind, resource) => matching(kind, resource).length > 0,
    canEdit: (kind, resource, id) => matching(kind, resource).some((s) => (!id || s.ref.id === id) && editableSection(s)),
    relatedIds: (kind, resource) => matching(kind, resource).map(({ ref }) => ref.id),
    externalSources: (_, resource) => matching("external_sources", resource).filter(editableSection).map(({ ref }) => ref.id),
    configurationGroups: groups(readable),
    editableConfigurationGroups: groups(editableSection),
    configurationUnavailable: configurationSections.some(({ availability }) => availability.reason === "read_failed"),
    credentialsReadOnly: matching("connection", "service")[0]?.credentials_read_only,
    readConnectors: readProjectedConnectors,
    issue: detailIssue(detail),
    refresh, loading,
  };
}

const sectionLabels: Record<IntegrationSectionKind, string> = {
  connection: "settings-integrations.section_connection",
  conversation_and_push: "settings-integrations.section_channel",
  inbox_and_sync: "settings-integrations.section_inbox",
  external_sources: "settings-integrations.filter_data",
  extension_configuration: "settings-integrations.section_extension_settings",
  information_access: "settings-extensioninfoaccess.title",
  lifecycle: "settings-integrations.section_management",
};

function detailIssue(detail: IntegrationDetail): IntegrationDetailModel["issue"] {
  const sections = detail.sections.filter(({ availability }) => availability.reason === "read_failed");
  const capabilities = detail.item.capability_availability?.filter(({ availability }) => availability.reason === "read_failed") ?? [];
  const labels = new Set([
    ...sections.map(({ kind }) => t(sectionLabels[kind])),
    ...capabilities.map(({ capability }) => t(capabilityLabel[capability])),
    ...projectionSourceErrors(detail.availability),
  ]);
  if (!labels.size && detail.item.availability.reason !== "read_failed") return;
  return {
    title: labels.size ? [...labels].join(" · ") : undefined,
    text: t("settings-integrations.projection_section_error"),
  };
}
