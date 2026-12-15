import { createQueueJournal, type Input, type QueueState, type Receipt } from "../../runtime-sdk/lib/queue-journal.js";
import { createHash } from "node:crypto";
import { join } from "node:path";
import { isImageReference, readMediaImage } from "./media.js";
import { cleanUserText, readTranscriptAsync } from "./map.js";
import { atOrAfter, comparableInput } from "./prompt-session.js";
import { sessionFile, type SessionIdentity } from "./session-state.js";
import { explicitInput, type TurnStep } from "./turn-lifecycle.js";

interface Dispatch {
  ordinal: number;
  after: number;
  at: number;
}

interface Echo {
  ordinal: number;
  digest: string;
}

type QueuedInput = Input<Dispatch>;
type State = QueueState<Dispatch, Echo>;

function digest(value: string) {
  return createHash("sha256").update(value).digest("hex");
}

type NativeStep = TurnStep & { client_msg_id?: string; native_step_index?: number; media?: unknown[] };

function echoDigest(index: number | undefined, text: string, createdAt?: string) {
  // A rewind can replace a prompt with identical text at the same ordinal and step.
  return digest(JSON.stringify([index, comparableInput(text), createdAt]));
}

// The hub can append a recovery record after compaction. The saved queue text never has it.
const RECOVERY_RE = /<persona-context\b[^>]*\bkind="compaction-recovery"[^>]*>[\s\S]*?<\/persona-context>/g;

function queuedText(text: unknown) {
  return comparableInput(cleanUserText(text).replace(RECOVERY_RE, ""));
}

function matchesCursor(input: QueuedInput, step: NativeStep): boolean {
  // agy normally omits the client ID. A previous identical prompt, a synthetic echo or a
  // photo placeholder cannot establish delivery. Only use the native export at the captured cursor.
  const d = input.dispatch!;
  if (step.status !== "DONE" || !Number.isSafeInteger(step.step_index) ||
      !(step.step_index! > d.after) || !atOrAfter(Date.parse(step.created_at!), d.at)) return false;
  const text = queuedText(input.text);
  return (!!text || !!input.images.length) && queuedText(step.content) === text &&
    (step.media == null ? !input.images.length : Array.isArray(step.media) && step.media.length === input.images.length);
}

async function fullContent(step: NativeStep, brain: string): Promise<NativeStep> {
  if (!step.truncated_fields?.includes("content")) return step;
  // The compact export truncates a long prompt. Only the same step in the full export can prove its text.
  const full = await readTranscriptAsync(brain, true);
  const match = full.compact ? undefined : full.steps.find(s => s.step_index === step.step_index && s.created_at === step.created_at);
  return match && typeof match.content === "string" && !match.truncated_fields?.includes("content")
    ? { ...step, content: match.content } : step;
}

async function matchesImages(input: QueuedInput, step: NativeStep, brain: string) {
  for (const [i, image] of input.images.entries()) {
    const ref = step.media?.[i];
    if (!isImageReference(ref) || ref.mime_type !== image.mime) return false;
    // readMediaImage validates local paths, size and signature and returns canonical base64.
    const native = await readMediaImage(ref, brain);
    if (!native) return undefined;
    if (native.data !== image.data) return false;
  }
  return true;
}

export function createQueuedInputs(agyDir: string, identity: SessionIdentity) {
  const owner = digest(JSON.stringify([identity.runtime, identity.launcher, identity.prefix]));
  const file = sessionFile(agyDir, `.persona-queue-${owner.slice(0, 16)}.json`);
  const journal = createQueueJournal<Dispatch, Echo>({
    owner,
    read: file.read,
    write: (id, json) => file.write(id, json, true),
    validMarker: d => Number.isSafeInteger(d?.ordinal) && d.ordinal > 0 &&
      Number.isSafeInteger(d.after) && Number.isSafeInteger(d.at) && d.at > 0,
    validEcho: echo => Number.isSafeInteger(echo?.ordinal) && typeof echo.digest === "string",
  });
  const checked = new WeakMap<State, WeakRef<readonly NativeStep[]>>();
  const ordinalIndex = new WeakMap<State, Map<number, Receipt<Echo>>>();

  async function reconcile(rawId: string, steps: readonly NativeStep[], stopped: () => boolean) {
    const state = journal.state(rawId);
    if (!state || checked.get(state)?.deref() === steps) return;
    const byId = new Map<string, QueuedInput>(), byOrdinal = new Map<number, QueuedInput | null>();
    for (const input of state.inputs) {
      if (!input.dispatch) continue;
      if (input.clientMsgId) byId.set(input.clientMsgId, input);
      const { ordinal } = input.dispatch;
      byOrdinal.set(ordinal, byOrdinal.has(ordinal) ? null : input);
    }
    if (!byOrdinal.size) return;
    const confirmed = new Map<QueuedInput, Echo>();
    let ordinal = 0, missingMedia = false;
    const brain = join(agyDir, "brain", rawId);
    for (const step of steps) {
      if (!explicitInput(step)) continue;
      ordinal++;
      const input = step.client_msg_id ? byId.get(step.client_msg_id) : byOrdinal.get(ordinal);
      if (!input || confirmed.has(input) || !step.client_msg_id && !matchesCursor(input, await fullContent(step, brain))) continue;
      if (!step.client_msg_id && input.images.length) {
        const match = await matchesImages(input, step, brain);
        // The transcript can arrive before the media file. Allow a later read of the same steps.
        if (match === undefined) missingMedia = true;
        if (!match) continue;
      }
      confirmed.set(input, {
        ordinal, digest: echoDigest(step.native_step_index ?? step.step_index, cleanUserText(step.content), step.created_at),
      });
    }
    // A queue edit, another export or shutdown can race the asynchronous file read.
    if (stopped() || journal.state(rawId) !== state) return;
    if (!confirmed.size) {
      if (!missingMedia) checked.set(state, new WeakRef(steps));
      return;
    }
    return journal.confirm(rawId, confirmed);
  }

  return {
    ...journal,
    reconcile,
    dispatch(rawId: string, input: QueuedInput, ordinal: number, after: number) {
      journal.dispatch(rawId, input, { ordinal, after, at: Date.now() });
    },
    contains: (rawId: string, input: QueuedInput) => journal.state(rawId)?.inputs.includes(input),
    hasDispatch: (rawId: string) => journal.state(rawId)?.inputs.some(input => input.dispatch),
    clientMsgId(rawId: string, index: number, text: string, ordinal: number, createdAt?: string, liveId?: string) {
      const state = journal.state(rawId);
      if (!state) return liveId;
      let byOrdinal = ordinalIndex.get(state);
      if (!byOrdinal) {
        byOrdinal = new Map();
        for (const r of state.receipts) if (r.echo) byOrdinal.set(r.echo.ordinal, r);
        ordinalIndex.set(state, byOrdinal);
      }
      const receipt = byOrdinal.get(ordinal);
      if (liveId && liveId !== receipt?.clientMsgId) return liveId;
      return receipt?.echo && receipt.echo.digest === echoDigest(index, text, createdAt) ? receipt.clientMsgId : undefined;
    },
  };
}

const notices = {
  unavailable: {
    en: "The saved queue is unavailable. Check storage on your computer and try again.",
    zh: "无法访问已保存的队列。请检查电脑的存储空间后重试。",
    ja: "保存したキューを開けません。コンピュータのストレージを確認して再試行してください。",
  },
  review: {
    en: "The conversation settings need to be refreshed. Move the queued messages back to the composer and send them again.",
    zh: "需要刷新对话设置。请将排队的消息取回输入框后重新发送。",
    ja: "会話の設定を更新する必要があります。キューのメッセージを入力欄に戻し、もう一度送信してください。",
  },
};

export function queueNotice(kind: keyof typeof notices, locale = process.env.PERSONA_LANG || Intl.DateTimeFormat().resolvedOptions().locale) {
  const messages: Record<string, string> = notices[kind];
  return messages[locale.slice(0, 2).toLowerCase()] ?? notices[kind].en;
}
