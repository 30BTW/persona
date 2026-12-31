// What a Desktop card says and allows once an answer to it went wrong, and how Desktop's own state settles the outcome.

/**
 * `again`: the last answer certainly never left, so it can be given once more. The others leave a card only to read:
 * `unsent`: it could not be sent twice; `unconfirmed`: it was sent, and Desktop does not show that it took it;
 * `ambiguous`: Persona cannot tell the answers of this request apart.
 */
export type Undelivered = "again" | "unsent" | "unconfirmed" | "ambiguous";

interface Question {
  question: string;
}
interface Card {
  kind: string;
  plan?: string;
  questions?: Question[];
  summary?: string;
  tool_input?: Record<string, unknown>;
}
interface Reply {
  answers?: Record<string, unknown>;
}

const notices: Record<Undelivered, Record<string, string>> = {
  again: {
    en: "The last answer did not reach Antigravity Desktop. Please choose again.",
    zh: "上次的答复没送到 Antigravity 桌面版，请再选一次。",
    ja: "前回の回答は Antigravity デスクトップに届きませんでした。もう一度選んでください。",
  },
  unsent: {
    en: "The answer could not be sent to Antigravity Desktop. Answer it there, on your computer.",
    zh: "答复没能发到 Antigravity 桌面版。请在电脑上的桌面版里回答。",
    ja: "回答を Antigravity デスクトップに送信できませんでした。コンピューターのデスクトップで回答してください。",
  },
  unconfirmed: {
    en: "Could not confirm whether Antigravity Desktop took the answer. Check in Antigravity Desktop on your computer.",
    zh: "无法确认 Antigravity 桌面版是否收到了答复。请到电脑上的桌面版里查看。",
    ja: "Antigravity デスクトップが回答を受け取ったか確認できませんでした。コンピューターのデスクトップで確認してください。",
  },
  ambiguous: {
    en: "Some of these questions have the same text, so they cannot be answered apart here. Answer them in Antigravity Desktop on your computer.",
    zh: "其中有些问题的文字相同，在这里无法分别回答。请在电脑上的 Antigravity 桌面版里回答。",
    ja: "同じ文面の質問が含まれているため、ここでは別々に回答できません。コンピューターの Antigravity デスクトップで回答してください。",
  },
};

const inLocale = <T>(texts: Record<string, T>, locale = process.env.PERSONA_LANG || Intl.DateTimeFormat().resolvedOptions().locale): T =>
  texts[locale.slice(0, 2).toLowerCase()] ?? texts.en!;

export const undeliveredNotice = (kind: Undelivered, locale?: string): string => inLocale(notices[kind], locale);

const differing: Record<string, (n: number) => string> = {
  en: (n) => `Antigravity Desktop reports ${n} different commands:`,
  zh: (n) => `Antigravity 桌面版报告了 ${n} 条不同的命令：`,
  ja: (n) => `Antigravity デスクトップは ${n} 件の異なるコマンドを報告しています：`,
};

/**
 * The command a permission is about, given everything Desktop `reported` as one. Reports that differ are all shown, under
 * a sentence that says so: which of them runs, and whether one is harmless inside another, is not for Persona to guess.
 * The sentence is a line of its own and no shell comment: read as a shell command it is an unknown one, so no check takes
 * the whole for harmless, however the commands are quoted. A single newline after it leaves room for two on a phone.
 */
export function commandAsked(reported: unknown[], locale?: string): string {
  const texts = reported.map((v) => (typeof v === "string" ? v : v == null ? "" : JSON.stringify(v)).trim());
  const all = [...new Set(texts.filter(Boolean))];
  return all.length > 1 ? `${inLocale(differing, locale)(all.length)}\n${all.join("\n\n")}` : (all[0] ?? "");
}

/** What one more answer that never left makes of a request. */
export const afterUnsent = (before: Undelivered | undefined): Undelivered => (before ? "unsent" : "again");

/** A read-only permission card's text: its summary, and what it acts on where the summary does not name it. */
function subjectOf(card: Card): string {
  const summary = card.summary ?? "";
  const target = [card.tool_input?.target, card.tool_input?.file_path].find((v): v is string => typeof v === "string" && v.trim() !== "");
  return target && !summary.includes(target) ? `${summary}\n${target}`.trim() : summary;
}

/**
 * The card for a request in `state`, saying what happened. A reply is keyed by its question's text, so `restore` gives
 * it the words of the request back, and questions with the same text make a card to read. A read-only permission card
 * leaves its input out: the web app puts the reason and the summary of a card with input behind Details, which cannot
 * be opened on a card to read.
 */
export function cardAfter<C extends Card>(card: C, state: Undelivered | undefined) {
  const same = <R extends Reply>(reply: R): R => reply;
  const texts = card.questions?.map((q) => q.question) ?? [];
  if ((!state || state === "again") && new Set(texts).size < texts.length) state = "ambiguous";
  if (!state) return { card, readOnly: false, restore: same };
  const note = undeliveredNotice(state);
  const readOnly = state !== "again";
  const locked = readOnly ? { terminal_only: true } : {};
  const first = card.questions?.[0];
  if (card.kind === "question" && first) {
    const asked = `${note}\n${first.question}`;
    return {
      card: { ...card, ...locked, questions: [{ ...first, question: asked }, ...card.questions!.slice(1)] },
      readOnly,
      restore: <R extends Reply>(reply: R): R => {
        if (!reply?.answers || !Object.hasOwn(reply.answers, asked)) return reply;
        const { [asked]: answer, ...rest } = reply.answers;
        return { ...reply, answers: { ...rest, [first.question]: answer } };
      },
    };
  }
  if (card.kind === "plan") return { card: { ...card, ...locked, plan: `> ${note}\n\n${card.plan ?? ""}` }, readOnly, restore: same };
  if (!readOnly) return { card: { ...card, reason: note }, readOnly, restore: same };
  const { tool_input: _, ...rest } = card;
  return { card: { ...rest, ...locked, reason: note, summary: subjectOf(card) }, readOnly, restore: same };
}

/**
 * Whether a conversation that says it is running can still be waiting for this answer. Desktop keeps the whole turn
 * running while a step waits for the user, on the trajectory and the conversation alike. A card first seen while the
 * trajectory was at rest is not such a turn: there, running means that Desktop has moved on.
 */
export const heldByTurn = (runState: unknown, trajStatus: unknown, wasNonRunning: boolean): boolean =>
  runState === "RUN_STATE_RUNNING" && trajStatus === "CASCADE_RUN_STATUS_RUNNING" && !wasNonRunning;

/** Whether a failed call certainly never reached Desktop: nothing listened, so not a byte of it was sent. */
export const neverSent = (error: unknown): boolean => (error as { code?: unknown } | undefined)?.code === "ECONNREFUSED";

/**
 * Whether Desktop took an answer, by its own state: a call may fail after Desktop took it, and one that Desktop ignores
 * succeeds. `waiting` reads the step back, true while it still waits for this very request, and throws when it cannot
 * tell. False when the step was last seen waiting, undefined when no read said either way.
 */
export async function answerTaken(waiting: () => Promise<boolean>, opts: { ms: number; everyMs: number; signal: AbortSignal }): Promise<boolean | undefined> {
  const end = performance.now() + opts.ms;
  let seen: false | undefined;
  while (!opts.signal.aborted) {
    try {
      if (!(await waiting())) return true;
      seen = false;
    } catch {
      // Not a word on the step: what an earlier read saw stands.
    }
    if (performance.now() >= end) return seen;
    await new Promise((resolve) => setTimeout(resolve, opts.everyMs));
  }
  return undefined;
}
