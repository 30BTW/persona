// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { readConversation } from "../../lib/extension-conversation";
import { closePanel, getPanel, useSidePanelHost } from "../../lib/panel";
import { useExtensionConversation } from "./use-extension-conversation";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const intent = readConversation({ conversation: { scope: "list", object_ref: "obj_aaaa" } })!;

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => closePanel());
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
});

describe("useExtensionConversation", () => {
  it("does not advertise panel support when manager is missing, even while hosted", () => {
    let opener: ReturnType<typeof useExtensionConversation>;
    function Probe({ hosted, manager }: { hosted: boolean; manager?: string }) {
      if (hosted) return <HostedProbe manager={manager} />;
      opener = useExtensionConversation(manager, "example", "main", "page", true);
      return null;
    }
    function HostedProbe({ manager }: { manager?: string }) {
      useSidePanelHost();
      opener = useExtensionConversation(manager, "example", "main", "page", true);
      return null;
    }

    act(() => root.render(<Probe hosted manager={undefined} />));
    expect(opener).toBeUndefined();

    act(() => root.render(<Probe hosted manager="" />));
    expect(opener).toBeUndefined();

    act(() => root.render(<Probe hosted={false} manager="mgr-1" />));
    expect(opener).toBeUndefined();

    act(() => root.render(<Probe hosted manager="mgr-1" />));
    expect(typeof opener).toBe("function");

    act(() => opener!(intent));
    expect(getPanel()).toMatchObject({
      kind: "extension-conversation",
      conversation: { origin: { manager: "mgr-1", extension: "example", ui: "main" }, intent },
    });
  });

  it("omits conversation_presentations on HTTP renders until a manager is known", async () => {
    const requests: unknown[] = [];
    vi.stubGlobal("fetch", async (_url: string, init: RequestInit) => {
      const body = JSON.parse(String(init.body));
      requests.push(body.context);
      return Response.json({ view: { sections: [] } });
    });
    const { renderUI } = await import("../../lib/extension-ui");
    let advertised = false;
    function Probe({ manager }: { manager?: string }) {
      useSidePanelHost();
      advertised = Boolean(useExtensionConversation(manager, "example", "lists", "page", true));
      return null;
    }
    try {
      act(() => root.render(<Probe manager={undefined} />));
      expect(advertised).toBe(false);
      await renderUI("example", "lists", advertised ? { conversationPanel: true } : undefined);

      act(() => root.render(<Probe manager="mgr-1" />));
      expect(advertised).toBe(true);
      await renderUI("example", "lists", advertised ? { conversationPanel: true } : undefined);

      expect(requests[0]).not.toHaveProperty("conversation_presentations");
      expect(requests[1]).toMatchObject({ conversation_presentations: ["panel"] });
    } finally {
      vi.unstubAllGlobals();
    }
  });
});
