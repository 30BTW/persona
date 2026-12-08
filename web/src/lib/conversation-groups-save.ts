// The hub writes behind the sidebar's groups (#25940), loaded with the first group action: each shows at once and is put
// back, with a toast, when the hub refuses it. Moving a chat changes only its group tags (the hub's
// PUT .../conversations/{id}/group); the order, the colors and Ungroup write the list (PUT /assistant); a rename goes
// to every chat carrying the name (POST .../conversation-groups/rename).
import { t } from "../i18n";
import { toast } from "../ui/atoms";
import { api, errorText } from "./api";
import { conversationGroups, movedTags, nextGroupColor, setPendingTags } from "./conversation-groups";
import { getState, patchAssistant, refreshAssistant } from "./store";
import type { AssistantInfo, ConversationGroup, ConversationGroupColor, Session } from "./types";

const enc = encodeURIComponent;

/** Draws `tags` for these chats until the hub's list has them (or the write failed), then lets the list speak again. */
async function withPending<R>(rows: readonly { id: string; tags: string[] }[], write: () => Promise<R>): Promise<R> {
  for (const r of rows) setPendingTags(r.id, r.tags);
  try {
    return await write();
  } finally {
    for (const r of rows) setPendingTags(r.id, undefined, r.tags);
  }
}

/** Moves a chat into `group` ("" takes it out of its group). A group that is not in the list yet is added at its end
 *  with `color`. Resolves whether the hub took it. */
export async function moveToGroup(conv: Pick<Session, "session_id" | "tags">, group: string, color?: ConversationGroupColor): Promise<boolean> {
  const assistant = getState().assistant;
  const before = assistant?.conversation_groups;
  const groups = conversationGroups(assistant);
  const created = group !== "" && !groups.some((g) => g.tag === group);
  const chosen = color ?? nextGroupColor(groups);
  if (created) patchAssistant({ conversation_groups: [...groups, { tag: group, color: chosen }] });
  return withPending([{ id: conv.session_id, tags: movedTags(conv.tags, groups, group) }], async () => {
    try {
      await api(`/assistant/conversations/${enc(conv.session_id)}/group`, { method: "PUT", json: created ? { group, color: chosen } : { group } });
      await refreshAssistant().catch(() => {});
      return true;
    } catch (error) {
      if (created) patchAssistant({ conversation_groups: before });
      await refreshAssistant().catch(() => {});
      toast(t("conversation-groups.move_failed", { error: errorText(error) }), "error");
      return false;
    }
  });
}

/** Saves the whole list: a new order, a new color, a group taken away. */
export async function saveGroups(next: ConversationGroup[]): Promise<boolean> {
  const before = getState().assistant?.conversation_groups;
  patchAssistant({ conversation_groups: next });
  try {
    const answer = await api<AssistantInfo>("/assistant", { method: "PUT", json: { conversation_groups: next } });
    if (answer.conversation_groups !== undefined) patchAssistant({ conversation_groups: answer.conversation_groups });
    return true;
  } catch (error) {
    patchAssistant({ conversation_groups: before });
    await refreshAssistant().catch(() => {});
    toast(t("conversation-groups.save_failed", { error: errorText(error) }), "error");
    return false;
  }
}

/** Ungroup: the group goes, its chats keep the tag and return to Recent; the toast's Undo puts the group back. */
export async function ungroup(tag: string): Promise<void> {
  const groups = conversationGroups(getState().assistant);
  if (!(await saveGroups(groups.filter((g) => g.tag !== tag)))) return;
  toast(t("conversation-groups.ungrouped", { name: tag }), "info", {
    label: t("conversation-groups.undo"),
    run: () => {
      const now = conversationGroups(getState().assistant);
      const at = groups.findIndex((g) => g.tag === tag);
      if (at < 0 || now.some((g) => g.tag === tag)) return;
      void saveGroups([...now.slice(0, at), groups[at], ...now.slice(at)]);
    },
  });
}

/** Renames a group on every chat carrying its name, in the list and in the All chats filter entries. */
export async function renameGroup(from: string, to: string): Promise<boolean> {
  const assistant = getState().assistant;
  const before = assistant?.conversation_groups;
  patchAssistant({ conversation_groups: conversationGroups(assistant).map((g) => (g.tag === from ? { ...g, tag: to } : g)) });
  const rows = (assistant?.conversations ?? [])
    .filter((c) => c.tags?.includes(from))
    .map((c) => ({ id: c.session_id, tags: [...new Set(c.tags!.map((x) => (x === from ? to : x)))] }));
  return withPending(rows, async () => {
    try {
      await api("/assistant/conversation-groups/rename", { method: "POST", json: { from, to } });
      await refreshAssistant().catch(() => {});
      return true;
    } catch (error) {
      patchAssistant({ conversation_groups: before });
      await refreshAssistant().catch(() => {});
      toast(t("conversation-groups.save_failed", { error: errorText(error) }), "error");
      return false;
    }
  });
}
