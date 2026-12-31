import { replaceContextBlocks, stripLeadingContextBlocks } from "../../lib/compatibility";
import { receiptOf } from "../../lib/main-chat-fold";
import { displaySourceTitle, sourceMetadataKind, specificSourceTitle } from "../../lib/message-source";
import { plainMarkdown } from "../../lib/plain-markdown";
import { readPersonaToolCall } from "../../lib/persona-tool-call";
import type { ChatLine } from "../../lib/turns";
import { parseSystemEventSummary } from "./system-event-summary";

// Minimal task-title lookup for historical task_review receipts that carry only a todo_id. Keeps the full
// supervision digest parser (supervision-prompt.ts) off the first screen, in the lazy SupervisionInput / SourceMessage chunks.
const SUPERVISION_HEADER = /^📋 督办：你派出去的任务有 (\d+) 个要你处理$/u; // i18n-ignore
const SUPERVISION_INTRO = "（这是 Persona 的督办消息，不是用户发的。"; // i18n-ignore
const SUPERVISION_MARKER = /^<persona-supervision level="(?:info|triage|user)"\s*\/>$/;
const SUPERVISION_ROUND_MARKER = /^<persona-supervision-round\s*\/>$/;
const SUPERVISION_TITLE_ENTRY = /^\d+\. (?:任务)?「(?<title>.+?)」（(?<id>[\w:-]+)(?:，|）)/u; // i18n-ignore

function findTitleInLines(lines: readonly string[], id?: string): string | undefined {
  for (const line of lines) {
    const groups = SUPERVISION_TITLE_ENTRY.exec(line)?.groups;
    if (groups?.title && (!id || groups.id === id)) return groups.title;
  }
  return undefined;
}

function supervisionTaskTitle(raw: string, id?: string): string | undefined {
  const metadata = sourceMetadataKind(raw);
  if (metadata.found && metadata.kind !== "supervision") return undefined;
  const lines = stripLeadingContextBlocks(raw).trim().split(/\r?\n/u);
  if (!SUPERVISION_HEADER.test(lines[0] ?? "") || !lines[1]?.startsWith(SUPERVISION_INTRO)) return undefined;
  const marker = lines.findIndex((line, i) => i >= 2 && SUPERVISION_MARKER.test(line));
  if (marker < 0) return undefined;
  const body = lines.slice(marker + 1);
  const inline = findTitleInLines(body, id);
  if (inline) return inline;
  const rest = body.filter((line) => !SUPERVISION_ROUND_MARKER.test(line)).join("\n").trim();
  const summary = parseSystemEventSummary(rest);
  return summary?.source === "supervision" ? findTitleInLines(summary.excerpt.split(/\r?\n/u), id) : undefined;
}

type ReviewVerdict = "accepted" | "rework" | "cancelled" | "needs_user" | "parked";
type BackgroundSummary = { kind: "text"; text: string } | { kind: "review"; verdict: ReviewVerdict; title: string };

const SUMMARY_LENGTH = 96;
const graphemes = typeof Intl.Segmenter === "function" ? new Intl.Segmenter(undefined, { granularity: "grapheme" }) : undefined;

function summaryText(raw: unknown): string {
  if (typeof raw !== "string") return "";
  const text = plainMarkdown(replaceContextBlocks(raw, () => " ")).replace(/^(?:🔔|⏰|⚠️)\s*/u, "");
  if (text.length <= SUMMARY_LENGTH) return text;
  const characters: string[] = [];
  for (const character of graphemes?.segment(text) ?? text) {
    characters.push(typeof character === "string" ? character : character.segment);
    if (characters.length > SUMMARY_LENGTH) break;
  }
  if (characters.length <= SUMMARY_LENGTH) return text;
  const prefix = characters.slice(0, SUMMARY_LENGTH - 1).join("");
  const boundary = prefix.lastIndexOf(" ");
  const cutWord = !/\s/u.test(characters[SUMMARY_LENGTH - 1]) && boundary > 0 && prefix.length - boundary <= 12;
  return `${(cutWord ? prefix.slice(0, boundary) : prefix).trimEnd()}…`;
}

function reviewVerdict(value: unknown): value is ReviewVerdict {
  return value === "accepted" || value === "rework" || value === "cancelled" || value === "needs_user" || value === "parked";
}

/** Takes the latest screen-readable outcome at each priority, across the round's segments. The caller localizes
 * verdicts and supplies the running or empty state. Raw prompt prose and context bodies never become previews. */
export function summarizeBackgroundRound(line: ChatLine): BackgroundSummary | undefined {
  if (line.kind !== "supervision" || line.live) return undefined;
  const segments = line.lines.flatMap((child) => child.kind === "segment" ? [child.seg] : []).reverse();
  let reviewed: BackgroundSummary | undefined;
  const sourceTitle = displaySourceTitle(line.source);
  // Receipts for historical task_review calls typically contain an ID only. Resolve it from the round's canonical
  // supervision prompt, without showing the prompt's reasoning or accidentally borrowing a different task's title.
  const reviewTitle = (id: unknown): string | undefined => {
    if (typeof id !== "string" || !id) return undefined;
    for (const segment of segments) {
      const user = segment.user;
      if (user?.injected?.todo_id === id && user.injected.title) return user.injected.title;
      if (user?.injected?.state !== "supervise") continue;
      for (const input of user.rawInput ?? []) {
        const title = input.text && supervisionTaskTitle(input.text, id);
        if (title) return title;
      }
    }
  };
  for (const segment of segments) {
    for (const step of segment.steps.toReversed()) {
      if (step.kind !== "tool" || step.result?.is_error) continue;
      const { bareName: name, input: args } = readPersonaToolCall(step.use);
      if (name === "supervision_finish") {
        const receipt = receiptOf(step.result ?? step.use);
        const text = summaryText(receipt?.summary) || summaryText(args?.summary);
        if (text) return { kind: "text", text };
      }
      if (name === "interaction_answer") {
        const receipt = receiptOf(step.result);
        const text = summaryText(receipt?.summary)
          || (args?.finish_silent === true ? summaryText(args?.finish_summary) || summaryText(args?.reason) : "");
        if (text) return { kind: "text", text };
      }
      if (name === "task_review" && step.result && !reviewed) {
        const verdict = args?.verdict;
        if (!reviewVerdict(verdict)) continue;
        const receipt = receiptOf(step.result);
        const title = summaryText(specificSourceTitle(receipt?.task_title) ?? specificSourceTitle(receipt?.title)
          ?? reviewTitle(args?.todo_id) ?? specificSourceTitle(args?.task_title) ?? specificSourceTitle(args?.title));
        if (title) reviewed = { kind: "review", verdict, title };
      }
    }
  }
  if (reviewed) return reviewed;

  for (const segment of segments) {
    const injected = segment.user?.injected;
    if (!injected || injected.state === "supervise") continue;
    for (const candidate of [injected.line, injected.title]) {
      const text = summaryText(candidate);
      // A scheduled label often only repeats the badge. Let its actual answer have the line when there is one.
      if (specificSourceTitle(text) && text !== sourceTitle) return { kind: "text", text };
    }
  }
  for (const segment of segments) {
    const text = summaryText(segment.answer?.text);
    if (text) return { kind: "text", text };
  }
  const text = summaryText(sourceTitle);
  if (text) return { kind: "text", text };
}

/** Extracts a specific task title from a supervision round when no completed summary text is available. */
export function supervisionRoundTaskTitle(line: ChatLine): string | undefined {
  if (line.kind !== "supervision") return undefined;
  const segments = line.lines.flatMap((child) => (child.kind === "segment" ? [child.seg] : [])).reverse();
  for (const segment of segments) {
    const user = segment.user;
    const injectedTitle = summaryText(specificSourceTitle(user?.injected?.title));
    if (injectedTitle) return injectedTitle;
    const candidates = [
      user?.injected?.detail,
      ...(user?.rawInput ?? []).map((input) => input.text),
      user?.text,
    ];
    for (const candidate of candidates) {
      if (!candidate) continue;
      const taskTitle = summaryText(specificSourceTitle(supervisionTaskTitle(candidate)));
      if (taskTitle) return taskTitle;
    }
  }
  const sourceTitle = summaryText(specificSourceTitle(displaySourceTitle(line.source)));
  return sourceTitle || undefined;
}

function isBlockingSupervisionTool(name: string | undefined): boolean {
  return name === "task_review"
    || name === "ask_user"
    || name === "ask_escalate"
    || name === "urgent_call"
    || name === "notify_user"
    || name === "persona_call"
    || name === "persona_tool_call";
}

/** Whether a completed supervision round is a routine non-blocking check eligible for quiet consecutive folding. */
export function isRoutineSupervisionRound(line: ChatLine): line is Extract<ChatLine, { kind: "supervision" }> {
  if (line.kind !== "supervision" || line.live) return false;
  if (line.foldCategory !== undefined && line.foldCategory !== "supervision") return false;
  if (line.source?.kind !== undefined && line.source.kind !== "supervision") return false;
  for (const child of line.lines) {
    if (child.kind === "apiError") return false;
    if (child.kind === "notice") {
      if (!child.item.wake || child.item.supervision_user || child.item.supervisionUser || child.item.ownerAlertAttempt || child.item.model_refusal) return false;
      continue;
    }
    if (child.kind !== "segment") continue;
    const { seg } = child;
    if (seg.cut || seg.emptyResponse || seg.answer?.is_error || seg.answer?.model_refusal) return false;
    if (seg.answer?.supervision_user || seg.answer?.supervisionUser || seg.answer?.ownerAlertAttempt) return false;
    if (seg.user?.rawInput?.some((it) => Boolean(it.supervision_user || it.supervisionUser || it.ownerAlertAttempt))) return false;
    for (const step of seg.steps) {
      if (step.kind !== "tool") continue;
      if (!step.result || step.result.is_error || step.use.ownerAlertAttempt || step.use.supervision_user || step.use.supervisionUser) return false;
      const { bareName, input } = readPersonaToolCall(step.use);
      if (isBlockingSupervisionTool(bareName)) return false;
      if (bareName === "supervision_finish") {
        const rec = receiptOf(step.result);
        if (rec?.visibility === "user" || input?.visibility === "user") return false;
      }
    }
  }
  const summary = summarizeBackgroundRound(line);
  if (summary?.kind === "review") return false;
  return true;
}
