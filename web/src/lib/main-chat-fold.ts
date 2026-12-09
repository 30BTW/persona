import { PERSONA_SERVERS } from "./compatibility";
import { parseAPIError } from "./api-errors";
import { injectedOf } from "./injected";
import { hasOwnerRequestContext } from "./message-source";
import type { Item, MessageSource } from "./types";

// Full-caliber background folding in the main conversation (#7711's push grading): which rounds the owner need not see,
// and which must stay visible. Pure functions shared by lib/turns.ts and the inline background grouping, so both read
// one classification (docs/assistant/assistant.md "Background rounds"). `pushGrading` off keeps the older rules exactly.

/** What a folded background round is. */
export type BackgroundFoldCategory = "supervision" | "conversation" | "patrol" | "scheduled_task" | "extension" | "notice";

export interface MainChatFoldSwitches {
  isMain?: boolean;
  /** `AssistantInfo.main_background_folded` is not off (lib/background-fold.ts). */
  foldBackground?: boolean;
  /** The hub's push grading switch (`hello.push_grading` / `push_grading`). */
  pushGrading?: boolean;
}

/** Full-caliber folding runs only in the main conversation with both switches on; anything else keeps the old rules. */
export function foldsMainChatBackground(s: MainChatFoldSwitches): boolean {
  return s.isMain === true && s.foldBackground === true && s.pushGrading === true;
}

// Antigravity's single-underscore names for Persona's MCP servers (mcp_<server>_<tool>, mcp_<server>_<hex>_<tool>).
const AGY_PERSONA_MCP_RE = new RegExp(`^mcp_(${[...PERSONA_SERVERS].join("|")})(?:_[0-9a-fA-F]{8,16})?_([a-z][a-z0-9_]*)$`);

/** A tool's bare name when it is one of Persona's own (mcp__persona__x, Antigravity's mcp_persona_x, or a bare x). */
function personaBareTool(rawName?: string): string | undefined {
  const agy = rawName && AGY_PERSONA_MCP_RE.exec(rawName);
  const name = agy ? `mcp__${agy[1]}__${agy[2]}` : rawName;
  if (!name?.startsWith("mcp__")) return name;
  const rest = name.slice(5), i = rest.lastIndexOf("__");
  return i > 0 && PERSONA_SERVERS.has(rest.slice(0, i).replace(/^plugin_/, "")) ? rest.slice(i + 2) : undefined;
}

/** A receipt as JSON, tolerating a runtime's leading timestamp headers (`{` … `}` taken as written). */
export function receiptOf(result: Item | undefined): Record<string, unknown> | undefined {
  const text = result?.text ?? "", start = text.indexOf("{"), end = text.lastIndexOf("}");
  if (start < 0 || end <= start) return undefined;
  try {
    const value: unknown = JSON.parse(text.slice(start, end + 1));
    return value && typeof value === "object" && !Array.isArray(value) ? value as Record<string, unknown> : undefined;
  } catch { return undefined; }
}

const INTERRUPT_MARKERS = new Set(["已中断", "Interrupted", "中断しました"]); // i18n-ignore: transcript markers
const RETRY_SUFFIX = "（正在重试）"; // i18n-ignore: transcript.APIRetrying

/** A terminal (not retrying) API error, an interruption or a refusal: the round must stay visible. */
function terminalNotice(it: Item): boolean {
  if (it.model_refusal) return true;
  const text = it.kind === "notice" && !it.task && !it.wake ? it.text?.trimEnd() ?? "" : "";
  return !!text && (INTERRUPT_MARKERS.has(text) || !text.endsWith(RETRY_SUFFIX) && parseAPIError(text) !== null);
}

/** A round holding a successful `schedule_run_quiet` (`{"quiet":true}`): the run ended with nothing to report. */
function quietScheduledRun(items: readonly Item[], results?: ReadonlyMap<string, Item>): boolean {
  return items.some((it) => it.kind === "tool_use" && personaBareTool(it.tool_name) === "schedule_run_quiet" && it.tool_use_id
    && !results?.get(it.tool_use_id)?.is_error && receiptOf(results?.get(it.tool_use_id))?.quiet === true);
}

/** An explicit P1 notify_user without the owner's own words: background news either classifier may fold. */
export const backgroundNewsNotice = (use: Item): boolean => use.tool_input?.push_level === "P1" && !use.tool_input?.owner_quote;

/** Any signal the round is the owner's (asked, escalated, really notified, an error): never folded. */
function ownerSignal(items: readonly Item[], results?: ReadonlyMap<string, Item>): boolean {
  for (const it of items) {
    if (it.supervisionUser || it.supervision_user || it.fold?.supervision_user || terminalNotice(it)) return true;
    if (it.kind !== "tool_use") continue;
    const name = personaBareTool(it.tool_name);
    const result = it.tool_use_id ? results?.get(it.tool_use_id) : undefined;
    if (name === "ask_user" || name === "urgent_call") return true;
    if (result?.is_error) continue;
    // An explicit P1 notice without the owner's own words is background news; anything else rings the owner.
    if (name === "notify_user") { if (backgroundNewsNotice(it)) continue; return true; }
    if (name === "supervision_finish") {
      if (it.tool_input?.visibility === "user" || receiptOf(result ?? it)?.visibility === "user") return true;
    } else if (name === "task_review") {
      if (it.tool_input?.verdict === "needs_user") return true;
      if (it.tool_input?.verdict === "accepted" && (it.tool_input?.user_check === true || receiptOf(result ?? it)?.background !== true)) return true;
    } else if (name === "ask_escalate" && receiptOf(result ?? it)?.background !== true) {
      // The internal custody-chain climb reports {"background":true}: nobody above is the owner.
      return true;
    }
  }
  return false;
}

export interface BackgroundRound {
  /** The round's items in arrival order, its opening input first; its display provenance (lib/message-source.ts). */
  items: readonly Item[];
  source?: MessageSource;
  results?: ReadonlyMap<string, Item>;
}

/** The category this round folds under; undefined (fail-visible) keeps it: an unknown source, an owner signal, an
 *  unmarked legacy reminder, or a notice that is not done. */
export function backgroundFoldCategory(round: BackgroundRound): BackgroundFoldCategory | undefined {
  const { items, source, results } = round;
  // Structured provenance outranks folding heuristics: either true flag explicitly keeps the round visible.
  const explicitlyOwnerVisible =
    source?.owner_subscribed === true || source?.owner_quoted === true;
  if (!items.length || explicitlyOwnerVisible || ownerSignal(items, results)) return undefined;
  const input = items.find((it) => it.role === "user" && it.kind === "text"), injected = input ? injectedOf(input) : null;
  if (source?.kind === "supervision" || !source && injected?.state === "supervise") return "supervision";
  // A relay carrying the owner's own quoted request is a directed request, not progress news.
  if (source?.kind === "conversation") return input && hasOwnerRequestContext(input.text ?? "") ? undefined : "conversation";
  // Only a run delivered as "asked" (or one that ended quietly) is safe: unmarked may be the owner's reminder.
  if (source?.kind === "patrol" || source?.kind === "followup") return source.push === "asked" || quietScheduledRun(items, results) ? "patrol" : undefined;
  if (source?.kind === "scheduled_task") return "scheduled_task";
  if (injected?.kind === "extension_event") return injected.state === "info" ? "extension" : undefined;
  if (source?.kind === "notice") return "notice";
  return injected?.kind === "task_notice" && injected.state === "done" ? "notice" : undefined;
}
