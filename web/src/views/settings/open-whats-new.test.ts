// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import early from "../../i18n/early-namespaces.json";
import startup from "../../i18n/startup-namespaces.json";
import { startupMatcher } from "../../i18n/startup-keys";
import messages from "../../i18n/locales/en/whats-new.json";
import { noteClientCompatRefusal, resetClientCompatRefusal } from "../../lib/api";
import * as version from "../../lib/new-version";
import { idleImports } from "../../startup-preload";
import type { Changelog } from "./hub-changelog";
import { checkForWhatsNew, openLatestWhatsNew, startWhatsNew, type ChangelogOpening } from "./open-whats-new";

const mock = vi.hoisted(() => ({
  load: vi.fn(),
  preload: vi.fn<() => Promise<unknown>>(),
  show: vi.fn<(request: ChangelogOpening) => void>(),
  preference: { enabled: true },
  hub: { features: ["hub_changelog"], readOnlySession: false },
  ready: true,
  onSocket: vi.fn<(check: (connected: boolean) => void) => void>(),
  whenFirstMessages: vi.fn<(run: () => void) => void>(),
}));
vi.mock("../../i18n", () => ({ currentLanguage: () => "ja", i18nRest: () => undefined }));
vi.mock("../../lib/store", () => ({
  appSocketReady: () => mock.ready,
  getState: () => mock.hub,
  onAppSocket: mock.onSocket,
}));
vi.mock("../../lib/first-screen-gate", () => ({ whenFirstMessages: mock.whenFirstMessages }));
vi.mock("./hub-changelog", () => ({
  HUB_CHANGELOG_FEATURE: "hub_changelog",
  loadChangelog: mock.load,
  autoPopupPreference: () => mock.preference,
}));
vi.mock("./WhatsNewOverlay", () => ({ preloadWhatsNewDialog: mock.preload, showWhatsNew: mock.show }));

const key = "persona.whats-new.seen:";
const previous = "a".repeat(40);
const head = "b".repeat(40);
const changelog: Changelog = {
  head_sha: head, since_sha: previous, locale: "ja", has_user_facing_changes: true,
  summary_status: "fallback", summary_pending: false, truncated: false,
  changes: [{ kind: "feature", title: "Search chats" }], highlights: [], auto_popup_enabled: true,
};
const seed = () => localStorage.setItem(key, JSON.stringify({ head: previous }));
const probe = (signal = new AbortController().signal) => checkForWhatsNew(signal);

beforeEach(() => {
  vi.clearAllMocks();
  localStorage.clear();
  mock.hub.features = ["hub_changelog"];
  mock.hub.readOnlySession = false;
  mock.ready = true;
  mock.preference.enabled = true;
  mock.load.mockReset().mockResolvedValue(changelog);
  mock.preload.mockReset().mockResolvedValue(undefined);
  mock.show.mockReset();
  mock.whenFirstMessages.mockImplementation((run) => run());
});

afterEach(() => {
  vi.restoreAllMocks();
  resetClientCompatRefusal();
  document.body.innerHTML = "";
});

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((done) => { resolve = done; });
  return { promise, resolve };
}

function shell(entry: string) {
  return `<script type="module" src="./assets/${entry}"></script>`;
}

function watchWebBuild(fetchShell: () => Promise<string>, prepare?: () => Promise<unknown>) {
  const reload = vi.fn();
  const notify = vi.fn();
  const checker = version.newVersionChecker({
    running: () => "/assets/current.js", fetchShell, prepare,
    calm: () => ({ hidden: true, draft: false, overlay: version.hasOverlay(document), quietMs: 0 }),
    now: Date.now, reload, notify,
  });
  const pendingCheck = vi.spyOn(version, "pendingShellCheck").mockImplementation(checker.whenChecked);
  vi.spyOn(version, "webReloadPending").mockImplementation(checker.waiting);
  mock.show.mockImplementation(() => {
    document.body.innerHTML = '<div role="dialog" aria-modal="true"></div>';
  });
  return { checker, reload, notify, pendingCheck };
}

it("keeps the dialog and all its words out of the first screen, early catalog and idle preloads", () => {
  const read = (file: string) => readFileSync(new URL(file, import.meta.url), "utf8");
  expect(read("./WhatsNewOverlay.tsx")).toContain('lazyPage(() => import("./WhatsNewDialog")');
  expect(read("./open-whats-new.ts")).toContain('import("./WhatsNewOverlay")');
  expect(idleImports(read("./WhatsNewOverlay.tsx"))).toEqual([]);
  expect(read("../../App.tsx")).not.toContain("whats-new");
  for (const word of Object.keys(messages)) {
    expect(startupMatcher(startup)(`whats-new.${word}`)).toBe(false);
    expect(startupMatcher(early)(`whats-new.${word}`)).toBe(false);
  }
});

it("leaves the tab free to reload and preserves the seen head when a Web build is waiting", async () => {
  seed();
  const preparation = deferred<void>();
  const web = watchWebBuild(async () => shell("next.js"), () => preparation.promise);
  await web.checker.check(true);
  await probe();
  expect(mock.load).not.toHaveBeenCalled();
  expect(mock.show).not.toHaveBeenCalled();
  expect(localStorage.getItem(key)).toBe(JSON.stringify({ head: previous }));
  preparation.resolve();
  await vi.waitFor(() => expect(web.reload).toHaveBeenCalledOnce());
  expect(web.notify).not.toHaveBeenCalled();
});

it.each([
  { entry: "next.js", opens: false },
  { entry: "current.js", opens: true },
])("waits for the reconnect's shell check before opening (served entry: $entry)", async ({ entry, opens }) => {
  seed();
  const response = deferred<string>();
  const web = watchWebBuild(() => response.promise);
  const checking = web.checker.check(true);
  const complete = vi.fn();
  const opening = probe().then(complete);
  await vi.waitFor(() => expect(web.pendingCheck).toHaveBeenCalledOnce());
  expect(mock.load).toHaveBeenCalledOnce();
  expect(mock.show).not.toHaveBeenCalled();
  expect(complete).not.toHaveBeenCalled();
  response.resolve(shell(entry));
  await checking;
  await opening;
  expect(mock.show).toHaveBeenCalledTimes(opens ? 1 : 0);
  expect(web.reload).toHaveBeenCalledTimes(opens ? 0 : 1);
  expect(web.notify).not.toHaveBeenCalled();
  expect(localStorage.getItem(key)).toBe(JSON.stringify({ head: previous }));
});

it("still opens when the shell check fails during a Hub upgrade", async () => {
  seed();
  const web = watchWebBuild(async () => { throw new Error("shell unavailable"); });
  const checking = web.checker.check(true);
  await probe();
  await checking;
  expect(mock.show).toHaveBeenCalledOnce();
});

it("cancels an automatic open if a new Web build is detected while the dialog loads", async () => {
  seed();
  const dialog = deferred<void>();
  const shellResponse = deferred<string>();
  mock.preload.mockReturnValueOnce(dialog.promise);
  const web = watchWebBuild(() => shellResponse.promise);
  const opening = probe();
  await vi.waitFor(() => expect(mock.preload).toHaveBeenCalledOnce());
  const checking = web.checker.check(true);
  dialog.resolve();
  await vi.waitFor(() => expect(web.pendingCheck).toHaveBeenCalledTimes(2));
  expect(mock.show).not.toHaveBeenCalled();
  shellResponse.resolve(shell("next.js"));
  await checking;
  await opening;
  expect(mock.show).not.toHaveBeenCalled();
  expect(localStorage.getItem(key)).toBe(JSON.stringify({ head: previous }));
});

it("defers automatic notes on app_too_old, even when they would only write the seen head", async () => {
  const release = version.holdReload(() => "Recording in progress");
  const onAppTooOld = vi.fn();
  const stop = version.startCompatGuard({ onAppTooOld });
  try {
    noteClientCompatRefusal("app_too_old");
    expect(onAppTooOld).toHaveBeenCalledOnce();
    await probe();
    expect(mock.show).not.toHaveBeenCalled();
    expect(localStorage.getItem(key)).toBeNull();
  } finally {
    stop();
    release();
  }
});

it("cancels the automatic dialog if app_too_old arrives during its lazy load", async () => {
  seed();
  const release = version.holdReload(() => "Recording in progress");
  const stop = version.startCompatGuard({ onAppTooOld: vi.fn() });
  try {
    mock.preload.mockImplementationOnce(async () => noteClientCompatRefusal("app_too_old"));
    await probe();
    expect(mock.preload).toHaveBeenCalledOnce();
    expect(mock.show).not.toHaveBeenCalled();
    expect(localStorage.getItem(key)).toBe(JSON.stringify({ head: previous }));
  } finally {
    stop();
    release();
  }
});

it("preserves the seen head if a refresh is queued before an automatic dialog is dismissed", async () => {
  seed();
  const web = watchWebBuild(async () => shell("next.js"));
  await probe();
  expect(mock.show).toHaveBeenCalledOnce();
  await web.checker.check(true);
  mock.show.mock.lastCall![0].onDismiss(changelog);
  expect(localStorage.getItem(key)).toBe(JSON.stringify({ head: previous }));
});

it("keeps the manual Settings entry available while the Web build waits", async () => {
  seed();
  const web = watchWebBuild(async () => shell("next.js"));
  await web.checker.check(true);
  await openLatestWhatsNew();
  expect(mock.show).toHaveBeenCalledOnce();
  expect(mock.show.mock.lastCall![0]).toMatchObject({ lang: "ja", initial: undefined });
});

it("seeds a fresh browser quietly even when the Hub has changes and auto-popup is on", async () => {
  await probe();
  expect(mock.load).toHaveBeenCalledWith(undefined, "ja", expect.any(AbortSignal), true);
  expect(mock.show).not.toHaveBeenCalled();
  expect(JSON.parse(localStorage.getItem(key)!)).toEqual({ head });
});

it("opens for an upgrade and records the head on dismissal, preserving its window for manual viewing", async () => {
  seed();
  await probe();
  expect(mock.load).toHaveBeenCalledWith(previous, "ja", expect.any(AbortSignal), true);
  expect(mock.show).toHaveBeenCalledTimes(1);
  const request = mock.show.mock.lastCall![0];
  expect(request).toMatchObject({ since: previous, lang: "ja", initial: changelog });
  expect(JSON.parse(localStorage.getItem(key)!).head).toBe(previous);
  request.onDismiss(changelog);
  expect(JSON.parse(localStorage.getItem(key)!)).toEqual({ head, since: previous });
  await probe();
  expect(mock.show).toHaveBeenCalledTimes(1);
  mock.preference.enabled = false;
  await openLatestWhatsNew();
  expect(mock.show.mock.lastCall![0]).toMatchObject({ since: previous, lang: "ja" });
  expect(mock.show.mock.lastCall![0].initial).toBeUndefined();
});

it.each([{ auto_popup_enabled: false }, { has_user_facing_changes: false }])(
  "silently records a new head when the Hub says to skip it (%j)",
  async (override) => {
    seed();
    mock.load.mockResolvedValue({ ...changelog, ...override });
    await probe();
    expect(mock.show).not.toHaveBeenCalled();
    expect(JSON.parse(localStorage.getItem(key)!).head).toBe(head);
  },
);

it("respects an opt-out saved while the changelog read is in flight", async () => {
  seed();
  mock.load.mockImplementationOnce(async () => {
    mock.preference.enabled = false;
    return changelog;
  });
  await probe();
  expect(mock.show).not.toHaveBeenCalled();
});

it.each([new Error("offline"), { status: 404 }])("keeps the seen head after an unavailable Hub (%j)", async (error) => {
  seed();
  mock.load.mockRejectedValue(error);
  await expect(probe()).resolves.toBeUndefined();
  expect(mock.show).not.toHaveBeenCalled();
  expect(JSON.parse(localStorage.getItem(key)!).head).toBe(previous);
});

it("ignores an unstamped build and a response from a superseded connection", async () => {
  seed();
  mock.load.mockResolvedValueOnce({ ...changelog, head_sha: "" });
  await probe();
  const controller = new AbortController();
  mock.load.mockImplementationOnce(async () => { controller.abort(); return changelog; });
  await probe(controller.signal);
  expect(mock.show).not.toHaveBeenCalled();
  expect(JSON.parse(localStorage.getItem(key)!).head).toBe(previous);
});

it("waits for the first-screen work and an authenticated hello that supports changelog", async () => {
  mock.ready = false;
  mock.hub.features = [];
  mock.whenFirstMessages.mockImplementation(() => {});
  startWhatsNew();
  const connected = mock.onSocket.mock.lastCall![0];
  connected(true);
  mock.hub.features = ["hub_changelog"];
  mock.hub.readOnlySession = true;
  connected(true);
  expect(mock.whenFirstMessages).not.toHaveBeenCalled();
  mock.hub.readOnlySession = false;
  connected(true);
  expect(mock.load).not.toHaveBeenCalled();
  mock.whenFirstMessages.mock.lastCall![0]();
  await vi.waitFor(() => expect(mock.load).toHaveBeenCalledTimes(1));
});
