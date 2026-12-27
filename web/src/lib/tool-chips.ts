// How a tool call is named on its chip: the short label of a Claude tool, Persona's verb, and the file or subject it names.
// Only the tool rows of a chat draw these; turns.ts keeps what the transcript needs.
import { t } from "../i18n";
import { canonicalTool } from "./compatibility";
import { canonicalMcpToolName, isPersonaMcpServer, readPersonaToolCall } from "./persona-tool-call";
import { ownEntry, humanizeTool, mcpServer, type PickToolField } from "./turns";
import type { Item } from "./types";

// The first line worth showing for a tool call: the command, the file, the pattern…
export function toolChip(use: Item): string {
  const { name = "", input: inp = {} } = readPersonaToolCall(use);
  const pick = (...keys: string[]) => {
    for (const k of keys) {
      const v = inp[k];
      if (typeof v === "string" && v.trim()) return v.trim();
    }
    return "";
  };
  const tool = name.startsWith("mcp__") && !isPersonaTool(name) ? "" : name;
  const newer = ownEntry(CLAUDE_TOOL_CHIP, tool);
  let v = "";
  if (tool === "Bash" || tool === "exec_command" || tool === "shell" || tool === "PowerShell") v = pick("description", "command", "cmd");
  else if (/^(Read|Edit|Write|MultiEdit|NotebookEdit)$/.test(tool)) v = shortFile(pick("file_path", "notebook_path"));
  else if (tool === "Grep" || tool === "Glob") v = pick("pattern");
  else if (tool === "WebFetch") v = pick("url");
  else if (tool === "WebSearch") v = pick("query");
  else if (tool === "Task" || tool === "Agent") v = pick("description", "prompt");
  else if (tool === "TodoWrite") v = t("lib-turns.update_todos");
  else if (newer) v = newer(inp, pick);
  else v = pickSubject(inp);
  if (!v && Array.isArray(inp.command)) v = (inp.command as unknown[]).join(" ");
  return v.split("\n").map((l) => l.trim()).find(Boolean)?.slice(0, 200) ?? "";
}

/** The fields that say what an unknown tool's call is about, the most telling first (iOS ToolNaming.subjectKeys). */
export const SUBJECT_KEYS = ["description", "title", "subject", "name", "file_path", "filePath", "notebook_path", "path", "url", "uri", "query", "pattern", "command", "prompt"];

const PATH_KEYS = new Set(["file_path", "filePath", "notebook_path", "path"]);

/** An unknown tool's subject: the first of SUBJECT_KEYS it has (a path by its file's name), else its first string by field name. */
export function pickSubject(inp: Record<string, unknown>): string {
  const str = (v: unknown) => (typeof v === "string" ? v.trim() : "");
  for (const k of SUBJECT_KEYS) if (str(inp[k])) return PATH_KEYS.has(k) ? baseFileName(str(inp[k])) : str(inp[k]);
  for (const k of Object.keys(inp).sort()) if (str(inp[k])) return str(inp[k]);
  return "";
}

const baseFileName = (p: string) => p.split(/[/\\]/).filter(Boolean).pop() ?? p;

/** What Claude Code's newer tools are about (iOS ToolPresentation.subject). */
const CLAUDE_TOOL_CHIP: Record<string, (inp: Record<string, unknown>, pick: PickToolField) => string> = {
  TaskCreate: (_, pick) => pick("subject", "description"),
  TaskUpdate: (inp, pick) => pick("subject", "activeForm") || (inp.taskId != null ? `#${String(inp.taskId)}` : ""),
  TaskGet: (inp) => (inp.taskId != null ? `#${String(inp.taskId)}` : ""),
  TaskList: () => "",
  ListAgents: () => "",
  CronList: () => "",
  ExitWorktree: () => "",
  TaskStop: (_, pick) => pick("task_id", "shell_id"),
  KillShell: (_, pick) => pick("shell_id", "task_id"),
  KillBash: (_, pick) => pick("shell_id", "task_id"),
  TaskOutput: (_, pick) => pick("task_id"),
  BashOutput: (_, pick) => pick("bash_id", "task_id"),
  SendMessage: (_, pick) => [pick("to", "recipient"), pick("summary") || pick("message", "content").split("\n")[0]].filter(Boolean).join(" · "),
  Monitor: (inp, pick) => pick("description", "command") || String((inp.ws as Record<string, unknown> | undefined)?.url ?? ""),
  ScheduleWakeup: (_, pick) => pick("reason"),
  CronCreate: (_, pick) => [pick("cron"), pick("prompt").split("\n")[0]].filter(Boolean).join(" · "),
  CronDelete: (_, pick) => pick("id"),
  RemoteTrigger: (_, pick) => [humanizeTool(pick("action")), pick("trigger_id")].filter(Boolean).join(" · "),
  LSP: (inp, pick) =>
    inp.operation === "workspaceSymbol" && pick("query") ? pick("query") : [baseFileName(pick("filePath")), inp.line != null ? String(inp.line) : ""].filter(Boolean).join(":"),
  EnterWorktree: (_, pick) => pick("name") || baseFileName(pick("path")),
  SendUserFile: (inp, pick) => {
    const list = [inp.files, inp.file_paths, inp.paths].find(Array.isArray) as unknown[] | undefined;
    const paths = (list ?? []).map((f) => (typeof f === "string" ? f : String((f as Record<string, unknown>)?.path ?? (f as Record<string, unknown>)?.file_path ?? ""))).filter(Boolean);
    if (pick("file_path", "path")) paths.push(pick("file_path", "path"));
    return paths.length ? paths.map(baseFileName).join(", ") : pick("caption");
  },
  Artifact: (_, pick) => pick("title") || baseFileName(pick("file_path")) || pick("url"),
  PushNotification: (_, pick) => pick("message"),
  ReportFindings: (inp) => {
    const findings = Array.isArray(inp.findings) ? (inp.findings as Record<string, unknown>[]) : [];
    if (findings.length === 1) return String(findings[0]?.short_summary ?? findings[0]?.summary ?? "");
    return findings.length ? t("lib-turns.findings", { count: findings.length }) : "";
  },
  ToolSearch: (_, pick) => (pick("query").startsWith("select:") ? pick("query").slice(7).split(",").join(", ") : pick("query")),
  WaitForMcpServers: (inp, pick) => (Array.isArray(inp.servers) ? (inp.servers as unknown[]).map(String).join(", ") : pick("server")),
  ListMcpResourcesTool: (_, pick) => pick("server"),
  ReadMcpResourceTool: (_, pick) => pick("uri", "server"),
  Skill: (_, pick) => pick("skill", "command"),
};

export function shortFile(p: string) {
  const parts = p.split("/");
  return parts.length > 3 ? `…/${parts.slice(-2).join("/")}` : p;
}

/** Whether a tool is one of Persona's own MCP tools (mcp__persona__agent_read…). */
export function isPersonaTool(rawName?: string): boolean {
  const name = canonicalMcpToolName(rawName);
  const server = mcpServer(name);
  return server !== null && isPersonaMcpServer(server) && name!.length > 5 + server.length + 2;
}

/** Persona's tools with a verb of their own, by their bare name (iOS PersonaToolNames + ToolPresentation.verb). */
const PERSONA_VERB_KEY: Record<string, string> = {
  // Agents on the user's computers (docs/assistant/assistant.md "Current structure", Agents)
  agent_read: "persona_agent_read",
  agent_send: "persona_agent_send",
  send_to_agent: "persona_agent_send",
  agents_list: "persona_agents_list",
  list_agents: "persona_agents_list",
  agent_start: "persona_agent_start",
  task_plan: "persona_agent_start",
  interaction_answer: "persona_interaction_answer",
  ask_persona: "persona_ask_persona",
  // the knowledge base (docs/assistant/knowledge.md)
  kb_get: "persona_kb_search",
  kb_list: "persona_kb_search",
  kb_search: "persona_kb_search",
  search_knowledge: "persona_kb_search",
  kb_update: "persona_kb_update",
  // talking to the user
  ask_user: "persona_ask_user",
  notify_user: "persona_notify_user",
  schedule_followup: "persona_schedule_followup",
  list_followups: "persona_list_followups",
  cancel_followup: "persona_cancel_followup",
  schedule_routine: "persona_schedule_routine",
  delete_routine: "persona_delete_routine",
  inbox_draft: "persona_inbox_draft",
  persona_settings: "persona_settings",
  // live cards (docs/assistant/assistant-views.md)
  view_show: "persona_view_show",
  view_get: "persona_view_get",
  view_update: "persona_view_update",
  // its own conversations (docs/assistant/assistant.md "Managing its own conversations")
  conversations_list: "persona_conversations_list",
  conversation_read: "persona_conversation_read",
  conversation_rename: "persona_conversation_rename",
  conversation_archive: "persona_conversation_archive",
  conversation_unarchive: "persona_conversation_unarchive",
  conversation_new: "persona_conversation_new",
  conversation_send: "persona_conversation_send",
  // a Mac through Cua Driver (docs/extensions/computer-use.md)
  computer_state: "persona_computer_state",
  computer_run: "persona_computer_run",
  browser_run: "persona_browser_run",
  browser_look: "persona_browser_look",
  // the cloud servers computers run on (docs/design/machine-cloud-ops.md)
  cloud_hosts: "persona_cloud_hosts",
  cloud_host_action: "persona_cloud_host_action",
  // commands run on a computer with a password typed on the iPhone (#1137)
  secret_run: "persona_secret_run",
};

/** How one of Persona's own tools reads in a step: a verb ("Read agent chat"), or for the phone and mail families the
 *  family and what it did ("iPhone" + "contacts search"); null for every other tool and the Persona tools without one
 *  (they keep "Persona · agent read"). Display only: the server stays `persona` on the wire. */
export function personaToolVerb(rawName?: string): { verb: string; what?: string } | null {
  const name = canonicalMcpToolName(rawName);
  if (!isPersonaTool(name)) return null;
  const base = name!.slice(name!.lastIndexOf("__") + 2);
  const key = ownEntry(PERSONA_VERB_KEY, canonicalTool(base));
  if (key) return { verb: t(`lib-turns.${key}`) };
  const family = /^(phone|mail)_(.+)$/.exec(base);
  if (family) return { verb: t(family[1] === "phone" ? "lib-turns.persona_phone" : "lib-turns.persona_mail"), what: family[2].replace(/_/g, " ") };
  return null;
}
