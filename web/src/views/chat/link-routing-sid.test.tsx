// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item } from "../../lib/types";

const markdownCalls = vi.hoisted(() => [] as Array<Record<string, unknown>>);

vi.mock("../../ui/MarkdownOnDemand", () => ({
  MarkdownOnDemand: (props: Record<string, unknown>) => {
    markdownCalls.push(props);
    return <div data-markdown-on-demand />;
  },
}));

vi.mock("../../lib/api", async (original) => ({
  ...(await original<typeof import("../../lib/api")>()),
  fullItem: vi.fn(async () => ({ id: "item", text: "full" })),
}));

vi.mock("./FoldedReport", () => ({
  FoldedReport: ({ children }: { children: React.ReactNode }) => <div>{children}</div>,
}));

import { SourceMessage } from "./SourceMessage";
import { NoticeRow } from "./Steps";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

describe("link routing session context reaches markdown in source messages and task steps", () => {
  let host: HTMLDivElement;
  let root: ReturnType<typeof createRoot>;

  beforeEach(() => {
    markdownCalls.length = 0;
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
  });

  it("passes sid to MarkdownOnDemand in a relayed source message", async () => {
    const msg = {
      id: "source#0",
      seq: 1,
      role: "user",
      kind: "text",
      text: "See https://example.com/docs",
      images: [],
      contexts: [],
      source: { kind: "conversation", title: "Build review", conversation_id: "source-c" },
    } as unknown as Parameters<typeof SourceMessage>[0]["msg"];

    await act(async () => {
      root.render(<SourceMessage msg={msg} mid="machine-1" sid="session-1" />);
    });
    await act(async () => {
      await Promise.resolve();
    });

    expect(markdownCalls.length).toBeGreaterThan(0);
    expect(markdownCalls.every((call) => call.mid === "machine-1" && call.sid === "session-1")).toBe(true);
  });

  it("passes sid to MarkdownOnDemand in an agent task step", async () => {
    const item = {
      id: "agent#0",
      seq: 1,
      role: "assistant",
      kind: "agent",
      title: "Agent work",
      task: { kind: "agent", title: "Agent work", detail: "Opened https://example.com/task" },
    } as unknown as Item;

    await act(async () => {
      root.render(<NoticeRow item={item} mid="machine-1" sid="session-1" />);
    });
    await act(async () => {
      host.querySelector<HTMLButtonElement>('button[aria-expanded="false"]')?.click();
    });

    const stepCalls = await vi.waitFor(() => {
      const found = markdownCalls.filter((call) => call.text === "Opened https://example.com/task");
      if (found.length !== 1) throw new Error(`expected one step markdown, got ${found.length}`);
      return found;
    });
    expect(stepCalls[0].sid).toBe("session-1");
  });
});
