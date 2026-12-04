// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { api } from "./api";
import { useDeclaredResult, useQuickPrompts } from "./extension-declared";
import { EXTENSIONS_CHANGED } from "./extension-prompts";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const state = { conn: "online", features: ["extensions"] };
const handlers = new Map<string, () => void>();
let gate: Promise<void>;
let openGate: () => void;
let host: HTMLDivElement;
let root: Root;

vi.mock("./first-screen-gate", () => ({ afterFirstMessages: () => gate }));
vi.mock("./api", () => ({ api: vi.fn() }));
vi.mock("./store", () => ({
  getState: () => state,
  hubHas: (features: string[], feature: string) => features.includes(feature),
  useStore: (select: (s: typeof state) => unknown) => select(state),
  onHubEvent: (event: string, fn: () => void) => {
    handlers.set(event, fn);
    return () => handlers.delete(event);
  },
}));

function Prompts({ need = false }: { need?: boolean }) {
  useQuickPrompts(need);
  return null;
}

beforeEach(() => {
  gate = new Promise<void>((resolve) => { openGate = resolve; });
  state.features = ["extensions"];
  vi.mocked(api).mockReset().mockResolvedValue({ prompts: [] });
  vi.spyOn(document, "visibilityState", "get").mockReturnValue("visible");
  host = document.createElement("div");
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  vi.restoreAllMocks();
});

it("folds startup refresh hints into one prompts read and keeps later refreshes", async () => {
  const triggers = [
    () => handlers.get("hello")?.(),
    () => window.dispatchEvent(new Event(EXTENSIONS_CHANGED)),
    () => document.dispatchEvent(new Event("visibilitychange")),
  ];
  await act(async () => root.render(<Prompts />));
  expect(api).not.toHaveBeenCalled();
  for (const trigger of triggers) {
    await act(async () => { trigger(); });
    expect(api).not.toHaveBeenCalled();
  }

  await act(async () => openGate());
  expect(api).toHaveBeenCalledExactlyOnceWith("/extensions/-/prompts");
  for (const [index, trigger] of triggers.entries()) {
    await act(async () => { trigger(); });
    expect(api).toHaveBeenCalledTimes(index + 2);
  }
});

it("reads prompts on demand once even if the query closes before first messages", async () => {
  await act(async () => root.render(<Prompts />));
  await act(async () => root.render(<Prompts need />));
  expect(api).toHaveBeenCalledExactlyOnceWith("/extensions/-/prompts");
  await act(async () => root.render(<Prompts />));
  await act(async () => root.render(<Prompts need />));
  await act(async () => openGate());
  expect(api).toHaveBeenCalledTimes(1);
});

it("reads again when re-enabled after an on-demand read", async () => {
  await act(async () => root.render(<Prompts need />));
  state.features = [];
  await act(async () => root.render(<Prompts />));
  state.features = ["extensions"];
  await act(async () => root.render(<Prompts />));
  expect(api).toHaveBeenCalledTimes(2);
  await act(async () => openGate());
  expect(api).toHaveBeenCalledTimes(2);
});

it("still reads other declared lists on mount", async () => {
  function Themes() {
    useDeclaredResult("themes", "themes");
    return null;
  }
  await act(async () => root.render(<Themes />));
  expect(api).toHaveBeenCalledExactlyOnceWith("/extensions/-/themes");
});

it.each(["unmounts", "is disabled"])("discards a waiting prompts read when it %s", async (action) => {
  await act(async () => root.render(<Prompts />));
  if (action === "is disabled") state.features = [];
  await act(async () => root.render(action === "unmounts" ? null : <Prompts />));
  await act(async () => openGate());
  expect(api).not.toHaveBeenCalled();
});

it("keeps the result pending until the first answer", async () => {
  let answer!: (value: { prompts: string[] }) => void;
  vi.mocked(api).mockReturnValueOnce(new Promise((resolve) => { answer = resolve; }));
  function Result() {
    const { loaded, items } = useDeclaredResult<string>("prompts", "prompts", 0, { need: false });
    return loaded ? items.join(", ") : "Loading";
  }
  await act(async () => root.render(<Result />));
  expect(host.textContent).toBe("Loading");
  await act(async () => openGate());
  expect(host.textContent).toBe("Loading");
  await act(async () => answer({ prompts: ["Review"] }));
  expect(host.textContent).toBe("Review");
});
