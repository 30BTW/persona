// The Agents a typed query finds beyond the rows a page holds (#39365, #39431): the hub's ranked search
// (`sessions_search`, ⌘K's RuntimeSearchModel through useRuntimeSearch), asked 200 ms after the last key and cancelled by
// the next one or by unmounting. A paging hub without the search is searched through the complete list
// (lib/sessions.ts useFullAgentSessions), ranked as ⌘K ranks a row; the complete list is never read on a hub that has
// the search. A failed search is asked again by itself (retry-backoff.ts). Each caller places the finds after what it
// shows already and words its own status line.
import { useMemo, useSyncExternalStore } from "react";
import type { EvidenceSnippet } from "../../lib/agent-chatlist-filter";
import { agentSearchHit } from "../../lib/agent-search";
import { credentialOwner, subscribeCredentialOwner } from "../../lib/api";
import { activityOf } from "../../lib/format";
import { runtimeOrder } from "../../lib/runtime-list";
import { RUNTIME_SEARCH_FEATURE } from "../../lib/runtime-search";
import { SESSIONS_LIST_FEATURE } from "../../lib/session-list";
import { useFullAgentSessions } from "../../lib/sessions";
import { searchHitSide } from "../../lib/side-fold";
import { useStore } from "../../lib/store";
import type { Interaction, Machine, Session } from "../../lib/types";
import { useRetryBackoff, usePageShown } from "./retry-backoff";
import { runtimeSearchKey, useRuntimeSearch } from "./RuntimeSearch";
import { mergeRuntimeSession } from "./RuntimeSearchResults";
import * as searchSupport from "./SearchSupport";

/** An Agent the hub found: its row, and the session that opens (a side session folded under the row the words are
 *  in, lib/side-fold.ts searchHitSide, else the row's own). */
export interface HubAgentFind {
  s: Session;
  sid: string;
  evidence?: EvidenceSnippet;
}

export interface HubAgentSearch {
  /** The finds in the hub's order (rows the caller holds included: it skips the ones it shows). */
  finds: HubAgentFind[];
  /** Typed, and the first ask has not been answered. */
  searching: boolean;
  /** Failed, and asked again by itself until it is answered. */
  retrying: boolean;
  /** A failure asking again cannot help (a query too long to search): its own words. */
  stuck: string;
}

/** ⌘K's rank of the rows for `text`: its match, 5 more for one not offline, then the hub's own order. */
export function rankAgents(rows: readonly Session[], text: string, ctx: Parameters<typeof agentSearchHit>[2], preferTab = false) {
  return rows
    .flatMap((s) => {
      const found = agentSearchHit(s, text, ctx, preferTab);
      return found.score ? [{ s, score: found.score + (activityOf(s) === "offline" ? 0 : 5), evidence: found.snippet }] : [];
    })
    .sort((a, b) => b.score - a.score || runtimeOrder(a.s, b.s));
}

export function useHubAgentSearch({ query, on, loaded = [], preferTab = false }: {
  query: string;
  /** Asks only while on (the picker open). */
  on: boolean;
  /** Rows the page holds: a find of one of them keeps its fuller fields. */
  loaded?: readonly Session[];
  preferTab?: boolean;
}): HubAgentSearch {
  const text = on ? query.trim() : "";
  const features = useStore((s) => s.features);
  const machines = useStore((s) => s.machines);
  const pins = useStore((s) => s.pins);
  const interactions = useStore((s) => s.interactions);
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const runtime = useRuntimeSearch({
    open: on,
    jump: true,
    query: text,
    capable: features.includes(RUNTIME_SEARCH_FEATURE),
    bounded: features.includes(SESSIONS_LIST_FEATURE),
    module: searchSupport,
    loadError: "",
    owner,
  });
  const shown = usePageShown();
  // its own reads try again every few seconds after a failure (lib/sessions.ts); a hidden tab lets it go
  const full = useFullAgentSessions(runtime.fallback && shown);

  const finds = useMemo((): HubAgentFind[] => {
    if (!text) return [];
    if (runtime.fallback) {
      const ctx = { machines: machines as Machine[], pins, interactions: interactions as Interaction[], now: Date.now() };
      return rankAgents(full.sessions, text, ctx, preferTab).map((hit) => ({ s: hit.s, sid: hit.s.session_id, ...(hit.evidence ? { evidence: hit.evidence } : {}) }));
    }
    const byKey = new Map(loaded.map((s) => [runtimeSearchKey(s), s]));
    return runtime.hits.map((hit) => {
      const s = mergeRuntimeSession(hit.session, byKey.get(runtimeSearchKey(hit.session)));
      return { s, sid: searchHitSide(hit) ?? s.session_id, ...(hit.evidence ? { evidence: hit.evidence } : {}) };
    });
  }, [text, runtime.fallback, runtime.hits, full.sessions, loaded, machines, pins, interactions, preferTab]);

  // The ranked search's own error, unless the complete list stands in for it (a hub without the search says so).
  const runtimeError = runtime.fallback ? "" : runtime.error;
  const fullError = runtime.fallback ? full.error : "";
  const asked = Boolean(runtimeError && runtime.retryable);
  // the complete list asks again by itself; a query too long to search is not asked again
  const tries = useRetryBackoff(text, Boolean(text) && asked, runtime.retry);
  const pending = Boolean(text) && !runtimeError && !fullError && (runtime.loading || (runtime.fallback && !full.loaded));
  const stuck = runtimeError && !runtime.retryable ? runtimeError : "";
  return {
    finds,
    searching: pending && tries === 0,
    // from the first failure until an answer: asking again shows no "searching" in between
    retrying: Boolean(text) && !stuck && (asked || Boolean(fullError) || (pending && tries > 0)),
    stuck,
  };
}
