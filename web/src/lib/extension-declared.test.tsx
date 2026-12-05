// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { ExtensionThemePicker, ExtensionThemeProvider } from "../ui/ExtensionThemePicker";
import type { ExtensionTheme } from "../ui/extension-theme";
import { api } from "./api";
import { useDeclaredResult, useQuickPrompts } from "./extension-declared";
import { EXTENSIONS_CHANGED } from "./extension-prompts";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const state = { conn: "online", features: ["extensions"] };
const handlers = new Map<string, () => void>();
const themeStorageKey = "persona.extension-theme";
const forest: ExtensionTheme = {
  extension: "example-kit", extension_name: "Example Kit", id: "forest", name: "Forest",
  light: { accent: "#2E7D32" }, dark: { accent: "#81C784" },
};
const forestKey = "example-kit/forest";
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
  localStorage.removeItem(themeStorageKey);
  vi.useRealTimers();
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

it("leaves a skipped catalog unloaded even when the hub is online", async () => {
  function Themes() {
    const { loaded } = useDeclaredResult("themes", "themes", 0, { skip: true });
    return loaded ? "Loaded" : "Waiting";
  }
  await act(async () => root.render(<Themes />));
  expect(host.textContent).toBe("Waiting");
});

async function renderThemes(open = false) {
  await act(async () => root.render(<ExtensionThemeProvider>{open && <ExtensionThemePicker />}</ExtensionThemeProvider>));
  await act(async () => { await vi.dynamicImportSettled(); });
}

it("reads themes only when the picker mounts and applies the selection", async () => {
  vi.mocked(api).mockResolvedValue({ themes: [forest] });
  await renderThemes();
  await act(async () => {
    handlers.get("hello")?.();
    window.dispatchEvent(new Event(EXTENSIONS_CHANGED));
    document.dispatchEvent(new Event("visibilitychange"));
  });
  expect(api).not.toHaveBeenCalled();

  await renderThemes(true);
  expect(api).toHaveBeenCalledExactlyOnceWith("/extensions/-/themes");
  const picker = host.querySelector("select")!;
  expect(picker.options[1]?.textContent).toBe("Forest · Example Kit");
  await act(async () => {
    picker.value = forestKey;
    picker.dispatchEvent(new Event("change", { bubbles: true }));
  });
  expect(localStorage.getItem(themeStorageKey)).toBe(forestKey);
  expect(document.documentElement.style.getPropertyValue("--accent")).toBe(forest.light.accent);
});

it("keeps refreshing a requested theme catalog after the picker closes", async () => {
  vi.mocked(api).mockResolvedValue({ themes: [forest] });
  await renderThemes(true);
  expect(host.querySelector("select")).not.toBeNull();

  vi.mocked(api).mockResolvedValue({ themes: [] });
  await act(async () => { window.dispatchEvent(new Event(EXTENSIONS_CHANGED)); });
  expect(host.querySelector("select")).toBeNull();

  state.features = [];
  await renderThemes(true);
  expect(api).toHaveBeenCalledTimes(2);
  state.features = ["extensions"];
  vi.mocked(api).mockResolvedValue({ themes: [forest] });
  await renderThemes(true);
  expect(host.querySelector("select")?.options[1]?.value).toBe(forestKey);
  expect(api).toHaveBeenCalledTimes(3);

  await renderThemes();
  await act(async () => { window.dispatchEvent(new Event(EXTENSIONS_CHANGED)); });
  expect(api).toHaveBeenCalledTimes(4);
});

it("reads a saved theme at mount and checks availability every 30 seconds", async () => {
  vi.useFakeTimers();
  localStorage.setItem(themeStorageKey, forestKey);
  vi.mocked(api).mockResolvedValue({ themes: [forest] });
  await renderThemes();
  expect(api).toHaveBeenCalledExactlyOnceWith("/extensions/-/themes");
  expect(document.documentElement.style.getPropertyValue("--accent")).toBe(forest.light.accent);

  await act(async () => { await vi.advanceTimersByTimeAsync(29_999); });
  expect(api).toHaveBeenCalledTimes(1);
  await act(async () => { await vi.advanceTimersByTimeAsync(1); });
  expect(api).toHaveBeenCalledTimes(2);
});

it("keeps a saved theme until the catalog answers that it is gone", async () => {
  let answer!: (value: { themes: ExtensionTheme[] }) => void;
  vi.mocked(api).mockReturnValueOnce(new Promise((resolve) => { answer = resolve; }));
  localStorage.setItem(themeStorageKey, forestKey);
  await renderThemes();
  expect(localStorage.getItem(themeStorageKey)).toBe(forestKey);

  await act(async () => answer({ themes: [] }));
  expect(localStorage.getItem(themeStorageKey)).toBeNull();
});
