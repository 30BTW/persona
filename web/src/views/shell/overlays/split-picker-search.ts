// What the Split Stage's session picker finds for what is typed (#39365): every session, not only the sidebar's loaded
// page. It is ⌘K's search (views/shell/overlays/Palette.tsx): the loaded rows ranked at once by ⌘K's own match, then the
// hub's finds for Agents (views/palette/hub-agent-search.ts: its ranked search, or the complete list on a hub without it)
// and the manager's chat search (`assistant_search`, lib/assistant-search.ts) for Persona chats, both asked 200 ms after
// the last key and cancelled by the next one or by closing the picker. Unlike ⌘K, nothing shown moves or goes when the
// hub answers: its finds are added below what is shown, so the highlighted row and Enter stay on what the person sees.
// A search that fails is asked again by itself (views/palette/retry-backoff.ts); the loaded matches stay to pick meanwhile.
import { useMemo } from "react";
import { t } from "../../../i18n";
import type { EvidenceSnippet } from "../../../lib/agent-chatlist-filter";
import { ASSISTANT_SEARCH_FEATURE, useAssistantSearch } from "../../../lib/assistant-search";
import { isBackgroundSupervisor } from "../../../lib/background-supervisor";
import { personaChatMatch } from "../../../lib/chat-match";
import { conversationDeleted } from "../../../lib/conversation-deleted";
import { agentKey } from "../../../lib/pins";
import type { SplitSessionTarget } from "../../../lib/split-stage";
import { useStore } from "../../../lib/store";
import { byTime } from "../../../lib/times";
import type { Interaction, Machine, Session } from "../../../lib/types";
import { rankAgents, useHubAgentSearch } from "../../palette/hub-agent-search";
import { useRetryBackoff } from "../../palette/retry-backoff";
import { runtimeSearchKey } from "../../palette/RuntimeSearch";

/** Rows per group drawn from the loaded rows; the hub's finds come on top of these. */
export const PICKER_GROUP_LIMIT = 60;

/** One row of the picker: the session it shows, and what its pane opens (a hit in a side session folded under the
 *  row opens that side, as ⌘K does, lib/side-fold.ts searchHitSide). */
export interface PickerHit {
  key: string;
  s: Session;
  target: SplitSessionTarget;
  evidence?: EvidenceSnippet;
}

export interface PickerSearch {
  agents: PickerHit[];
  chats: PickerHit[];
  /** Typed, and the hub has not answered yet. */
  searching: boolean;
  /** Why everything could not be searched ("" when it was), from the first failure until a search succeeds: what is
   *  shown meanwhile is only what was loaded. */
  failed: string;
}

const own = (s: Session, evidence?: EvidenceSnippet): PickerHit => ({ key: agentKey(s), s, target: { mid: s.machine_id, sid: s.session_id }, ...(evidence ? { evidence } : {}) });

/** Appends found rows not shown yet, after the ones that are. */
function appender(found: PickerHit[]) {
  const shown = new Map(found.map((hit, i) => [runtimeSearchKey(hit.s), i]));
  return {
    at: (s: Pick<Session, "machine_id" | "session_id">) => shown.get(runtimeSearchKey(s as Session)),
    add(hit: PickerHit) {
      const key = runtimeSearchKey(hit.s);
      if (shown.has(key)) return;
      shown.set(key, found.length);
      found.push(hit);
    },
  };
}

export function useSplitPickerSearch({ query, agents, chats, machines, preferTab }: {
  query: string;
  /** The Agents as the sidebar has them, in the order shown while nothing is typed. */
  agents: readonly Session[];
  /** The sidebar's Persona chats. */
  chats: readonly Session[];
  machines: readonly Machine[];
  preferTab: boolean;
}): PickerSearch {
  const text = query.trim();
  const features = useStore((s) => s.features);
  const pins = useStore((s) => s.pins);
  const interactions = useStore((s) => s.interactions);
  const assistant = useStore((s) => s.assistant);
  const hub = useHubAgentSearch({ query: text, on: true, loaded: agents, preferTab });
  const said = useAssistantSearch(text, features.includes(ASSISTANT_SEARCH_FEATURE) && Boolean(assistant));

  const agentHits = useMemo((): PickerHit[] => {
    if (!text) return agents.slice(0, PICKER_GROUP_LIMIT).map((s) => own(s));
    const ctx = { machines: machines as Machine[], pins, interactions: interactions as Interaction[], now: Date.now() };
    const found = rankAgents(agents, text, ctx, preferTab).slice(0, PICKER_GROUP_LIMIT).map((hit) => own(hit.s, hit.evidence));
    const rows = appender(found);
    for (const hit of hub.finds) {
      const at = rows.at(hit.s);
      if (at !== undefined) {
        // shown already: it stays where it is, its pane opening the side the hub found the words in
        if (hit.sid !== hit.s.session_id) found[at] = { ...found[at], target: { mid: found[at].s.machine_id, sid: hit.sid }, evidence: hit.evidence ?? found[at].evidence };
        continue;
      }
      rows.add({ key: agentKey(hit.s), s: hit.s, target: { mid: hit.s.machine_id, sid: hit.sid }, ...(hit.evidence ? { evidence: hit.evidence } : {}) });
    }
    return found;
  }, [text, agents, machines, pins, interactions, preferTab, hub.finds]);

  const chatHits = useMemo((): PickerHit[] => {
    if (!text) return chats.slice(0, PICKER_GROUP_LIMIT).map((s) => own(s));
    const q = text.toLowerCase();
    const found = chats
      .flatMap((s) => {
        const score = personaChatMatch(s, q, s.session_id === assistant?.main);
        return score ? [{ s, score }] : [];
      })
      .sort((a, b) => b.score - a.score || byTime(b.s.updated_at, a.s.updated_at))
      .slice(0, PICKER_GROUP_LIMIT)
      .map((hit) => own(hit.s));
    const rows = appender(found);
    // what the manager found by what was said: one not in the sidebar (archived) is the result's own row, as in ⌘K
    const known = new Map([...(assistant?.conversations ?? []), ...chats].map((c) => [c.session_id, c]));
    for (const r of said.answer?.results ?? []) {
      if (conversationDeleted(r.machine_id, r.session_id) || isBackgroundSupervisor(assistant, r.session_id)) continue;
      rows.add(own(known.get(r.session_id)
        ?? ({ machine_id: r.machine_id, session_id: r.session_id, title: r.title, cwd: "", status: "idle", assistant: true, archived: r.archived, updated_at: r.updated_at } as Session)));
    }
    return found;
  }, [text, chats, assistant, said.answer]);

  // the chat search asks again by itself as the Agents' does; its failure and the hub's read as one line
  const chatTries = useRetryBackoff(text, Boolean(text) && said.failed, said.retry);
  const chatRetrying = Boolean(text) && (said.failed || (said.searching && chatTries > 0));
  return {
    agents: agentHits,
    chats: chatHits,
    searching: !hub.retrying && !chatRetrying && !hub.stuck && (hub.searching || (said.searching && chatTries === 0)),
    failed: hub.stuck || (hub.retrying || chatRetrying ? t("split-stage.search_retrying") : ""),
  };
}
