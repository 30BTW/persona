import { pageOfPath, type DeepPage } from "./deep-links";
import type { AssistantInfo } from "./types";

type Destination = Extract<DeepPage, { page: "conversation" | "knowledge-entry" }>;

// Check raw segments before URL normalization can remove traversal or empty query markers.
// Undefined leaves the existing session, task and terminal handlers in charge.
export function extensionDestination(target: string): Destination | null | undefined {
  if (!/^persona:\/\/(open|kb)\//.test(target)) return undefined;
  if (/[?#]/.test(target)) return null;
  const conversation = target.startsWith("persona://open/persona/");
  const match = conversation
    ? /^persona:\/\/open\/persona\/(.+)$/s.exec(target)
    : /^persona:\/\/(?:open\/)?kb\/([a-z]+)\/(.+)$/s.exec(target);
  if (!match) return null;
  try {
    const id = decodeURIComponent(match.at(-1)!);
    if (/\p{Cc}|\\/u.test(id) || id.split("/").some(part => !part || part === "." || part === "..")) return null;
    if (conversation && id.includes("/")) return null;
    const prefix = conversation ? "/persona" : `/kb/${match[1]}`;
    const page = pageOfPath(`${prefix}/${encodeURIComponent(id)}`);
    return page?.page === "conversation" || page?.page === "knowledge-entry" ? page : null;
  } catch {
    return null;
  }
}

// A generic conversation route can also resolve sessions on other assistants.
// Only open IDs in the current assistant's active list.
export function activeConversation(assistant: AssistantInfo | null, id: string): boolean {
  const row = assistant?.conversations.find(c => c.session_id === id);
  return row ? !row.archived && !row.deleted : assistant?.main === id;
}
