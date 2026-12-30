// The sidebar's way to the paged session list (PagedSessionList.tsx): a chunk of its own, with the list virtualizer it
// brings, so the first screen carries neither (src/startup-preload.ts FIRST_SCREEN_BUDGET). The list's rows come from
// the hub anyway: its chunk is asked for at the same time, and until both are in the sidebar shows what it showed.
import { createElement, useEffect, useState } from "react";
import type { AgentSession } from "../../lib/agents";
import { lazyPage } from "../../lib/lazy-page";
import type { BotRow as Row } from "./BotRow";
import type { PagedSessionList as List } from "./PagedSessionList";

export type { PagedQuickFilters } from "./PagedSessionList";

let paged: typeof import("./PagedSessionList") | undefined;
const Chunk = lazyPage(() => import("./PagedSessionList").then((m) => {
  paged = m;
  return m.PagedSessionList;
}));
export const PagedSessionList = Chunk as typeof List;
/** The personal list's account names and marks, for a caller that draws the list: its chunk is in (usePagedListChunk). */
export const useAccountGroups = () => paged!.useAccountGroups();

// A bot's row and the lines of its questions, in the same way: the hub's list says whether there is a bot at all.
// Without them (an offline page) a bot has its name, and its row still opens its chat.
let bots: typeof import("./bot-parts") | undefined;
const Bots = lazyPage(() => import("./bot-parts").then((m) => {
  bots = m;
  return m.BotRow;
}));
export const BotRow = (props: Parameters<typeof Row>[0]) => (bots ? createElement(bots.BotRow, props) : props.s.title);
export const personalLines = (s: AgentSession) => bots?.personalLines(s) ?? [s];

function useChunk(chunk: Pick<typeof Chunk, "ready" | "preload">, wanted: boolean): "in" | "coming" | "failed" {
  const [state, setState] = useState<"in" | "coming" | "failed">(() => (chunk.ready() ? "in" : "coming"));
  useEffect(() => {
    if (!wanted || state !== "coming") return;
    let live = true;
    chunk.preload().then(() => live && setState("in"), () => live && setState("failed"));
    return () => {
      live = false;
    };
  }, [chunk, wanted, state]);
  return state;
}

/** Whether the list can be drawn, asking for its chunk once `wanted`. "failed" (an offline page, a redeployed hub): the
 *  caller draws the complete list, which needs no chunk; the next mount asks again. */
export const usePagedListChunk = (wanted: boolean) => useChunk(Chunk, wanted);
export const useBotParts = (wanted: boolean) => useChunk(Bots, wanted);
