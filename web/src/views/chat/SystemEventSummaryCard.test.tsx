// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, describe, expect, it, vi } from "vitest";
import { segments } from "../../lib/turns";
import type { Context } from "../../lib/turns";
import type { Item } from "../../lib/types";
import { ContextDetails } from "./ContextDetails";
import { SegmentView } from "./SegmentView";
import SupervisionInput from "./SupervisionInput";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const VALID_ID = "event_0123456789abcdef0123456789abcdef";
const summaryJSON = (overrides: Record<string, unknown> = {}) =>
  JSON.stringify({
    title: "Release verification",
    source: "conv-release",
    status: "relayed",
    excerpt: "All regression checks passed and artifacts are ready.",
    event_id: VALID_ID,
    expand_event: { id: VALID_ID },
    ...overrides,
  });

const mounted: { root: Root; host: HTMLDivElement }[] = [];
afterEach(() => {
  for (const { root, host } of mounted.splice(0)) {
    act(() => root.unmount());
    host.remove();
  }
});

async function mountNode(node: React.ReactNode): Promise<HTMLDivElement> {
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  mounted.push({ root, host });
  await act(async () => {
    root.render(node);
  });
  await act(async () => {
    await vi.dynamicImportSettled();
  });
  return host;
}

describe("SystemEventSummaryCard across chat surfaces", () => {
  it("renders a quiet summary card for relayed source messages without exposing raw JSON or fake expand controls", async () => {
    const item: Item = {
      id: "1#0",
      seq: 1,
      role: "user",
      kind: "text",
      text: summaryJSON({ url: "https://example.com/persona/conv-release" }),
      source: { kind: "conversation", title: "Release lane", conversation_id: "conv-release" },
    };
    const host = await mountNode(
      <>
        {segments([item]).map((seg) => (
          <SegmentView key={seg.id} seg={seg} live={false} mid="m1" sid="s1" expandFold={async () => {}} />
        ))}
      </>,
    );

    expect(host.querySelector("[data-user-bubble]")).toBeNull();
    const card = host.querySelector(`[data-system-event-summary="${VALID_ID}"]`);
    expect(card).not.toBeNull();
    expect(card?.textContent).toContain("Release verification");
    expect(card?.textContent).toContain("conv-release");
    expect(card?.textContent).toContain("All regression checks passed and artifacts are ready.");
    expect(card?.querySelector("[data-system-event-note]")?.textContent).toMatch(/Hub/);
    expect(card?.querySelector("button")).toBeNull();
    expect(card?.querySelector("a")?.getAttribute("href")).toBe("https://example.com/persona/conv-release");
    expect(host.textContent).not.toContain('"expand_event"');
    expect(host.textContent).not.toContain(`"event_id":"${VALID_ID}"`);
  });

  it("renders Quiet conversation relays inside ContextDetails with controlled link handling and blocks unsafe URLs", async () => {
    const onLinkClick = vi.fn((e: React.MouseEvent) => e.preventDefault());
    const resolveLinkHref = vi.fn((url: string) => (url.startsWith("https://") ? `resolved:${url}` : undefined));
    const quietCtx: Context = {
      kind: "context",
      title: "Quiet conversation relays",
      text: [
        "Background updates collected since your last turn:",
        summaryJSON({ title: "Quiet conversation relays", source: "conversations", status: "fyi", url: "https://example.com/relays" }),
        summaryJSON({
          title: "Unsafe link sample",
          source: "conversations",
          status: "fyi",
          url: "javascript:alert(1)",
          event_id: "event_abcdef0123456789abcdef0123456789",
          expand_event: { id: "event_abcdef0123456789abcdef0123456789" },
        }),
      ].join("\n"),
    };

    const host = await mountNode(
      <ContextDetails
        contexts={[quietCtx]}
        linkManager="controlled-mgr"
        resolveLinkHref={resolveLinkHref}
        onLinkClick={onLinkClick}
      />,
    );

    const cards = host.querySelectorAll("[data-system-event-summary]");
    expect(cards).toHaveLength(2);
    expect(host.textContent).toContain("Background updates collected since your last turn:");
    expect(host.textContent).not.toContain('"expand_event"');

    const links = host.querySelectorAll<HTMLAnchorElement>("a");
    expect(links).toHaveLength(1);
    expect(links[0].getAttribute("href")).toBe("resolved:https://example.com/relays");
    act(() => links[0].click());
    expect(onLinkClick).toHaveBeenCalledWith(expect.any(Object), "https://example.com/relays", "Quiet conversation relays", "controlled-mgr");
  });

  it("renders spilled extension event details inside InjectedHint when expanded", async () => {
    const item: Item = {
      id: "2#0",
      seq: 2,
      role: "user",
      kind: "text",
      text: "raw",
      source: { kind: "extension", title: "CI Watcher" },
      injected: {
        kind: "extension_event",
        state: "warning",
        title: "Build failed",
        line: "CI Watcher · Build failed",
        detail: summaryJSON({ title: "CI Build #42", source: "ci-watcher", status: "warning", excerpt: "Step lint failed on web." }),
      },
    };
    const host = await mountNode(
      <>
        {segments([item]).map((seg) => (
          <SegmentView key={seg.id} seg={seg} live={false} mid="m1" sid="s1" expandFold={async () => {}} />
        ))}
      </>,
    );

    const toggle = host.querySelector<HTMLButtonElement>('[data-injected="extension_event"] button[aria-expanded]')!;
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    await act(async () => {
      toggle.click();
    });
    await act(async () => {
      await vi.dynamicImportSettled();
    });

    const card = host.querySelector(`[data-system-event-summary="${VALID_ID}"]`);
    expect(card).not.toBeNull();
    expect(card?.textContent).toContain("CI Build #42");
    expect(card?.textContent).toContain("Step lint failed on web.");
    expect(host.textContent).not.toContain('"expand_event"');
  });

  it("renders spilled supervision updates inside SupervisionInput instead of raw JSON <pre>", async () => {
    const item: Item = {
      id: "3#0",
      seq: 3,
      role: "user",
      kind: "text",
      text: [
        "Supervision update header",
        "",
        summaryJSON({ title: "Nightly task digest", source: "supervision", status: "update", excerpt: "2 tasks completed cleanly." }),
      ].join("\n"),
    };
    const host = await mountNode(<SupervisionInput items={[item]} mid="m1" sid="s1" />);

    expect(host.querySelector("pre")).toBeNull();
    const card = host.querySelector(`[data-system-event-summary="${VALID_ID}"]`);
    expect(card).not.toBeNull();
    expect(card?.textContent).toContain("Nightly task digest");
    expect(card?.textContent).toContain("2 tasks completed cleanly.");
  });

  it("leaves ordinary user JSON bubbles and Markdown fenced json code blocks untouched", async () => {
    const fencedText = ["Reference schema:", "```json", summaryJSON(), "```"].join("\n");
    const unrelatedJSON = '{"status":"ok","items":[1,2,3]}';
    const items: Item[] = [
      { id: "10#0", seq: 10, role: "user", kind: "text", text: summaryJSON(), client_msg_id: "owner-msg-1" },
      { id: "11#0", seq: 11, role: "user", kind: "text", text: fencedText, source: { kind: "conversation", title: "Docs chat" } },
      { id: "12#0", seq: 12, role: "user", kind: "text", text: unrelatedJSON, source: { kind: "conversation", title: "API chat" } },
    ];
    const host = await mountNode(
      <>
        {segments(items).map((seg) => (
          <SegmentView key={seg.id} seg={seg} live={false} mid="m1" sid="s1" expandFold={async () => {}} />
        ))}
      </>,
    );

    expect(host.querySelector("[data-system-event-summary]")).toBeNull();
    const ownerBubble = host.querySelector("[data-user-bubble]");
    expect(ownerBubble?.textContent).toContain('"expand_event"');
    const sourceCards = host.querySelectorAll("[data-message-source]");
    expect(sourceCards).toHaveLength(2);
    expect(sourceCards[0].textContent).toContain('"expand_event"');
    expect(sourceCards[1].textContent).toContain(unrelatedJSON);
  });
});
