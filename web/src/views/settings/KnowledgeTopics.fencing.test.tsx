// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { KnowledgeTopicsSwitch } from "./KnowledgeTopics";

const apiMock = vi.fn();
const navigateMock = vi.fn();

vi.mock("../../lib/api", async (orig) => {
  const actual = await orig<typeof import("../../lib/api")>();
  return { ...actual, api: (...args: unknown[]) => apiMock(...args) };
});

vi.mock("../../lib/router", async (orig) => {
  const actual = await orig<typeof import("../../lib/router")>();
  return { ...actual, navigate: (...args: unknown[]) => navigateMock(...args) };
});

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  await initI18n("en");
  apiMock.mockReset();
  navigateMock.mockReset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  await initI18n("zh-Hans");
});

describe("KnowledgeTopicsSwitch", () => {
  it("renders only the Knowledge map link without a kb_topics toggle or /assistant calls", async () => {
    await act(async () => root.render(<KnowledgeTopicsSwitch manager="mgr-a" />));
    expect(apiMock).not.toHaveBeenCalled();
    expect(host.querySelector('[role="switch"]')).toBeNull();
    expect(host.querySelector('[data-settings-group="knowledge-topics"]')).not.toBeNull();

    const button = host.querySelector<HTMLButtonElement>("button");
    expect(button).not.toBeNull();
    await act(async () => button!.click());
    expect(navigateMock).toHaveBeenCalledWith({ name: "kb", kind: "map" });
  });
});
