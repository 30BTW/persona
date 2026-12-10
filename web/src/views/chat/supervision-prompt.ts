import { t } from "../../i18n";
import { replaceContextBlocks, stripLeadingContextBlocks } from "../../lib/compatibility";
import { safeWebURL } from "../../lib/format";
import { sourceMetadataKind } from "../../lib/message-source";

type SectionKind = "report" | "latest" | "question" | "evidence";
type Section = { kind: SectionKind; text: string };

export interface SupervisionTask {
  title: string;
  id?: string;
  url?: string;
  signal: string;
  estimatedMinutes?: number;
  machine?: string;
  session?: string;
  origin?: { id: string; title?: string; url?: string };
  sections: Section[];
}

const SIGNALS = new Set([
  "all_stopped", "ask", "check", "decision_reply", "estimate_due", "failed", "idle", "inbox",
  "interrupted", "needs_you", "no_progress", "orphaned", "overdue", "park_decided", "parked_due",
  "parked_summary", "pr_conflict", "pr_event", "pr_merged", "report", "review", "review_nudge",
  "stalled", "started", "stuck", "timed_out", "todo_ready", "unjudged",
]);

export function supervisionTriggerLabel(task: SupervisionTask): string {
  if (task.estimatedMinutes !== undefined) return t("chat-supervision.estimate_due_minutes", { minutes: task.estimatedMinutes });
  const signal = SIGNALS.has(task.signal) ? task.signal : "unknown";
  return t(`chat-supervision.signal_${signal}`);
}

// Wire literals from server/internal/prompts/assistant/supervise.md. The frame is shared across
// languages. Individual fields such as the estimate can come from localized templates.
const HEADER = /^📋 督办：你派出去的任务有 (\d+) 个要你处理$/u; // i18n-ignore
const INTRO = "（这是 Persona 的督办消息，不是用户发的。"; // i18n-ignore
const MARKER = /^<persona-supervision level="(?:info|triage|user)"\s*\/>$/;
const ENTRY = /^(?<index>\d+)\. (?:任务)?「(?<title>.+?)」（(?:(?<id>[\w:-]+)，)?signal=(?<signal>[a-z][a-z0-9_]*)(?:\+report)?(?:，链接 (?<url>[^\s，]+?))?(?:，来源对话：(?:「(?<originTitle>.*?)」（(?<namedOrigin>[\w.:-]+)）|(?<origin>[\w.:-]+))(?:，链接 (?<originURL>[^\s，]+?))?)?）：(?<reason>.*)$/u; // i18n-ignore
const AGENT_TAIL = /(?:；在 (?<machine>[^；\n]+?))?(?: session_id=(?<session>[\w.:-]+))?(?:；已返工 \d+ 轮)?$/u; // i18n-ignore
const ESTIMATE = /预估 (\d+) 分钟|\bexpected (\d+) minutes?\b|見積もりは (\d+) 分/u; // i18n-ignore: estimate_due.md
// Omitted sections still mark boundaries for the sections shown in the report.
const SECTIONS: readonly [RegExp, SectionKind?, number?][] = [
  [/^最初的要求（[^）]* 用户原话）：/u], // i18n-ignore
  [/^它说：/u, "report"], // i18n-ignore
  [/^Agent 最后说的：/u, "latest"], // i18n-ignore
  [/^它在问：/u, "question"], // i18n-ignore
  [/^- 卡片 interaction_id=[^\s（]+（.*）：/u, "question", 5], // i18n-ignore
  [/^它给的证据：/u, "evidence"], // i18n-ignore
  [/^它交回的文件（.*）：/u], // i18n-ignore
  [/^它自己填的收尾记录（.*?）：/u, "report"], // i18n-ignore
  [/^(?:验收标准用 todo_get|验收标准：|所属需求：|已满足前置：|待办备注|这件事的由来|范围调整时已去掉的标准|上次结论|收件箱事件|后台督办对话推荐|leader 推荐|当时发给用户的决定|这个任务已经定下的事|启动标签最后几行|还能重试|独立评审|只读漂移检查参考)/u], // i18n-ignore
];

function sectionAt(line: string, index: number) {
  if (!line.startsWith("   ")) return [];
  const content = line.slice(3);
  for (const [pattern, kind, indent = 3] of SECTIONS) {
    const prefix = pattern.exec(content)?.[0];
    if (prefix) return [{ index, kind, indent, first: content.slice(prefix.length).trimStart() }];
  }
  return [];
}

function readSections(lines: string[], markers: ReturnType<typeof sectionAt>): Section[] {
  return markers.flatMap(({ index, kind, indent, first }, position) => {
    if (!kind) return [];
    const pad = " ".repeat(indent);
    const body = [first, ...lines.slice(index + 1, markers[position + 1]?.index).map((line) => line.startsWith(pad) ? line.slice(indent) : line)]
      .join("\n");
    const text = replaceContextBlocks(body, () => "")
      .replace(/^<persona-supervision(?:-round)?(?: [^>\n]+)?\s*\/>$/gm, "").replace(/^\n+/u, "").trimEnd();
    if (!text) return [];
    return [{ kind, text }];
  });
}

function mergedPREvidence(reason: string): string {
  return [...new Set(reason.match(/https?:\/\/[^\s、，（）()<>]+\/pull\/\d+\b/gi))]
    .map((url) => safeWebURL(url))
    .filter(Boolean)
    .map((url) => "- " + url).join("\n");
}

/** An incomplete or unfamiliar frame stays readable as its full original input. */
export function parseSupervisionPrompt(raw: string): SupervisionTask[] | undefined {
  const metadata = sourceMetadataKind(raw);
  if (metadata.found && metadata.kind !== "supervision") return undefined;
  const lines = stripLeadingContextBlocks(raw).trim().split(/\r?\n/u);
  const count = Number(HEADER.exec(lines[0])?.[1]);
  if (!count || !lines[1]?.startsWith(INTRO)) return undefined;

  const entries = lines.flatMap((line, index) => {
    const fields = ENTRY.exec(line)?.groups;
    return fields ? [{ index, fields }] : [];
  });
  if (entries.length !== count || entries.some(({ fields }, i) => Number(fields.index) !== i + 1)
      || !lines.slice(2, entries[0].index).some((line) => MARKER.test(line))) return undefined;

  return entries.map(({ index, fields }, position) => {
    const body = lines.slice(index + 1, entries[position + 1]?.index);
    const markers = body.flatMap(sectionAt);
    const reason = [fields.reason, ...body.slice(0, markers[0]?.index)].join("\n").trimEnd();
    const agent = AGENT_TAIL.exec(reason)?.groups;
    const estimate = fields.signal === "estimate_due" ? ESTIMATE.exec(reason) : undefined;
    const origin = fields.namedOrigin || fields.origin;
    const sections = readSections(body, markers);
    const prs = fields.signal === "pr_merged" && mergedPREvidence(reason);
    if (prs) sections.push({ kind: "evidence", text: prs });
    return {
      title: fields.title,
      id: fields.id,
      url: safeWebURL(fields.url),
      signal: fields.signal,
      estimatedMinutes: estimate ? Number(estimate[1] ?? estimate[2] ?? estimate[3]) : undefined,
      machine: agent?.machine,
      session: agent?.session,
      origin: origin ? { id: origin, title: fields.originTitle, url: safeWebURL(fields.originURL) } : undefined,
      sections,
    };
  });
}
