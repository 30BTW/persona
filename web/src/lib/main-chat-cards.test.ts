import { afterEach, describe, expect, it } from "vitest";
import fixture from "../../../spec/fixtures/passed-up-cards/cases.json";
import { isPassedUpCard, mainChatCards, passedUpCards } from "./main-chat-cards";
import { requestHome } from "./child-sessions";
import { projectDirectWaiting } from "./direct-waiting";
import type { AgentMutes } from "./agent-groups";
import { getState } from "./store";
import type { Interaction, Session } from "./types";

type Case = { name: string; input: { main: string; lead: string; manager: string; mutes?: AgentMutes; sessions: Session[]; interactions: Interaction[] }; expected: { main: string[]; lead: string[] } };

const NONE: AgentMutes = { spaces: [], sessions: [] };
/** The rows the asking session is looked up in. */
const rows = (...all: Session[]) => {
  const sessions: Record<string, Session[]> = {};
  for (const s of all) (sessions[s.machine_id] ??= []).push(s);
  Object.assign(getState(), { sessions });
};
afterEach(() => rows());

describe("cards passed up from another conversation (spec/fixtures/passed-up-cards)", () => {
  it.each((fixture.cases as unknown as Case[]).map((c) => [c.name, c] as const))("%s", (_, { input, expected }) => {
    rows(...input.sessions);
    const assistant = { main: input.main, conversations: input.sessions.filter((s) => s.assistant) };
    const listed = (cards: Interaction[]) => projectDirectWaiting([], cards.filter((ix) => ix.kind === "question" || !ix.delegating)).ownAsks.map((ix) => ix.mirror_of ?? ix.id);
    const own = [...input.interactions.filter((ix) => ix.session_id === input.main), ...passedUpCards(assistant, input.interactions, input.mutes ?? NONE, input.manager)];
    expect(listed(mainChatCards(assistant, own, input.main, "hub", input.manager)).sort()).toEqual([...expected.main].sort());
    // the counting path reads the cards before the dock wraps them: the same requests, each once
    expect(listed(own)).toHaveLength(expected.main.length);
  });

  const up = { id: "up", machine_id: "studio", session_id: "garden", session_title: "assistant", kind: "question", delegate: { reason: "Only you know." } } as Interaction;
  const garden = { machine_id: "studio", session_id: "garden", title: "Garden", assistant: true } as Session;

  it("knows a direction by the leaders list before its row is read", () => {
    expect(isPassedUpCard({ main: "main", leaders: ["garden"] }, up)).toBe(true);
    expect(isPassedUpCard({ main: "main", conversations: [garden] }, up)).toBe(true);
    expect(isPassedUpCard({ main: "main", conversations: [] }, up)).toBe(false);
    expect(isPassedUpCard({ conversations: [garden] }, up)).toBe(false);
    expect(isPassedUpCard(undefined, up)).toBe(false);
  });

  it("leaves out a card whose asking session is muted before its row is read, or hidden by hand", () => {
    const assistant = { main: "main", leaders: ["garden"] };
    const inYard: AgentMutes = { spaces: ["studio/yard"], sessions: [] };
    expect(passedUpCards(assistant, [up], { spaces: [], sessions: ["studio/garden"] })).toEqual([]);
    expect(passedUpCards(assistant, [up], inYard)).toEqual([up]); // its space is not known yet
    rows({ ...garden, space_name: "yard" });
    expect(passedUpCards(assistant, [up], inYard)).toEqual([]);
    expect(passedUpCards(assistant, [up], NONE)).toEqual([up]);
    rows({ ...garden, session_hidden: true });
    expect(passedUpCards(assistant, [up], NONE)).toEqual([]);
  });

  it("leaves the background supervisor's own cards to the rule that already shows them", () => {
    const assistant = { main: "main", background_supervisor: "garden", conversations: [garden] };
    expect(isPassedUpCard(assistant, up)).toBe(true);
    expect(passedUpCards(assistant, [up], NONE)).toEqual([]);
    expect(mainChatCards(assistant, [up], "main", "hub")).toHaveLength(1);
  });

  it("docks an approval that has a display copy here once, as the copy", () => {
    const original = { ...up, id: "write", kind: "permission", tool_name: "Bash" } as Interaction;
    const copy = { ...original, id: "write-copy", machine_id: "hub", session_id: "main", mirror_of: "write" } as Interaction;
    const assistant = { main: "main", conversations: [garden] };
    expect(mainChatCards(assistant, [original, copy], "main", "hub").map((ix) => ix.id)).toEqual(["write-copy"]);
    expect(mainChatCards(assistant, [copy, original], "main", "hub").map((ix) => ix.id)).toEqual(["write-copy"]);
    expect(mainChatCards(assistant, [original], "main", "hub").map((ix) => ix.id)).toEqual(["write"]);
  });

  it("returns Main chat's own passed-up card as it is, never as another conversation's", () => {
    const main = { machine_id: "hub", session_id: "main", title: "Persona", assistant: true } as Session;
    const own = { ...up, id: "own", machine_id: "hub", session_id: "main" } as Interaction;
    const assistant = { main: "main", conversations: [main, garden] };
    expect(isPassedUpCard(assistant, own)).toBe(false);
    expect(passedUpCards(assistant, [own], NONE)).toEqual([]);
    expect(mainChatCards(assistant, [own], "main", "hub")[0]).toBe(own);
  });

  it("docks the card under Main chat in the conversation's name, with a stable identity", () => {
    const assistant = { main: "main", conversations: [garden] };
    const [docked] = mainChatCards(assistant, [up], "main", "hub");
    expect(docked).toMatchObject({ id: "up", machine_id: "studio", session_id: "garden", folded_under: "main", folded_under_machine_id: "hub", session_title: "Garden" });
    expect(requestHome(docked)).toBe("main");
    expect(mainChatCards(assistant, [up], "main", "hub")[0]).toBe(docked);
    expect(mainChatCards({ main: "main", conversations: [{ ...garden, title: "Balcony" }] }, [up], "main", "hub")[0].session_title).toBe("Balcony");
  });
});
