import { isCommandPrompt } from "./command-prompt";
import { readPersonaToolCall } from "./persona-tool-call";
import type { Interaction, Item } from "./types";

export function blockedDecisionSkip(ix: Interaction): "terminal" | "terminal_chat" | "permission" | "plan" | undefined {
  if (ix.kind === "permission" || ix.kind === "plan") return ix.kind;
  if (ix.kind === "screen") {
    if (isCommandPrompt(ix.dialog)) return "permission";
    return ix.dialog?.options?.some((option) => option.kind === "chat") ? "terminal_chat" : "terminal";
  }
  return undefined;
}

export function isConversationReplyCard(
  ix: Pick<Interaction, "kind" | "tool_name" | "tool_use_id" | "folded_as" | "folded_side" | "questions">,
): boolean {
  return ix.kind === "question" &&
    ix.tool_name === "persona_triage" &&
    !ix.tool_use_id &&
    !ix.folded_as &&
    !ix.folded_side &&
    Boolean(ix.questions?.length) &&
    (ix.questions?.[0]?.options?.length ?? 0) === 0;
}

function normalizeProseSnippet(text: string): string {
  return text.replace(/\*\*|__/g, "").replace(/\s+/g, " ").trim();
}

function conversationReplyExcerpt(question: string | undefined): string {
  if (!question) return "";
  const lines = question.split("\n").map((line) => line.trim()).filter(Boolean);
  if (!lines.length) return "";
  const body = lines.length > 1 && /[:：]$/.test(lines[0]) ? lines[1] : lines[0];
  return normalizeProseSnippet(body.replace(/^(?:[-*+]\s+|\d+[.)]\s+|\d+、)/, "")).slice(0, 40);
}

function conversationReplySource(ix: Interaction, items: readonly Item[]): string | undefined {
  const excerpt = conversationReplyExcerpt(ix.questions?.[0]?.question);
  let fallback: string | undefined;
  for (let i = items.length - 1; i >= Math.max(0, items.length - 400); i--) {
    const item = items[i];
    if (item.kind !== "text" || item.role !== "assistant" || !item.text?.trim()) continue;
    fallback ??= item.id;
    if (excerpt && normalizeProseSnippet(item.text).includes(excerpt)) return item.id;
  }
  return fallback;
}

function firstQuestion(input: unknown): unknown {
  if (typeof input !== "object" || input === null || !("questions" in input) || !Array.isArray(input.questions)) return undefined;
  const first: unknown = input.questions[0];
  return typeof first === "object" && first !== null && "question" in first ? first.question : undefined;
}

/** The message just before the asking tool in the same turn. A task's terminal card uses its latest question call. */
export function decisionSource(ix: Interaction, items: readonly Item[], task: boolean): string | undefined {
  if (!task && ix.kind !== "question") return undefined;
  if (isConversationReplyCard(ix)) return conversationReplySource(ix, items);
  const question = ix.questions?.[0]?.question;
  let call = items.length - 1;
  for (; call >= Math.max(0, items.length - 400); call--) {
    const item = items[call];
    if (item.kind !== "tool_use") continue;
    if (ix.tool_use_id) {
      if (item.tool_use_id === ix.tool_use_id) break;
      continue;
    }
    const { name, bareName, input } = readPersonaToolCall(item);
    const asksUser = bareName === "ask_user" || name?.endsWith("__ask_user");
    if (task ? asksUser || name === "AskUserQuestion" || name === "request_user_input"
      : question && asksUser && firstQuestion(input) === question) break;
  }
  if (call < Math.max(0, items.length - 400)) return undefined;
  for (let i = call - 1; i >= 0; i--) {
    const item = items[i];
    if (item.kind === "text" && item.role === "user" && !item.tool_use_id) return item.id;
    if (item.kind === "text" && item.role === "assistant" && item.text?.trim()) return item.id;
  }
  return undefined;
}
