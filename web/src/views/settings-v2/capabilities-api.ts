// Typed API client and pure helpers for Settings v2 Capabilities › Skills & Tools (#28440).
// Covers capability usage analytics, tri-state pinning, tool-visibility toggles, external MCP maintenance,
// and per-CLI capability inventory. Lives inside the lazy Settings v2 chunk so FIRST_SCREEN_BUDGET is untouched.
import { ApiError, api } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";

export type CapabilityUsageKind = "tool" | "mcp_server" | "skill" | "cli_tool";
export type CapabilityPinMode = "default" | "pinned" | "folded";
export type CapabilityVisibility = "allowed" | "disabled";
export type CapabilityLoadingState = "eager" | "folded" | "excluded";
export type CapabilityRecommendation = "pin" | "fold" | "none";
export type CapabilityWindow = "7d" | "30d";
export type CapabilityScene = "all" | "main" | "ordinary" | "space" | "leader";

export const CAPABILITY_WINDOWS: readonly CapabilityWindow[] = ["7d", "30d"];
export const CAPABILITY_SCENES: readonly CapabilityScene[] = ["all", "main", "ordinary", "space", "leader"];

export interface CapabilityUsageCounts {
  calls_total: number;
  calls_direct: number;
  calls_folded: number;
  calls_error: number;
  fold_rate: number;
  error_rate: number;
  avg_duration_ms: number;
  last_used_at?: string;
}

export interface CapabilityUsageEntry extends CapabilityUsageCounts {
  name: string;
  kind: CapabilityUsageKind;
  source: string;
  schema_bytes: number;
  effective_state: CapabilityLoadingState;
  default_state: CapabilityLoadingState;
  pin_override: CapabilityPinMode;
  sensitive_locked: boolean;
  recommendation: CapabilityRecommendation;
  description?: string;
  visibility?: CapabilityVisibility;
  visibility_disabled?: boolean; // Older hubs send only this key.
}

export interface CapabilityUsage {
  window: CapabilityWindow | string;
  start_day: string;
  end_day: string;
  scene: CapabilityScene | string;
  loading_scene: string;
  eager_context_bytes: number;
  recommended_budget_bytes: number;
  totals: CapabilityUsageCounts;
  items: CapabilityUsageEntry[];
}

export interface CapabilityPin {
  kind: CapabilityUsageKind;
  name: string;
  scene?: string;
  mode: CapabilityPinMode;
}

export interface CapabilityPinUpdate {
  kind?: CapabilityUsageKind;
  name?: string;
  scene?: string;
  mode?: CapabilityPinMode;
  updates?: CapabilityPin[];
  reset_all?: boolean;
}

export interface CapabilityPinning {
  overrides: CapabilityPin[];
}

export type ToolVisibilityRole = "main" | "leader" | "background" | "ordinary";

export interface ToolVisibilityRule {
  allowlist?: string[];
  denylist?: string[];
  expires_at?: string;
}

export interface ToolVisibilityPolicies {
  roles?: Partial<Record<ToolVisibilityRole, ToolVisibilityRule>>;
  sessions?: Array<Record<string, unknown>>;
}

interface ToolVisibilityEnvelope {
  tool_visibility: ToolVisibilityPolicies | null;
}

export type MCPServerSource = "custom" | "extension";
export type MCPTransport = "stdio" | "http";
/** Closed string enum required by PUT /api/v1/assistant/capabilities/mcp-servers. Never send booleans. */
export type MCPServerEnablement = "enabled" | "disabled";

export interface ManagedMCPServer {
  name: string;
  source: MCPServerSource;
  extension_id?: string;
  transport: MCPTransport;
  command?: string;
  url_host?: string;
  enabled: boolean;
  pin_mode: CapabilityPinMode;
  pin_override?: CapabilityPinMode;
  env_keys: string[];
  has_secrets: boolean;
}

export interface ManagedMCPServers {
  mcp_servers: ManagedMCPServer[];
  extensions_available: boolean;
}

export interface MCPServerUpdate {
  name: string;
  source: MCPServerSource;
  extension_id?: string;
  transport?: MCPTransport;
  command?: string;
  args?: string[];
  url?: string;
  env?: Record<string, string | null>;
  enabled?: MCPServerEnablement;
  pin_mode?: CapabilityPinMode;
  delete?: boolean;
}

export type PinnedSkillStatus = "included" | "truncated" | "over_budget" | "unavailable";

export interface PinnedSkillSummary {
  name: string;
  bytes: number;
  status: PinnedSkillStatus;
}

export interface PinnedSkillSummaries {
  bytes: number;
  limit_bytes: number;
  item_limit_bytes: number;
  items: PinnedSkillSummary[];
}

export type CLICapabilitiesStatus =
  | "ready"
  | "partial"
  | "no_config"
  | "offline"
  | "unavailable"
  | "unsupported";

export type CLIConfigStatus = "read" | "missing" | "invalid" | "unreadable";

export interface CLIConfigFile {
  path: string;
  status: CLIConfigStatus;
}

export type CLIToolCategory = "execution" | "files" | "search" | "web" | "coordination";

export interface CLIBuiltinTool {
  name: string;
  category: CLIToolCategory;
  description?: string;
}

export interface LocalMCPServer {
  name: string;
  transport: MCPTransport;
  command?: string;
  url_host?: string;
  source_path: string;
  env_keys: string[];
  enabled: boolean;
}

export interface CLICapabilities {
  launcher: string;
  engine?: string;
  status: CLICapabilitiesStatus;
  status_text?: string;
  tools: CLIBuiltinTool[];
  mcp_servers: LocalMCPServer[];
  config_files: CLIConfigFile[];
  pinned_skill_summaries?: PinnedSkillSummaries;
}

function scopedHeaders(manager: string, extra?: HeadersInit): Record<string, string> {
  return {
    ...Object.fromEntries(new Headers(extra)),
    [MANAGER_HEADER]: manager,
  };
}

export function isUnsupportedCapabilityError(err: unknown): boolean {
  return err instanceof ApiError && (err.status === 404 || err.status === 501);
}

export function isSensitiveLockedError(err: unknown): boolean {
  if (!(err instanceof ApiError)) return false;
  return err.status === 422 && (err.body?.code === "sensitive_tool_locked" || true);
}

export async function getCapabilityUsage(
  manager: string,
  params: { window: CapabilityWindow; scene: CapabilityScene },
  signal?: AbortSignal,
): Promise<CapabilityUsage> {
  const q = new URLSearchParams({ window: params.window, scene: params.scene });
  const res = await api<CapabilityUsage>(`/assistant/capabilities/usage?${q.toString()}`, {
    signal,
    headers: scopedHeaders(manager),
  });
  return {
    ...res,
    items: Array.isArray(res?.items) ? res.items.map((entry) => ({
      ...entry,
      visibility: "visibility" in entry
        ? (entry.visibility === "allowed" || entry.visibility === "disabled" ? entry.visibility : undefined)
        : entry.visibility_disabled === undefined ? undefined : entry.visibility_disabled ? "disabled" : "allowed",
    })) : [],
  };
}

export async function getCapabilityPinning(
  manager: string,
  signal?: AbortSignal,
): Promise<CapabilityPinning> {
  const res = await api<CapabilityPinning>("/assistant/capabilities/pinning", {
    signal,
    headers: scopedHeaders(manager),
  });
  return {
    overrides: Array.isArray(res?.overrides) ? res.overrides : [],
  };
}

export async function putCapabilityPinning(
  manager: string,
  update: CapabilityPinUpdate,
  signal?: AbortSignal,
): Promise<CapabilityPinning> {
  const res = await api<CapabilityPinning>("/assistant/capabilities/pinning", {
    method: "PUT",
    signal,
    headers: scopedHeaders(manager),
    body: JSON.stringify(update),
  });
  return {
    overrides: Array.isArray(res?.overrides) ? res.overrides : [],
  };
}

export async function getToolVisibility(
  manager: string,
  signal?: AbortSignal,
): Promise<ToolVisibilityPolicies> {
  const res = await api<ToolVisibilityEnvelope>("/assistant/tool-visibility", {
    signal,
    headers: scopedHeaders(manager),
  });
  return res?.tool_visibility ?? {};
}

export async function putToolVisibility(
  manager: string,
  policies: ToolVisibilityPolicies,
  signal?: AbortSignal,
): Promise<ToolVisibilityPolicies> {
  const res = await api<ToolVisibilityEnvelope>("/assistant/tool-visibility", {
    method: "PUT",
    signal,
    headers: scopedHeaders(manager),
    body: JSON.stringify({ tool_visibility: policies }),
  });
  return res?.tool_visibility ?? policies;
}

export async function getManagedMCPServers(
  manager: string,
  signal?: AbortSignal,
): Promise<ManagedMCPServers> {
  const res = await api<ManagedMCPServers>("/assistant/capabilities/mcp-servers", {
    signal,
    headers: scopedHeaders(manager),
  });
  return {
    mcp_servers: Array.isArray(res?.mcp_servers)
      ? res.mcp_servers.map((s) => ({ ...s, env_keys: Array.isArray(s.env_keys) ? s.env_keys : [] }))
      : [],
    extensions_available: Boolean(res?.extensions_available),
  };
}

export async function putManagedMCPServer(
  manager: string,
  update: MCPServerUpdate,
  signal?: AbortSignal,
): Promise<ManagedMCPServers> {
  const res = await api<ManagedMCPServers>("/assistant/capabilities/mcp-servers", {
    method: "PUT",
    signal,
    headers: scopedHeaders(manager),
    body: JSON.stringify(update),
  });
  return {
    mcp_servers: Array.isArray(res?.mcp_servers)
      ? res.mcp_servers.map((s) => ({ ...s, env_keys: Array.isArray(s.env_keys) ? s.env_keys : [] }))
      : [],
    extensions_available: Boolean(res?.extensions_available),
  };
}

export async function getCLICapabilities(
  manager: string,
  params: { machineId: string; launcher: string },
  signal?: AbortSignal,
): Promise<CLICapabilities> {
  const q = new URLSearchParams({ machine_id: params.machineId, launcher: params.launcher });
  const res = await api<CLICapabilities>(`/assistant/cli-capabilities?${q.toString()}`, {
    signal,
    headers: scopedHeaders(manager),
  });
  return {
    ...res,
    tools: Array.isArray(res?.tools) ? res.tools : [],
    mcp_servers: Array.isArray(res?.mcp_servers)
      ? res.mcp_servers.map((s) => ({ ...s, env_keys: Array.isArray(s.env_keys) ? s.env_keys : [] }))
      : [],
    config_files: Array.isArray(res?.config_files) ? res.config_files : [],
    pinned_skill_summaries: res?.pinned_skill_summaries
      ? {
          ...res.pinned_skill_summaries,
          items: Array.isArray(res.pinned_skill_summaries.items) ? res.pinned_skill_summaries.items : [],
        }
      : undefined,
  };
}

/** Map a Capabilities scene selector to the backend ToolVisibility role (matching server tooltelemetry/catalog.go). */
export function sceneToVisibilityRole(scene: CapabilityScene, loadingScene?: string): ToolVisibilityRole {
  const effective = scene === "all" ? (loadingScene || "main") : scene;
  switch (effective) {
    case "space":
    case "ordinary":
      return "ordinary";
    case "leader":
      return "leader";
    case "background":
      return "background";
    default:
      return "main";
  }
}

/** Pure helper: enable or disable one Persona tool for a role while preserving all other roles and session rules. */
export function applyToolVisibilityToggle(
  policies: ToolVisibilityPolicies | null | undefined,
  role: ToolVisibilityRole,
  toolName: string,
  enabled: boolean,
): ToolVisibilityPolicies {
  const existingRoles = policies?.roles ?? {};
  const currentRule = existingRoles[role] ?? {};
  const denylist = new Set(currentRule.denylist ?? []);
  const hasAllowlist = Array.isArray(currentRule.allowlist);
  const allowlist = hasAllowlist ? new Set(currentRule.allowlist) : null;

  if (enabled) {
    denylist.delete(toolName);
    if (allowlist) allowlist.add(toolName);
  } else {
    denylist.add(toolName);
    if (allowlist) allowlist.delete(toolName);
  }

  const nextRule: ToolVisibilityRule = {};
  if (allowlist) nextRule.allowlist = [...allowlist].sort();
  if (denylist.size > 0) nextRule.denylist = [...denylist].sort();
  if (currentRule.expires_at) nextRule.expires_at = currentRule.expires_at;

  const nextRoles: Partial<Record<ToolVisibilityRole, ToolVisibilityRule>> = { ...existingRoles };
  if (nextRule.allowlist !== undefined || (nextRule.denylist && nextRule.denylist.length > 0) || nextRule.expires_at) {
    nextRoles[role] = nextRule;
  } else {
    delete nextRoles[role];
  }

  const next: ToolVisibilityPolicies = {};
  if (Object.keys(nextRoles).length > 0) next.roles = nextRoles;
  if (policies?.sessions && policies.sessions.length > 0) next.sessions = policies.sessions;
  return next;
}

/** Build a pin update payload that cleanly clears inherited wildcard overrides when restoring Default in a specific scene. */
export function buildPinUpdatePayload(
  kind: CapabilityUsageKind,
  name: string,
  scene: CapabilityScene,
  mode: CapabilityPinMode,
  overrides: readonly CapabilityPin[],
): CapabilityPinUpdate {
  if (mode !== "default") {
    return scene === "all" ? { kind, name, mode } : { kind, name, scene, mode };
  }
  if (scene === "all") {
    const matching = overrides.filter((o) => o.kind === kind && o.name === name);
    if (matching.length > 1) {
      return {
        updates: matching.map((o) => ({ kind, name, scene: o.scene || "*", mode: "default" })),
      };
    }
    if (matching.length === 1) {
      return { kind, name, scene: matching[0].scene || "*", mode: "default" };
    }
    return { kind, name, mode: "default" };
  }
  const hasSceneOverride = overrides.some((o) => o.kind === kind && o.name === name && o.scene === scene);
  const hasWildcardOverride = overrides.some(
    (o) => o.kind === kind && o.name === name && (!o.scene || o.scene === "*"),
  );
  if (hasSceneOverride && hasWildcardOverride) {
    return {
      updates: [
        { kind, name, scene, mode: "default" },
        { kind, name, scene: "*", mode: "default" },
      ],
    };
  }
  if (!hasSceneOverride && hasWildcardOverride) {
    return { kind, name, scene: "*", mode: "default" };
  }
  return { kind, name, scene, mode: "default" };
}

export interface CustomMCPFormInput {
  name: string;
  transport: MCPTransport;
  command: string;
  argsText: string;
  url: string;
  enabled: boolean;
  pinMode: CapabilityPinMode;
  /** New or replacement environment variable values (blank values are skipped on edit so saved secrets remain intact). */
  envEntries: Array<{ key: string; value: string }>;
  /** Existing env keys explicitly marked for deletion (sent as `null`). */
  removedEnvKeys: readonly string[];
}

const ENV_KEY_PATTERN = /^[A-Za-z_][A-Za-z0-9_]*$/;

export function isValidMCPEnvKey(key: string): boolean {
  return key.length > 0 && key.length <= 255 && ENV_KEY_PATTERN.test(key);
}

export function isValidMCPServerName(name: string): boolean {
  const trimmed = name.trim();
  if (!trimmed || trimmed.length > 128) return false;
  if (trimmed === "." || trimmed === ".." || trimmed.includes("__")) return false;
  if (trimmed === "persona" || trimmed === "persona-desktop") return false;
  return /^[A-Za-z0-9][A-Za-z0-9._-]*$/.test(trimmed);
}

export function parseMCPArgs(raw: string): string[] {
  return raw
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter((line) => line.length > 0);
}

/**
 * Construct a wire-safe MCPServerUpdate for creating or editing a custom MCP server.
 * - Uses closed enum strings `"enabled" | "disabled"` (never boolean).
 * - Sends `null` for explicitly deleted env keys; omits unchanged secrets so they are never echoed or overwritten.
 * - Clears opposing transport fields when switching between stdio and http.
 */
export function buildCustomMCPServerUpdate(
  input: CustomMCPFormInput,
  existing?: ManagedMCPServer | null,
): MCPServerUpdate {
  const isEdit = Boolean(existing);
  const transportChanged = Boolean(existing && existing.transport !== input.transport);
  const update: MCPServerUpdate = {
    name: (existing ? existing.name : input.name).trim(),
    source: "custom",
    transport: input.transport,
    pin_mode: input.pinMode,
  };

  if (!isEdit || existing!.enabled !== input.enabled) {
    update.enabled = input.enabled ? "enabled" : "disabled";
  }

  if (input.transport === "stdio") {
    const cmd = input.command.trim();
    if (cmd) update.command = cmd;
    const args = parseMCPArgs(input.argsText);
    if (args.length > 0 || transportChanged) {
      update.args = args;
    }
    if (transportChanged) {
      update.url = "";
    }
    const envPatch: Record<string, string | null> = {};
    for (const key of input.removedEnvKeys) {
      const k = key.trim();
      if (k) envPatch[k] = null;
    }
    for (const entry of input.envEntries) {
      const k = entry.key.trim();
      if (!k || !entry.value) continue;
      envPatch[k] = entry.value;
    }
    if (Object.keys(envPatch).length > 0) {
      update.env = envPatch;
    }
  } else {
    const url = input.url.trim();
    if (url) update.url = url;
    if (transportChanged) {
      update.command = "";
      update.args = [];
      if (existing && existing.env_keys.length > 0) {
        const clearedEnv: Record<string, null> = {};
        for (const k of existing.env_keys) clearedEnv[k] = null;
        update.env = clearedEnv;
      }
    }
  }

  return update;
}

export function effectiveMCPPinMode(server: ManagedMCPServer): CapabilityPinMode {
  return server.pin_override || server.pin_mode || "default";
}

export function formatRatePercent(rate: number): string {
  if (!Number.isFinite(rate) || rate <= 0) return "0%";
  const pct = Math.min(100, Math.round(rate * 100));
  return `${pct}%`;
}

export function formatAvgDuration(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) return "—";
  if (ms < 1000) return `${Math.round(ms)} ms`;
  return `${(ms / 1000).toFixed(1)} s`;
}
