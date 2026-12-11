// Data model and helpers for the lazy-loaded unified Integration Detail view (#14847).
import { t } from "../../../i18n";
import { ApiError } from "../../../lib/api";
import {
  forgetChannels, MAX_THREAD_IDLE_HOURS, normalizeThreadMode, supportsThreadRouting, updateChannel,
  type ChannelDetail, type ChannelThreadMode, type ChannelUpdateBody,
} from "../../../lib/channels";
import {
  checkUpdate, CONFIGURATION_VERSION, ConfigurationError,
  type ConfigurationDocument, type ConfigurationSource,
} from "../../../lib/configuration/contract";
import { fieldErrorPath, type ExtensionField, type ExtensionSecret } from "../../../lib/extensions";
import type { DecodedCapabilityKind as IntegrationResourceKind } from "../../../lib/capabilities-catalog";
import { getState, subscribe } from "../../../lib/store";
import type { AssistantInfo } from "../../../lib/types";
import type { ResourceConfiguration } from "./resourceConfiguration";

export type BuiltinIntegrationId = "mail" | "feishu-bot" | "imessage" | "github" | "lark" | "larkcli" | (string & {});

export interface IntegrationResourceIdentity {
  manager: string;
  kind: IntegrationResourceKind;
  id: string;
}

/** Stable resource identity key `(manager, kind, id)` for mounting detail containers across layout changes. */
export function integrationResourceKey(manager: string, kind: IntegrationResourceKind, id: string): string {
  return JSON.stringify([manager, kind, id]);
}

export type IntegrationTarget =
  | {
      kind: "builtin";
      id: BuiltinIntegrationId;
      name?: string;
      description?: string;
      channelId?: string;
      connectorId?: string | null;
      manager?: string;
    }
  | {
      kind: "extension";
      id: string;
      name?: string;
      channelId?: string;
      channelIds?: readonly string[];
      connectorId?: string;
      manager?: string;
    };

export type IntegrationSectionId = "connection" | "channel" | "inbox" | "extension-settings" | "management";

export interface PartitionedExtensionFields {
  connection: ExtensionField[];
  channel: ExtensionField[];
  inbox: ExtensionField[];
  /** Fields without a `section` (legacy extensions) or with an unrecognized future section. */
  general: ExtensionField[];
  advanced: ExtensionField[];
}

/**
 * Splits extension configuration fields into the unified IntegrationDetail sections while preserving
 * manifest order and keeping legacy (unsectioned) or unknown-section fields safely in `general`.
 */
export function partitionExtensionFields(fields: readonly ExtensionField[] | undefined): PartitionedExtensionFields {
  const out: PartitionedExtensionFields = {
    connection: [],
    channel: [],
    inbox: [],
    general: [],
    advanced: [],
  };
  if (!fields?.length) return out;
  for (const field of fields) {
    switch (field.section) {
      case "connection":
        out.connection.push(field);
        break;
      case "channel":
        out.channel.push(field);
        break;
      case "inbox":
        out.inbox.push(field);
        break;
      case "advanced":
        out.advanced.push(field);
        break;
      default:
        out.general.push(field);
        break;
    }
  }
  return out;
}

export interface PartitionedExtensionSecrets {
  connection: ExtensionSecret[];
  channel: ExtensionSecret[];
  inbox: ExtensionSecret[];
  /** Unsectioned optional secrets, plus channel/inbox secrets when the extension has no matching section. */
  general: ExtensionSecret[];
  advanced: ExtensionSecret[];
}

export interface PartitionExtensionSecretsOptions {
  hasChannelSection?: boolean;
  hasInboxSection?: boolean;
}

/**
 * Deterministically partitions top-level (non-list) extension secrets purely from static
 * declarations (`section` and `required`), never from runtime `set` state:
 * - `section === "connection"`, or omitted/empty `section` with `required === true` → `connection`
 * - `section === "advanced"` → `advanced`
 * - `section === "channel"` / `"inbox"` → matching section when present, otherwise safely falls back to `general`
 * - All remaining optional/unsectioned secrets → `general` (spatially stable before and after saving)
 */
export function partitionExtensionSecrets(
  secrets: readonly ExtensionSecret[] | undefined,
  options?: PartitionExtensionSecretsOptions,
): PartitionedExtensionSecrets {
  const out: PartitionedExtensionSecrets = {
    connection: [],
    channel: [],
    inbox: [],
    general: [],
    advanced: [],
  };
  if (!secrets?.length) return out;
  const allowChannel = options?.hasChannelSection ?? true;
  const allowInbox = options?.hasInboxSection ?? true;
  for (const s of secrets) {
    if (s.list) continue;
    switch (s.section) {
      case "connection":
        out.connection.push(s);
        break;
      case "channel":
        (allowChannel ? out.channel : out.general).push(s);
        break;
      case "inbox":
        (allowInbox ? out.inbox : out.general).push(s);
        break;
      case "advanced":
        out.advanced.push(s);
        break;
      default:
        if (s.required === true) out.connection.push(s);
        else out.general.push(s);
        break;
    }
  }
  return out;
}

/** Whether any field (or nested object field) in `fields` currently carries a validation error. */
export function fieldsHaveError(
  fields: readonly ExtensionField[],
  errors: Record<string, string>,
  problems: Record<string, string>,
): boolean {
  const paths = Object.keys({ ...errors, ...problems })
    .filter((key) => errors[key] || problems[key])
    .map(fieldErrorPath);
  return fields.some(({ name }) => paths.some((path) => path === name || path.startsWith(`${name}.`) || path.startsWith(`${name}[`)));
}

/** Returns the server-computed channel revision when present (omitted on older hubs). */
export function channelServerRevision(d?: Pick<ChannelDetail, "revision"> | null): string | undefined {
  return typeof d?.revision === "string" && d.revision.trim() !== "" ? d.revision : undefined;
}

/** Whether a channel save was rejected because settings changed elsewhere (HTTP 409 settings_moved). */
export function isChannelSettingsMoved(error: unknown): boolean {
  return error instanceof ApiError && error.status === 409 && error.code === "settings_moved";
}

/**
 * Builds a ConfigurationDocument for a channel's `thread_mode` and `thread_idle_hours` settings.
 * The editor revision includes the owner's effective routing support. Writes use the channel's server revision.
 */
function channelRoutingDocument(d: ChannelDetail, effective: boolean | undefined): ConfigurationDocument {
  // The server advertises both settings with thread_mode. It omits a zero (default) idle timeout.
  const supported = supportsThreadRouting(d);
  const editable = !d.read_only && d.source !== "market";
  const readOnly = !supported || !editable || effective !== true;
  const disabledReason = !supported || effective === false ? t("settings-integrations.routing_hub_unsupported")
    : effective === undefined ? t("settings-integrations.routing_unconfirmed") : undefined;
  const mode: ChannelThreadMode = normalizeThreadMode(d.thread_mode);
  const idleHours = typeof d.thread_idle_hours === "number" && Number.isFinite(d.thread_idle_hours)
    ? Math.max(0, Math.trunc(d.thread_idle_hours))
    : 0;
  const showIdleHours = mode !== "channel_default";
  const channelRevision = channelServerRevision(d) ?? `legacy:${supported ? "v2" : "ro"}:${mode}:${idleHours}:${editable ? "rw" : "ro"}`;
  const revision = JSON.stringify([channelRevision, effective]);
  return {
    schema_version: CONFIGURATION_VERSION,
    id: `channel-routing-${d.id}`,
    revision,
    title: t("settings-integrations.routing_title"),
    groups: [
      {
        id: "routing",
        title: t("settings-integrations.routing_group"),
        fields: [
          {
            id: "thread_mode",
            kind: "select",
            default: "channel_default",
            title: t("settings-integrations.thread_mode_title"),
            description: t("settings-integrations.thread_mode_description"),
            ...(readOnly && { read_only: true }),
            ...(disabledReason && { disabled_reason: disabledReason }),
            select: {
              presentation: "list",
              options: [
                {
                  value: "channel_default",
                  title: t("settings-integrations.thread_mode_default_title"),
                  description: t("settings-integrations.thread_mode_default_desc"),
                },
                {
                  value: "per_group_and_topic",
                  title: t("settings-integrations.thread_mode_group_topic_title"),
                  description: t("settings-integrations.thread_mode_group_topic_desc"),
                },
                {
                  value: "per_topic",
                  title: t("settings-integrations.thread_mode_topic_title"),
                  description: t("settings-integrations.thread_mode_topic_desc"),
                },
                {
                  value: "per_chat_and_topic",
                  title: t("settings-integrations.thread_mode_chat_topic_title"),
                  description: t("settings-integrations.thread_mode_chat_topic_desc"),
                },
              ],
            },
          },
          ...(showIdleHours ? [{
            id: "thread_idle_hours",
            kind: "number" as const,
            default: 0,
            title: t("settings-integrations.thread_idle_hours_title"),
            description: t("settings-integrations.thread_idle_hours_description"),
            ...(readOnly && { read_only: true }),
            number: {
              integer: true,
              minimum: 0,
              maximum: MAX_THREAD_IDLE_HOURS,
              step: 24,
            },
          }] : []),
        ],
      },
    ],
    values: {
      thread_mode: mode,
      ...(showIdleHours && { thread_idle_hours: idleHours }),
    },
  };
}

export function saveChannelFields(
  resource: ResourceConfiguration<ChannelDetail>, label: string, body: ChannelUpdateBody,
  check?: (remote: ChannelDetail) => void,
  expectedRevision?: string,
) {
  return resource.save({
    label, key: JSON.stringify(body),
    prepare: (remote) => {
      check?.(remote);
      const revision = expectedRevision && expectedRevision.trim() !== ""
        ? expectedRevision
        : channelServerRevision(remote);
      const payload: ChannelUpdateBody = revision ? { ...body, expected_revision: revision } : body;
      return {
        send: () => updateChannel(resource.id, payload, resource.client),
        conflictRemote: (_error, previous) => previous,
        matches: (d) =>
          (body.enabled === undefined || d.enabled === body.enabled) &&
          (!body.target || (d.target?.kind === body.target.kind && d.target.machine_id === body.target.machine_id && d.target.session_id === body.target.session_id)) &&
          Object.entries(body.features ?? {}).every(([id, on]) => d.features?.some((f) => f.id === id && f.on === on)) &&
          (body.thread_mode === undefined || d.thread_mode === body.thread_mode) &&
          (body.thread_idle_hours === undefined || (supportsThreadRouting(d) && (d.thread_idle_hours ?? 0) === body.thread_idle_hours)),
      };
    },
  });
}

/** The routing form edits one field at a time using the channel's partial PUT. */
export function channelRoutingSource(resource: ResourceConfiguration<ChannelDetail>): ConfigurationSource & {
  confirm: (signal?: AbortSignal) => Promise<void>;
} {
  const { client } = resource;
  type RoutingProfile = Pick<AssistantInfo, "manager" | "integrations_v2">;
  let checked: RoutingProfile | undefined;
  let profileChanged: (() => void) | undefined;
  const shownOwnerProfile = () => {
    const { assistant, assistantError } = getState();
    return assistant?.manager === client.managerId && !assistantError ? assistant : undefined;
  };
  const effective = () => (shownOwnerProfile() ?? checked)?.integrations_v2;
  const read = () => {
    const remote = resource.snapshot().remote;
    if (!remote) throw new ConfigurationError("configuration_unavailable");
    return channelRoutingDocument(remote, effective());
  };
  return {
    key: client.key,
    async confirm(signal) {
      if (shownOwnerProfile() || !supportsThreadRouting(resource.snapshot().remote ?? {})) return;
      checked = undefined;
      profileChanged?.();
      const profile = await client.read<RoutingProfile>("/assistant", { signal }).catch(() => undefined);
      if (!signal?.aborted && profile?.manager === client.managerId) {
        checked = profile;
        profileChanged?.();
      }
    },
    subscribe(listener) {
      let previous = effective();
      profileChanged = () => {
        const next = effective();
        if (next === previous) return;
        previous = next;
        listener();
      };
      const stopResource = resource.subscribeRemote(listener);
      const stopProfile = subscribe(profileChanged);
      return () => { stopResource(); stopProfile(); profileChanged = undefined; };
    },
    read: async () => read(),
    update: async (update) => {
      const remoteAtStart = resource.snapshot().remote;
      if (!remoteAtStart) throw new ConfigurationError("configuration_unavailable");
      const doc = channelRoutingDocument(remoteAtStart, effective());
      const refused = checkUpdate(doc, update);
      if (refused) throw refused;
      const expectedRevision = channelServerRevision(remoteAtStart);
      const body: { thread_mode?: ChannelThreadMode; thread_idle_hours?: number } = {};
      if (update.reset?.includes("thread_mode")) {
        body.thread_mode = "channel_default";
      } else if (typeof update.changes?.thread_mode === "string") {
        body.thread_mode = normalizeThreadMode(update.changes.thread_mode);
      }
      if (update.reset?.includes("thread_idle_hours")) {
        body.thread_idle_hours = 0;
      } else if (typeof update.changes?.thread_idle_hours === "number") {
        body.thread_idle_hours = Math.trunc(update.changes.thread_idle_hours);
      }
      try {
        const next = await saveChannelFields(resource, "routing", body, (remote) => {
          const latest = channelRoutingDocument(remote, effective());
          for (const [id, value] of Object.entries(body)) {
            if (latest.values[id] !== doc.values[id] && latest.values[id] !== value) throw new ConfigurationError("configuration_conflict");
          }
          const refused = checkUpdate(latest, { ...update, revision: latest.revision });
          if (refused) throw refused;
        }, expectedRevision);
        if (!next) throw new ConfigurationError("configuration_unavailable");
        forgetChannels();
        return channelRoutingDocument(next, effective());
      } catch (e) {
        if (isChannelSettingsMoved(e)) {
          throw new ConfigurationError("configuration_conflict", e instanceof Error ? e.message : "");
        }
        if (e instanceof ApiError) throw ConfigurationError.fromBody(e.body, e.status);
        throw e;
      }
    },
  };
}
