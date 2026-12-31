// @vitest-environment jsdom
// What the header says a side panel is beside: nothing until it is known whose conversation it is, since one without a
// manager is the default manager's and another manager's must not reach that one's extensions.
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, expect, it, vi } from "vitest";
import type { Session } from "../../lib/types";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (media: string) => ({ media, matches: false, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
});
const told = vi.hoisted(() => ({ calls: [] as unknown[][] }));
vi.mock("./conversation-panel", () => ({ useConversationPanel: (...args: unknown[]) => void told.calls.push(args) }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));

const { Header } = await import("../shell/chat/ChatView");
const { initI18n } = await import("../../i18n");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

afterEach(() => vi.unstubAllGlobals());

it("names an Agent session once it is read, and a Persona conversation whose manager the page knows at once", async () => {
  await initI18n("en");
  vi.stubGlobal("fetch", vi.fn(async () => new Response("{}", { headers: { "Content-Type": "application/json" } })));
  const root = createRoot(document.createElement("div"));
  const draw = async (props: Partial<Parameters<typeof Header>[0]>) => {
    await act(async () => root.render(<Header title="" machineName="Test" siblings={[]} onInterrupt={() => {}} swarmMid="m1" swarmSid="s1" {...props} />));
    return told.calls.at(-1);
  };
  const agent = { kind: "agent", sid: "s1", mid: "m1" };
  const session = { machine_id: "m1", session_id: "s1", title: "", cwd: "/code", status: "idle", state: "idle" } as Session;
  expect(await draw({})).toEqual([null, undefined]);
  expect(await draw({ session })).toEqual([agent, undefined]);
  expect(await draw({ session: { ...session, manager: "two" }, swarmManager: "two" })).toEqual([agent, "two"]);
  expect(await draw({ assistant: true, swarmManager: "two" })).toEqual([{ kind: "assistant", sid: "s1" }, "two"]);
  await act(async () => root.unmount());
});
