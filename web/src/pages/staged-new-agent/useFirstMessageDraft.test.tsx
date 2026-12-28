// @vitest-environment jsdom
// The two moments the page's own tests can't see (#41717): the first frame of a forward never shows the old draft, and the
// draft is back in place although the page is gone as soon as the forward is sent.
import { act } from "react";
import { createRoot } from "react-dom/client";
import { expect, it } from "vitest";
import type { ContextRef } from "../../lib/links";
import type { NewAgentPreset } from "../../lib/new-agent";
import { storeFirstMessageDraft, useFirstMessageDraft } from "./useFirstMessageDraft";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

it("keeps an old draft out of a forward from the first frame, and in place once the forward has gone", () => {
  storeFirstMessageDraft("Old draft");
  const frames: string[] = [];
  let draft!: ReturnType<typeof useFirstMessageDraft>;
  function Box({ preset }: { preset: NewAgentPreset }) {
    draft = useFirstMessageDraft(preset);
    frames.push(draft.prompt);
    return null;
  }
  const root = createRoot(document.createElement("div"));
  act(() => root.render(<Box preset={{ forwards: [{ kind: "forward" } as ContextRef] }} />));
  act(() => draft.type("Start from this"));
  expect(frames).not.toContain("Old draft");
  expect(localStorage.getItem("draft:new-agent")).toBe("Old draft\n\nStart from this");
  act(() => {
    draft.clearSent(draft.revision.current);
    root.unmount();
  });
  expect(localStorage.getItem("draft:new-agent")).toBe("Old draft");
});
