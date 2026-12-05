// Where the chat marks that the replies' model changed (#5034, cindy's model-only switch divider): between two visible
// replies whose models are both known and differ. Only what the transcript says wrote a reply counts (Item.model), never
// the model picker; a reply whose model is unknown is skipped, and nothing goes inside an exchange.

import { modelShort } from "./context-usage";
import { modelName } from "./launcher-models";
import type { ChatLine, Segment } from "./turns";
import type { Item } from "./types";

/** The model the replies were written by before an exchange (`from`) and in it (`to`), as the transcript names them.
 *  `refusal`: the switch was an upstream refusal's fallback (#23233), the refusal record's category with it. */
export interface ModelChange {
  from: string;
  to: string;
  refusal?: { category?: string };
}

/** A model id without what only says where it runs or which snapshot it is, its case kept: a gateway's vendor path
 *  ("vendor/glm-5.1"), Bedrock's region and vendor prefix and version suffix ("us.anthropic.…-v1:0"), Vertex's
 *  "@<date>", a trailing "-YYYYMMDD". A context-size suffix ("[1m]") stays: modelShort names it as another model. */
export function bareModel(id: string): string {
  let s = id.trim();
  s = s.slice(s.lastIndexOf("/") + 1);
  s = s.replace(/^(?:[a-z]+\.)?anthropic\./i, "");
  s = s.replace(/@[^@]*$/, "");
  s = s.replace(/-v\d+:\d+(?=(?:\[[^\]]*\])?$)/i, ""); // only with the colon: "deepseek-v3" is a model
  s = s.replace(/-\d{8}(?=(?:\[[^\]]*\])?$)/, "");
  return s || id.trim();
}

/** A model id as the chat names it: Claude's "claude-sonnet-4-5-20250929" → "Sonnet 4.5" (modelShort), a raw GPT id
 *  made readable (modelName), any other id as it is, each without its wrappers (bareModel). */
export function replyModelName(id: string): string {
  return modelIdentity(id).name;
}

/** What the chat compares and shows of a model id: the same id written another way (an alias, a pinned snapshot,
 *  Bedrock's or Vertex's form, another case) has the same `canonical`. */
export interface ModelIdentity {
  canonical: string;
  name: string;
}

// Every push builds the chat's lines again and asks this of each exchange's model: a few ids, asked over and over.
const IDENTITIES = new Map<string, ModelIdentity>();
const MAX_IDENTITIES = 256;

export function modelIdentity(id: string): ModelIdentity {
  const known = IDENTITIES.get(id);
  if (known) return known;
  const bare = bareModel(id);
  const short = modelShort(bare);
  const name = short && short !== bare ? short[0].toUpperCase() + short.slice(1) : modelName({ id: bare });
  const identity = { canonical: bare.toLowerCase(), name };
  if (IDENTITIES.size >= MAX_IDENTITIES) IDENTITIES.delete(IDENTITIES.keys().next().value!);
  IDENTITIES.set(id, identity);
  return identity;
}

function later(a: Item, b: Item): boolean {
  if (a.seq !== b.seq) return a.seq > b.seq;
  return Number(a.id.split("#")[1] ?? 0) > Number(b.id.split("#")[1] ?? 0);
}

/** The model that wrote an exchange's reply: that of its latest assistant item that names one, its answer and every
 *  step alike (a tool call included), so work a fallback model did after the last words counts. */
export function replyModel(seg: Segment): string | undefined {
  let latest: Item | undefined;
  const see = (it: Item | undefined) => {
    if (it?.role === "assistant" && it.model && (!latest || later(it, latest))) latest = it;
  };
  see(seg.answer);
  for (const st of seg.steps) see(st.kind === "tool" ? st.use : st.item);
  return latest?.model;
}

/** The switch an upstream refusal's fallback record names (#2528): the model it moved to; undefined for any other
 *  notice, a refusal without a fallback, or one whose fallback model is not recorded. */
function refusalSwitch(item: Item): { to: string; category?: string } | undefined {
  const r = item.model_refusal;
  return r?.subtype === "model_refusal_fallback" && r.fallback_model ? { to: r.fallback_model, category: r.category } : undefined;
}

const sameModel = (a: ModelIdentity, b: ModelIdentity) => a.canonical === b.canonical || a.name === b.name;

/** `lines` with each visible exchange whose reply's model differs from the previous visible reply's marked
 *  (Segment.modelChange). The same model written another way is no change (modelIdentity), nor are two ids the chat
 *  names alike. A folded round (supervision, background) is no visible reply; an exchange whose model is unknown
 *  neither gets a mark nor ends the run. The first exchange on another engine (Segment.engineSwitch, #5054) gets none:
 *  its switch divider names the model already; the next exchange is compared with it.
 *  An upstream refusal's fallback notice after an exchange whose divider names the same switch puts its reason on that
 *  divider (`refusal`) and is marked `onDivider`, so a Persona conversation says the switch once (#23233); one with no
 *  such divider is the switch's mark itself, so the next reply on its model gets none. */
export function markModelChanges(lines: ChatLine[]): ChatLine[] {
  let previous: { id: string; identity: ModelIdentity } | undefined;
  let lastSegment = -1;
  const out: ChatLine[] = [];
  for (const line of lines) {
    if (line.kind === "notice") {
      const refused = refusalSwitch(line.item);
      if (refused) {
        const to = modelIdentity(refused.to);
        const seg = out[lastSegment];
        const change = seg?.kind === "segment" ? seg.seg.modelChange : undefined;
        if (seg?.kind === "segment" && change && sameModel(modelIdentity(change.to), to)) {
          out[lastSegment] = { ...seg, seg: { ...seg.seg, modelChange: { ...change, refusal: { category: refused.category } } } };
          out.push({ ...line, onDivider: true });
          continue;
        }
        previous = { id: refused.to, identity: to };
      }
      out.push(line);
      continue;
    }
    if (line.kind !== "segment") {
      out.push(line);
      continue;
    }
    const model = replyModel(line.seg);
    if (model) {
      const from = previous;
      const identity = modelIdentity(model);
      previous = { id: model, identity };
      if (from && !line.seg.engineSwitch && !sameModel(from.identity, identity)) {
        out.push({ ...line, seg: { ...line.seg, modelChange: { from: from.id, to: model } } });
        lastSegment = out.length - 1;
        continue;
      }
    }
    out.push(line);
    lastSegment = out.length - 1;
  }
  return out;
}
