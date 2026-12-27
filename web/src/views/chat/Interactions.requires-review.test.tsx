// @vitest-environment jsdom
// A manager-marked `requires_review` tone proposal (#44271): the quick paths only open the card, but once the full
// card is on screen its own Allow / Deny buttons still resolve it as before.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setConfirmationEnabled } from "../../lib/approval-confirmation";
import { loadPages } from "../../lib/lazy-page";
import { getState } from "../../lib/store";
import type { Interaction, Session } from "../../lib/types";
import { resetChatTapGuardForTest } from "./card-tap-guard";
import { InteractionCard } from "./Interactions";

const calls = vi.hoisted(() => ({ bodies: [] as Record<string, unknown>[] }));

vi.mock("../../lib/ops", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/ops")>()),
  apiOp: vi.fn(async (_path: string, init: { json: Record<string, unknown> }) => {
    calls.bodies.push(init.json);
    return {};
  }),
}));

await loadPages();
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const proposal = (extra: Partial<Interaction> = {}): Interaction => ({
  id: "ix_tone_proposal_1",
  machine_id: "m",
  session_id: "s",
  kind: "permission",
  tool_name: "persona_settings",
  decision_class: "outward",
  summary: "New tone card “Calm release” with every rule and example the owner approves.",
  no_hand_back: true,
  requires_review: true,
  ...extra,
});

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  calls.bodies.length = 0;
  resetChatTapGuardForTest();
  setConfirmationEnabled(false);
  const ix = proposal();
  Object.assign(getState(), {
    interactions: [ix],
    answered: {},
    sessions: { m: [{ machine_id: "m", session_id: "s", capabilities: { approve: true } } as Session] },
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setConfirmationEnabled(true);
});

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

const action = (name: "allow" | "deny") => host.querySelector<HTMLButtonElement>(`[data-permission-action="${name}"]`)!;

describe("a requires_review card on its full approval card (#44271)", () => {
  it("shows the complete proposal and still allows it from the card", async () => {
    act(() => root.render(<InteractionCard ix={proposal()} />));
    await flush();

    expect(host.textContent).toContain("Calm release");
    const allow = action("allow");
    expect(allow).not.toBeNull();
    expect(allow.disabled).toBe(false);

    act(() => allow.click());
    await flush();
    expect(calls.bodies).toEqual([{ allow: true }]);
  });

  it("still denies it from the card", async () => {
    act(() => root.render(<InteractionCard ix={proposal()} />));
    await flush();

    const deny = action("deny");
    expect(deny).not.toBeNull();
    expect(deny.disabled).toBe(false);
    act(() => deny.click());
    await flush();
    expect(calls.bodies).toHaveLength(1);
    expect(calls.bodies[0]?.allow).toBe(false);
  });

  it("works the same when only the mirrored card field carries the flag", async () => {
    const mirrored = proposal({ requires_review: undefined, card: { requires_review: true } });
    act(() => root.render(<InteractionCard ix={mirrored} />));
    await flush();
    expect(action("allow").disabled).toBe(false);
    act(() => action("allow").click());
    await flush();
    expect(calls.bodies).toEqual([{ allow: true }]);
  });
});
