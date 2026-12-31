// The transcript reads the reply tag before any card renderer or its open actions have loaded.
import { isObject } from "./is-object";

export interface CardReply {
  /** What the message says before the tag (the reply and the form's lines). */
  text: string;
  view: string;
  action: string;
  values: Record<string, string>;
}

const unescapeXML = (s: string) =>
  s.replace(/&(lt|gt|amp|quot|#34|#39|apos);/g, (_, e: string) => ({ lt: "<", gt: ">", amp: "&", quot: '"', "#34": '"', "#39": "'", apos: "'" })[e] ?? "");

// Exactly what the hub writes (viewReplyMessage, and an HTML card's answer): a last line, nothing after it, attributes
// XML-escaped, a JSON object whose keys are values (string → string) and, for an HTML card, html: true.
const TAG = /\n<persona-action view="([^"<>]*)" action="([^"<>]*)">(\{[^<>]*\})<\/persona-action>$/;

/** A message sent from a card: its text without the tag and what was answered; undefined for any other message. */
export function cardReply(message: string): CardReply | undefined {
  const m = TAG.exec(message);
  if (!m) return undefined;
  let payload: unknown;
  try {
    payload = JSON.parse(m[3]);
  } catch {
    return undefined;
  }
  // values, string → string; an HTML card's answer adds html: true and sends no values (view_actions.go, #6281)
  if (!isObject(payload) || Object.keys(payload).some((k) => k !== "values" && k !== "html") || ("html" in payload && payload.html !== true)) return undefined;
  const values = payload.values ?? {};
  if (!isObject(values) || Object.values(values).some((v) => typeof v !== "string")) return undefined;
  const view = unescapeXML(m[1]);
  const action = unescapeXML(m[2]);
  if (!view || !action) return undefined;
  return { text: message.slice(0, m.index), view, action, values: values as Record<string, string> };
}
