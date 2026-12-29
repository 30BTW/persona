// Client helper for allowlisted Agent CLI one-click installation on a machine (#48933).
// Imported only from lazy chunks (ReadinessCards, ReadinessHelp, ToolchainPanel) so it adds
// zero bytes to the cold first screen bundle.
import { api, ApiError, enc, errorText, pastHub } from "./api";

export type AgentCLIStateKind = "idle" | "installing" | "installed" | "failed";

export interface AgentCLIInstallState {
  cli: string;
  state: AgentCLIStateKind | string;
  step?: string;
  version?: string;
  path?: string;
  error?: string;
  output?: string;
  method?: string;
  started_at?: string;
  finished_at?: string;
}

export interface AgentCLIStatusReport {
  supported: string[];
  clis: AgentCLIInstallState[];
}

export type AgentCLIInstallUnavailable = "old_node" | "old_hub" | "forbidden";

export type InstallableAgentCLIId = "claude" | "codex" | "opencode" | "pi";

export interface AgentCLICatalogItem {
  id: InstallableAgentCLIId;
  name: string;
  manualCommand: string;
  /** Whether installing this CLI can host Persona's main conversation directly (switching away from claude_missing). */
  hostsMainChat: boolean;
  recommended?: boolean;
}

export const AGENT_CLI_CATALOG: readonly AgentCLICatalogItem[] = [
  {
    id: "claude",
    name: "Claude Code",
    manualCommand: "curl -fsSL https://claude.ai/install.sh | bash",
    hostsMainChat: true,
    recommended: true,
  },
  {
    id: "codex",
    name: "Codex",
    manualCommand: "npm install -g @openai/codex",
    hostsMainChat: true,
  },
  {
    id: "opencode",
    name: "OpenCode",
    manualCommand: "curl -fsSL https://opencode.ai/install | bash",
    hostsMainChat: true,
  },
  {
    id: "pi",
    name: "pi",
    manualCommand: "npm install -g @earendil-works/pi-coding-agent",
    hostsMainChat: false,
  },
];

export const INSTALLABLE_AGENT_CLIS = new Set<string>(AGENT_CLI_CATALOG.map((item) => item.id));

const AGENT_CLI_TIMEOUT_MS = 20_000;
const UNKNOWN_METHOD_RE = /\bunknown method(?::\s*|\s+)machine\.agent_cli\./i;

export function isInstallableAgentCLI(cli: string): boolean {
  return INSTALLABLE_AGENT_CLIS.has(cli);
}

export function agentCLICatalogItem(cli: string): AgentCLICatalogItem {
  return AGENT_CLI_CATALOG.find((item) => item.id === cli) ?? AGENT_CLI_CATALOG[0]!;
}

export function agentCLIDisplayName(cli: string): string {
  return AGENT_CLI_CATALOG.find((item) => item.id === cli)?.name ?? cli;
}

export function classifyAgentCLIUnavailable(err: unknown): AgentCLIInstallUnavailable | null {
  if (!(err instanceof ApiError)) return null;
  if (err.status === 403) return "forbidden";
  if (err.status === 404 && !err.isJson) return "old_hub";
  if (err.status === 404 && err.code === "not_found") return "old_hub";
  if (err.code === "node_outdated" || err.status === 409 && UNKNOWN_METHOD_RE.test(err.message)) return "old_node";
  if (UNKNOWN_METHOD_RE.test(err.message)) return "old_node";
  return null;
}

export async function startAgentCLIInstall(
  mid: string,
  cli: string,
  signal?: AbortSignal,
): Promise<AgentCLIInstallState> {
  return api<AgentCLIInstallState>(`/machines/${enc(mid)}/agent-clis/${enc(cli)}/install`, {
    method: "POST",
    signal,
    timeout: pastHub(AGENT_CLI_TIMEOUT_MS),
  });
}

export async function fetchAgentCLIInstallStatus(
  mid: string,
  o: { cli?: string; invalidateIfInstalled?: boolean; signal?: AbortSignal } = {},
): Promise<AgentCLIStatusReport> {
  const params = new URLSearchParams();
  if (o.cli) params.set("cli", o.cli);
  if (o.invalidateIfInstalled) params.set("invalidate_if_installed", "1");
  const query = params.toString();
  return api<AgentCLIStatusReport>(`/machines/${enc(mid)}/agent-clis/install${query ? `?${query}` : ""}`, {
    signal: o.signal,
    timeout: pastHub(AGENT_CLI_TIMEOUT_MS),
    dedupe: false,
  });
}

export function agentCLIErrorText(err: unknown): string {
  return errorText(err);
}

/**
 * After installing a non-Claude CLI that can host Persona's main chat (such as `codex` or `opencode`),
 * refresh the machine's launcher list and point `model-config/purposes/assistant` at `launcher.<cli>`
 * when Main chat is still on the uninstalled built-in default (`""` or `"launcher.claude"`).
 * Best-effort: returns `true` if Main chat was switched, `false` if left unchanged or unsupported.
 */
export async function switchMainChatToInstalledCLI(mid: string, cli: string): Promise<boolean> {
  const item = AGENT_CLI_CATALOG.find((x) => x.id === cli);
  if (!mid || !item || !item.hostsMainChat || cli === "claude") return false;
  const targetProvider = `launcher.${cli}`;
  try {
    await api(`/machines/${enc(mid)}/launchers?purpose=assistant&refresh=1`, {
      timeout: pastHub(AGENT_CLI_TIMEOUT_MS),
      dedupe: false,
    }).catch(() => undefined);
    const body = await api<{
      purpose?: {
        revision?: number;
        override?: { provider?: string };
        effective?: { provider?: string };
        provider_ids?: string[];
      };
    }>("/model-config/purposes/assistant", {
      timeout: pastHub(AGENT_CLI_TIMEOUT_MS),
      dedupe: false,
    });
    const purpose = body.purpose;
    if (!purpose || typeof purpose.revision !== "number") return false;
    const currentProvider = purpose.override?.provider || purpose.effective?.provider || "";
    if (currentProvider === targetProvider) return true;
    if (currentProvider && currentProvider !== "launcher.claude") return false;
    if (Array.isArray(purpose.provider_ids) && purpose.provider_ids.length > 0 && !purpose.provider_ids.includes(targetProvider)) {
      return false;
    }
    await api("/model-config/purposes/assistant", {
      method: "PATCH",
      json: { revision: purpose.revision, provider: targetProvider },
      timeout: pastHub(AGENT_CLI_TIMEOUT_MS),
      dedupe: false,
    });
    return true;
  } catch {
    return false;
  }
}
