import { t } from "../i18n";
import { describe, expect, it } from "vitest";
import {
  displayInteractionTitle,
  type InteractionTitleContext,
  isGenericInteractionTitle,
  realInteractionTitle,
  resolveInteractionFallbackTitle,
} from "./interaction-title";
import { interactionAgentTitle } from "./inbox-page";
import type { AssistantInfo, Interaction, Session } from "./types";
import type { Todo } from "./todos";

const makeIx = (extra: Partial<Interaction> = {}): Interaction => ({
  id: "ix_1",
  machine_id: "mac",
  session_id: "s1",
  session_title: "Persona",
  kind: "permission",
  ...extra,
});

const makeAssistant = (extra: Partial<AssistantInfo> = {}): AssistantInfo => ({
  machine_id: "mac",
  main: "main-chat",
  conversations: [
    { machine_id: "mac", session_id: "main-chat", title: "Stale main first message", cwd: "/home/u/.persona/assistant", status: "idle", assistant: true },
    { machine_id: "mac", session_id: "dir-1", title: "Stored conv title", cwd: "/home/u/.persona/assistant", status: "idle", assistant: true },
    { machine_id: "mac", session_id: "conv-1", title: "1117 | fix | Auth timeout", cwd: "/home/u/.persona/assistant", status: "idle", assistant: true },
    { machine_id: "mac", session_id: "health-1", title: "Private medical record", cwd: "/home/u/.persona/health", status: "idle", space: "health", assistant: true },
  ],
  ...extra,
});

describe("interaction-title", () => {
  it("recognizes generic placeholder titles and filters them", () => {
    for (const placeholder of ["", "  ", ".", "Persona", "persona", "Claude Code", "assistant"]) {
      expect(isGenericInteractionTitle(placeholder)).toBe(true);
      expect(realInteractionTitle(placeholder)).toBe("");
    }
    expect(isGenericInteractionTitle("Fix approval carousel")).toBe(false);
    expect(realInteractionTitle("  Fix approval carousel  ")).toBe("Fix approval carousel");
  });

  it("prioritizes direction > conversation/session > linked todo over generic Persona", () => {
    const assistant = makeAssistant();
    const sessions: Record<string, Session[]> = {
      mac: [
        { machine_id: "mac", session_id: "agent-1", title: "Refactor router", cwd: "/work/app", status: "working" },
        { machine_id: "mac", session_id: "agent-todo", title: "Claude Code", cwd: "/work/app", status: "working" },
      ],
    };
    const todos: Todo[] = [
      {
        id: "t1",
        title: "Ship web approval targeting",
        created_at: "2026-12-01T00:00:00Z",
        updated_at: "2026-12-01T00:00:00Z",
        agents: [{ machine_id: "mac", session_id: "agent-todo", linked_at: "2026-12-01T00:00:00Z" }],
      },
    ];
    const directionNames = new Map([["dir-1", "Web UX Direction"]]);

    // 1. Direction name wins over stored conversation title and generic "Persona"
    const dirFallback = resolveInteractionFallbackTitle(makeIx({ session_id: "dir-1" }), {
      sessions, assistant, todos, directionNames,
    });
    expect(dirFallback).toBe("Web UX Direction");
    expect(interactionAgentTitle(makeIx({ session_id: "dir-1" }), dirFallback)).toBe("Web UX Direction");

    // 2. Stored conversation title beats generic "Persona"
    const convFallback = resolveInteractionFallbackTitle(makeIx({ session_id: "conv-1" }), {
      sessions, assistant, todos, directionNames,
    });
    expect(convFallback).toBe("1117 | fix | Auth timeout");
    expect(displayInteractionTitle(makeIx({ session_id: "conv-1" }), convFallback)).toBe("1117 | fix | Auth timeout");

    // 3. Live session title beats generic "Persona"
    const sessFallback = resolveInteractionFallbackTitle(makeIx({ session_id: "agent-1" }), {
      sessions, assistant, todos, directionNames,
    });
    expect(sessFallback).toBe("Refactor router");

    // 4. Linked todo title beats generic "Persona" and "Claude Code"
    const todoFallback = resolveInteractionFallbackTitle(makeIx({ session_id: "agent-todo" }), {
      sessions, assistant, todos, directionNames,
    });
    expect(todoFallback).toBe("Ship web approval targeting");

    // 5. Real session_title on interaction is kept without lookup
    const explicit = makeIx({ session_id: "dir-1", session_title: "Explicit real title" });
    expect(resolveInteractionFallbackTitle(explicit, { sessions, assistant, todos, directionNames })).toBe("");
    expect(interactionAgentTitle(explicit, "")).toBe("Explicit real title");
  });

  it("falls back to Persona when no real title exists and never leaks stale main chat title", () => {
    const assistant = makeAssistant();
    const mainIx = makeIx({ session_id: "main-chat", session_title: "Persona", cwd: "/home/u/.persona/assistant" });
    expect(resolveInteractionFallbackTitle(mainIx, { assistant })).toBe("");
    expect(interactionAgentTitle(mainIx, "")).toBe("Persona");
    expect(displayInteractionTitle(mainIx, "")).toBe("Persona");

    // Completely blank interaction with no real title falls back to "Agent" for Inbox AgentRow, "Persona" for displayInteractionTitle
    const bare = makeIx({ session_id: "unknown", session_title: "", cwd: "" });
    expect(interactionAgentTitle(bare, "")).toBe("Agent");
    expect(displayInteractionTitle(bare, "")).toBe("Persona");
  });

  it("respects private, health space, hidden directory, and cross-manager boundaries", () => {
    const assistant = makeAssistant();
    const sessions: Record<string, Session[]> = {
      mac: [
        { machine_id: "mac", session_id: "hidden-1", title: "Secret directory task", cwd: "/work/secret", status: "working", hidden_by_directory: true },
        { machine_id: "mac", session_id: "other-mgr", title: "Other tenant task", cwd: "/work/x", status: "working", manager: "mgr-b" },
      ],
    };
    const todos: Todo[] = [
      {
        id: "t-released",
        title: "Old released todo",
        created_at: "2026-12-01T00:00:00Z",
        updated_at: "2026-12-01T00:00:00Z",
        agents: [{ machine_id: "mac", session_id: "released-1", linked_at: "2026-12-01T00:00:00Z", released_at: "2026-12-01T01:00:00Z" }],
      },
      {
        id: "t-other-mgr",
        title: "Other tenant todo",
        manager: "mgr-b",
        created_at: "2026-12-01T00:00:00Z",
        updated_at: "2026-12-01T00:00:00Z",
        agents: [{ machine_id: "mac", session_id: "other-mgr", linked_at: "2026-12-01T00:00:00Z" }],
      },
    ];
    const directionNames = new Map([["conv-1", "Current Manager Direction"]]);

    // Private interaction never enriched
    expect(resolveInteractionFallbackTitle(makeIx({ session_id: "conv-1", private: true }), {
      sessions, assistant, todos, directionNames,
    })).toBe("");

    // Health space never enriched
    expect(resolveInteractionFallbackTitle(makeIx({ session_id: "health-1" }), {
      sessions, assistant, todos, directionNames,
    })).toBe("");

    // Directory-hidden session never enriched
    expect(resolveInteractionFallbackTitle(makeIx({ session_id: "hidden-1" }), {
      sessions, assistant, todos, directionNames,
    })).toBe("");

    // Cross-manager interaction never pulls another manager's session/todo/direction title
    expect(resolveInteractionFallbackTitle(makeIx({ session_id: "conv-1", manager: "mgr-b" }), {
      sessions, assistant, todos, directionNames,
    })).toBe("");
    expect(resolveInteractionFallbackTitle(makeIx({ session_id: "other-mgr", manager: "mgr-a" }), {
      sessions, assistant, todos, directionNames,
    })).toBe("");

    // Released todo agent is not matched
    expect(resolveInteractionFallbackTitle(makeIx({ session_id: "released-1" }), {
      sessions, assistant, todos, directionNames,
    })).toBe("");

    // Cross-manager ctx.session is rejected even when passed directly
    expect(resolveInteractionFallbackTitle(makeIx({ session_id: "other-mgr", manager: "mgr-a" }), {
      session: sessions.mac[1], assistant,
    })).toBe("");

    // displayInteractionTitle never leaks task_title or cwd on private, isolated, health, or generic Persona cards
    const privateWithMeta = makeIx({
      session_id: "conv-1", session_title: "Persona", private: true, task_title: "Secret task", cwd: "/work/secret-dir",
    });
    expect(displayInteractionTitle(privateWithMeta, "Leaked fallback")).toBe("Persona");
    expect(displayInteractionTitle({ ...privateWithMeta, session_title: "" }, "Leaked fallback")).toBe("Persona");

    const healthCwdCard = makeIx({
      session_id: "health-1", session_title: "Persona", task_title: "Medical notes", cwd: "/home/u/.persona/health",
    });
    expect(resolveInteractionFallbackTitle(healthCwdCard, { assistant })).toBe("");
    expect(displayInteractionTitle(healthCwdCard, "")).toBe("Persona");
    expect(displayInteractionTitle({ ...healthCwdCard, session_title: "" }, "")).toBe("Persona");

    const mainWithCwdAndTask = makeIx({
      session_id: "main-chat", session_title: "Persona", task_title: "Should not leak", cwd: "/work/private-repo",
    });
    expect(resolveInteractionFallbackTitle(mainWithCwdAndTask, { assistant })).toBe("");
    expect(displayInteractionTitle(mainWithCwdAndTask, "")).toBe("Persona");
  });
});

describe("a card from a bot's chat (#50239)", () => {
  const card = (session_title?: string, over: Partial<Interaction> = {}): Interaction => ({ id: "i", machine_id: "m1", session_id: "s1", kind: "question", session_title, cwd: "/home/me/.orca/bots/bot-4", bot: { id: "b", name: "Helper", home: false }, ...over }) as Interaction;
  const untitled = { bot: { id: "b", name: "Helper", home: false, untitled: true } };
  const row = (status: string, over: Partial<Session> = {}) => ({ machine_id: "m1", session_id: "s1", title: "Home", cwd: "/x", status, state: "idle", ...untitled, ...over }) as Session;
  const named = (status: string, title = "Quarterly plan") => row(status, { title, bot: { id: "b", name: "Helper", home: false } });
  const shown = (ix: Interaction, sessions: Record<string, Session[]> = {}, more: Partial<InteractionTitleContext> = {}) => displayInteractionTitle(ix, resolveInteractionFallbackTitle(ix, { sessions, ...more }));
  const words = (key: "untitled_session" | "new_chat" | "earlier_chat") => `Helper · ${t(`lib-format.${key}`)}`;

  it("does not show the app's word for a chat nobody has named, nor its folder", () => {
    expect(shown(card("Home", untitled))).toBe(words("untitled_session"));
    expect(displayInteractionTitle(card("Grok Chat", untitled))).toBe(words("untitled_session"));
    expect(shown(card("Grok Chat", untitled), { m1: [row("idle")] })).toBe(words("new_chat"));
    expect(shown(card("Home", untitled), { m1: [row("offline")] })).toBe(words("earlier_chat"));
    expect(shown(card("Home", untitled), { m2: [row("offline", { machine_id: "m2" })] })).toBe(words("untitled_session")); // another computer's
  });

  it("goes by the chat's own row where that says nobody has named the chat", () => {
    expect(shown(card("Helper"), { m1: [row("offline")] })).toBe(words("earlier_chat"));
  });

  it.each(["Home", "Grok Chat", "Quarterly plan"])("keeps a name the hub sends with the card, %s too", (name) => {
    expect(shown(card(name))).toBe(name);
    expect(shown(card(name), { m1: [named("idle", "Another name")] })).toBe(name);
  });

  // #50607: the hub decides for each card whether it may name its chat
  it.each([undefined, "", " ", "Persona", "Claude Code", "assistant"])("fills a card without a name (%j) in from nothing else the page has", (title) => {
    const ix = card(title, { task_title: "Quarterly plan task", cwd: "/work/quarterly-plan" });
    const everything: Partial<InteractionTitleContext> = {
      directionName: "Quarterly plan direction",
      sessionSummaries: [named("idle")],
      assistant: { machine_id: "m1", main: "main", conversations: [{ ...named("idle"), assistant: true }] } as unknown as AssistantInfo,
      todos: [{ id: "t", title: "Quarterly plan to-do", agents: [{ machine_id: "m1", session_id: "s1" }] } as unknown as Todo],
    };
    expect(shown(ix, { m1: [{ ...named("idle"), cwd: "/work/quarterly-plan" }] }, everything)).toBe(words("new_chat"));
    expect(shown(ix, { m1: [named("offline")] }, everything)).toBe(words("earlier_chat")); // which chat it is comes from the row all the same
    expect(displayInteractionTitle(ix)).toBe(words("untitled_session"));
    expect(shown({ ...ix, bot: undefined }, { m1: [named("idle")] }, everything)).toBe(words("new_chat")); // an older hub's card
    // another computer's session of the same id says nothing about this one
    expect(shown(ix, { m2: [{ ...named("offline"), machine_id: "m2" }] }, { ...everything, sessionSummaries: [] })).toBe(words("untitled_session"));
  });

  it("calls a Home Chat without a name by its bot", () => {
    const home = { bot: { id: "b", name: "Helper", home: true } };
    expect(shown(card("", home), { m1: [{ ...named("idle"), ...home }] })).toBe("Helper");
  });

  it("does not bring a name back from the card's earlier version, and takes a new one", () => {
    const rows = { m1: [named("idle")] };
    expect([card("Quarterly plan"), card(), card("Release plan"), card("Persona"), card("Quarterly plan", untitled)].map((ix) => shown(ix, rows)))
      .toEqual(["Quarterly plan", words("new_chat"), "Release plan", words("new_chat"), words("new_chat")]);
  });

  it("leaves a card of any other session to its session, direction or to-do", () => {
    const ix = card("Persona", { bot: undefined });
    expect(shown(ix, { m1: [{ ...named("idle"), bot: undefined }] })).toBe("Quarterly plan");
    expect(shown(ix, {}, { directionName: "Launch" })).toBe("Launch");
  });
});
