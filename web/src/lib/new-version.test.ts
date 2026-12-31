// @vitest-environment jsdom
// An open page picks up a new web build (#4331): the shell's entry script tells the build; the page reloads by itself
// only when nothing would be lost, else it says so once and reloads at the next quiet moment.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  appTooOldCoordinator, CHECK_GAP_MS, hasDraft, hasOverlay, hasVerifiedSavedDraft, holdReload, isNewBuild,
  KEEP_SHELL_MESSAGE, mayReload, newVersionChecker, PREPARE_MAX_MS, prepareShell, QUIET_MS, reloadForNewVersion, reloadHeld,
  runningEntry, shellEntry, shellFingerprint, SHELL_CHECK_MAX_MS, type Calm,
} from "./new-version";
import { KEEP_SHELL_MESSAGE as WORKER_KEEP_SHELL_MESSAGE } from "./sw-shell";

const shell = (entry: string, css = "styles-CCCC.css") =>
  `<!doctype html><html><head><base href="/"><script type="module" crossorigin src="./assets/${entry}"></script><link rel="modulepreload" crossorigin href="./assets/react-AAAA.js"><link rel="stylesheet" href="./assets/${css}"></head><body><div id="root"></div></body></html>`;

describe("the shell's build", () => {
  it("is the entry script it loads", () => {
    expect(shellEntry(shell("index-B1.js"))).toBe("/assets/index-B1.js");
    expect(shellEntry('<script src="/x.js"></script><script type=module src="/assets/index-Z.js"></script>')).toBe("/assets/index-Z.js");
  });

  it("is unknown for a page that is not the app's (a sign-in page) or a dev server", () => {
    expect(shellEntry("<html><body><form>Sign in</form></body></html>")).toBeNull();
    expect(shellEntry('<script type="module" src="/src/main.tsx"></script>')).toBeNull();
  });

  it("is new only when both sides are known and differ", () => {
    expect(isNewBuild("/assets/index-A.js", "/assets/index-B.js")).toBe(true);
    expect(isNewBuild("/assets/index-A.js", "/assets/index-A.js")).toBe(false);
    expect(isNewBuild("/assets/index-A.js", null)).toBe(false);
    expect(isNewBuild(null, "/assets/index-B.js")).toBe(false);
  });

  it("this page runs is read from its own module script", () => {
    document.head.innerHTML = '<script type="module" crossorigin src="./assets/index-RUN.js"></script>';
    expect(runningEntry(document)).toBe("/assets/index-RUN.js");
    document.head.innerHTML = "";
  });
});

describe("whether the page may reload itself", () => {
  const calm = (o: Partial<Calm> = {}): Calm => ({ hidden: false, draft: false, overlay: false, quietMs: QUIET_MS, ...o });
  it("yes when left alone or in the background", () => {
    expect(mayReload(calm())).toBe(true);
    expect(mayReload(calm({ hidden: true, quietMs: 0 }))).toBe(true);
  });
  it("not while in use, with a draft or with a dialog open, even in the background", () => {
    expect(mayReload(calm({ quietMs: QUIET_MS - 1 }))).toBe(false);
    expect(mayReload(calm({ draft: true }))).toBe(false);
    expect(mayReload(calm({ draft: true, hidden: true }))).toBe(false);
    expect(mayReload(calm({ overlay: true, hidden: true }))).toBe(false);
    // #22594: something live a reload would end (a meeting recording) holds it, however idle the page looks
    expect(mayReload(calm({ held: "录音结束后再加载", hidden: true }))).toBe(false);
  });
});

describe("the page's drafts and dialogs", () => {
  it("a text field with something typed is a draft; an empty one, focused or not, is none", () => {
    document.body.innerHTML = '<textarea id="c"></textarea><input id="s" type="search">';
    const c = document.getElementById("c") as HTMLTextAreaElement;
    c.focus();
    expect(hasDraft(document)).toBe(false);
    c.value = "half a sentence";
    expect(hasDraft(document)).toBe(true);
    c.value = "";
    (document.getElementById("s") as HTMLInputElement).value = "query";
    expect(hasDraft(document)).toBe(true);
    document.body.innerHTML = '<div contenteditable="true">note</div>';
    expect(hasDraft(document)).toBe(true);
    document.body.innerHTML = '<input type="checkbox" checked><input type="text" readonly value="x">';
    expect(hasDraft(document)).toBe(false);
  });

  it("a dialog or a menu counts as open", () => {
    document.body.innerHTML = "<main></main>";
    expect(hasOverlay(document)).toBe(false);
    document.body.innerHTML = '<div role="dialog" aria-modal="true"></div>';
    expect(hasOverlay(document)).toBe(true);
    document.body.innerHTML = '<div role="menu"></div>';
    expect(hasOverlay(document)).toBe(true);
    document.body.innerHTML = "";
  });
});

describe("the checker", () => {
  function setup(o: {
    served?: string | Error | Promise<string>;
    calm?: Partial<Calm>;
    prepare?: () => Promise<unknown>;
    gate?: (calm: Calm, reload: () => void) => void;
  } = {}) {
    const log: string[] = [];
    let now = 1_000_000;
    let served: string | Error | Promise<string> = o.served ?? shell("index-A.js");
    let calm: Calm = { hidden: false, draft: false, overlay: false, quietMs: QUIET_MS, ...o.calm };
    const gate = o.gate;
    const c = newVersionChecker({
      running: () => "/assets/index-A.js",
      fetchShell: async () => {
        log.push("fetch");
        if (served instanceof Error) throw served;
        return served;
      },
      prepare: o.prepare,
      gate,
      calm: () => calm,
      reload: () => log.push("reload"),
      notify: (reloadNow, held) => {
        log.push(held ? `notify: ${held}` : "notify");
        reloadLater = reloadNow;
      },
      now: () => now,
    });
    let reloadLater: (() => void) | undefined;
    return {
      c,
      gate,
      log,
      serve: (s: string | Error | Promise<string>) => (served = s),
      setCalm: (x: Partial<Calm>) => (calm = { ...calm, ...x }),
      wait: (ms: number) => (now += ms),
      click: () => reloadLater?.(),
    };
  }

  const flush = () => new Promise((r) => setTimeout(r, 0));

  describe("waiting for the hub's lists to recover before an automatic reload", () => {
    it("passes the reload action to the gate while calm and does not reload itself", async () => {
      const gate = vi.fn();
      const t = setup({ served: shell("index-B.js"), gate });
      await t.c.check(true);
      expect(gate).toHaveBeenCalled();
      const [calm, reload] = gate.mock.calls[0];
      expect(calm).toMatchObject({ hidden: false, draft: false });
      expect(typeof reload).toBe("function");
      expect(t.log).toEqual(["fetch", "notify"]);
    });

    it("consults the gate while busy and notifies once", async () => {
      const gate = vi.fn();
      const t = setup({ served: shell("index-B.js"), calm: { draft: true }, gate });
      await t.c.check(true);
      t.c.tick();
      expect(gate).toHaveBeenCalled();
      expect(t.log).toEqual(["fetch", "notify"]);
    });

    it("the notice button reloads immediately even though the busy tick consulted the gate", async () => {
      const gate = vi.fn();
      const t = setup({ served: shell("index-B.js"), calm: { overlay: true }, gate });
      await t.c.check(true);
      expect(t.log).toEqual(["fetch", "notify"]);
      const callsBeforeClick = gate.mock.calls.length;
      t.click();
      expect(t.log).toEqual(["fetch", "notify", "reload"]);
      expect(gate.mock.calls.length).toBe(callsBeforeClick);
    });

    it("re-checks calm when the gate's async callback fires after the page became busy", async () => {
      const heldCallbacks: Array<() => void> = [];
      const gate = vi.fn((_calm: Calm, reload: () => void) => {
        heldCallbacks.push(reload);
      });
      const t = setup({ served: shell("index-B.js"), gate });
      await t.c.check(true);
      expect(gate).toHaveBeenCalledTimes(1);
      // The probe is still in flight when the user starts typing.
      t.setCalm({ draft: true });
      t.c.tick();
      expect(t.log).toEqual(["fetch", "notify"]);
      // The probe resolves ready while the page is busy: the callback must re-check calm and not reload.
      heldCallbacks[0]();
      expect(t.log).toEqual(["fetch", "notify"]);
      // Idle again: the next tick consults the gate with a fresh callback, which then reloads.
      t.setCalm({ draft: false });
      t.c.tick();
      expect(gate).toHaveBeenCalledTimes(3);
      heldCallbacks[2]();
      expect(t.log).toEqual(["fetch", "notify", "reload"]);
    });

    it("reloads directly when no gate is supplied", async () => {
      const t = setup({ served: shell("index-B.js") });
      await t.c.check(true);
      expect(t.log).toEqual(["fetch", "reload"]);
    });
  });

  it("while something live holds it, says so in the holder's words and reloads once it is let go (#22594)", async () => {
    const t = setup({ served: shell("index-B.js"), calm: { held: "录音结束后再加载", hidden: true } });
    await t.c.check(true);
    t.c.tick();
    expect(t.log).toEqual(["fetch", "notify: 录音结束后再加载"]);
    t.setCalm({ held: undefined });
    t.c.tick();
    await flush();
    expect(t.log).toEqual(["fetch", "notify: 录音结束后再加载", "reload"]);
  });

  it("does nothing while the hub serves the same build", async () => {
    const t = setup();
    await t.c.check(true);
    expect(t.log).toEqual(["fetch"]);
    expect(t.c.waiting()).toBe(false);
  });

  it("reloads at once when a new build is served and the page is idle", async () => {
    const t = setup({ served: shell("index-B.js") });
    await t.c.check(true);
    await flush();
    expect(t.log).toEqual(["fetch", "reload"]);
  });

  it("over a draft says so once instead, then reloads when the draft is gone and the page is quiet", async () => {
    const t = setup({ served: shell("index-B.js"), calm: { draft: true } });
    await t.c.check(true);
    t.c.tick();
    await t.c.check(true);
    expect(t.log).toEqual(["fetch", "notify"]);
    t.setCalm({ draft: false, quietMs: 1_000 });
    t.c.tick();
    expect(t.log).toEqual(["fetch", "notify"]);
    t.setCalm({ quietMs: QUIET_MS });
    t.c.tick();
    t.c.tick();
    await flush();
    expect(t.log).toEqual(["fetch", "notify", "reload"]);
  });

  it("notices a build that changed only its stylesheet, against the shell first served for this page's own build", async () => {
    const t = setup();
    await t.c.check(true);
    expect(t.c.waiting()).toBe(false);
    t.serve(shell("index-A.js", "styles-NEW.css"));
    await t.c.check(true);
    await flush();
    expect(t.log).toEqual(["fetch", "fetch", "reload"]);
    expect(shellFingerprint(shell("index-A.js"))).toBe("/assets/index-A.js /assets/react-AAAA.js /assets/styles-CCCC.css");
    expect(shellFingerprint("<html>sign in</html>")).toBe("");
  });

  it("reloads from the notice's button whenever the user wants", async () => {
    const t = setup({ served: shell("index-B.js"), calm: { overlay: true } });
    await t.c.check(true);
    t.click();
    expect(t.log).toEqual(["fetch", "notify", "reload"]);
  });

  it("asks again only after a gap unless forced, and keeps quiet when the hub can't be reached or answers with another page", async () => {
    const t = setup({ served: new Error("offline") });
    await t.c.check();
    await t.c.check();
    expect(t.log).toEqual(["fetch"]);
    t.wait(CHECK_GAP_MS);
    t.serve("<html>sign in</html>");
    await t.c.check();
    await t.c.check(true);
    expect(t.log).toEqual(["fetch", "fetch", "fetch"]);
    expect(t.c.waiting()).toBe(false);
  });

  it("waits for overlapping shell checks before reporting the reload state", async () => {
    let answer!: (html: string) => void;
    const t = setup();
    const initial = t.c.check(true);
    t.serve(new Promise<string>((resolve) => { answer = resolve; }));
    const reconnect = t.c.check(true);
    const checked = vi.fn();
    const wait = t.c.whenChecked()!.then(() => checked(t.c.waiting()));
    await initial;
    expect(checked).not.toHaveBeenCalled();
    answer(shell("index-B.js"));
    await reconnect;
    await wait;
    expect(checked).toHaveBeenCalledWith(true);
    expect(t.c.whenChecked()).toBeUndefined();
  });

  it("drops the late answer of an overtaken check, but still waits for it to end", async () => {
    let answer!: (html: string) => void;
    const t = setup({ served: new Promise<string>((resolve) => { answer = resolve; }) });
    const initial = t.c.check(true);
    t.serve(shell("index-A.js"));
    const reconnect = t.c.check(true);
    const checked = vi.fn();
    const wait = t.c.whenChecked()!.then(() => checked(t.c.waiting()));
    await reconnect;
    await flush();
    expect(checked).not.toHaveBeenCalled();
    answer(shell("index-B.js"));
    await initial;
    await wait;
    expect(checked).toHaveBeenCalledWith(false);
    expect(t.log).toEqual(["fetch", "fetch"]); // no notice and no reload from it
    expect(t.c.whenChecked()).toBeUndefined();
  });

  it("releases a waiter when a stalled shell read is aborted at the deadline", async () => {
    vi.useFakeTimers();
    try {
      const fetchShell = vi.fn((signal: AbortSignal) => new Promise<string>((_, reject) => {
        signal.addEventListener("abort", () => reject(signal.reason), { once: true });
      }));
      const reload = vi.fn();
      const notify = vi.fn();
      const checker = newVersionChecker({
        running: () => "/assets/index-A.js", fetchShell,
        calm: () => ({ hidden: true, draft: false, overlay: false, quietMs: 0 }),
        now: Date.now, reload, notify,
      });
      const check = checker.check(true);
      const finished = vi.fn();
      const wait = checker.whenChecked()!.then(finished);
      await vi.advanceTimersByTimeAsync(SHELL_CHECK_MAX_MS - 1);
      expect(finished).not.toHaveBeenCalled();
      await vi.advanceTimersByTimeAsync(1);
      await check;
      await wait;
      expect(fetchShell.mock.calls[0][0].aborted).toBe(true);
      expect(checker.waiting()).toBe(false);
      expect(reload).not.toHaveBeenCalled();
      expect(notify).not.toHaveBeenCalled();
    } finally {
      vi.useRealTimers();
    }
  });

  it("keeps owing the refresh through failed checks and once the reload has started, so release notes stay unread", async () => {
    const t = setup({ served: shell("index-B.js"), gate: vi.fn() });
    await t.c.check(true);
    expect(t.c.waiting()).toBe(true);
    t.serve(new Error("the server is restarting"));
    await t.c.check(true);
    expect(t.c.waiting()).toBe(true);
    t.click();
    expect(t.log.at(-1)).toBe("reload");
    expect(t.c.waiting()).toBe(true); // the page is about to go
  });

  describe("preparing a new build", () => {
    beforeEach(() => vi.useFakeTimers());
    afterEach(() => {
      vi.useRealTimers();
      vi.unstubAllGlobals();
    });

    function pendingPreparation() {
      let finish!: () => void;
      const pending = new Promise<void>((resolve) => { finish = resolve; });
      return { prepare: vi.fn(() => pending), finish };
    }

    it("clears the old shell before a notice click reloads, even while preparation is pending", async () => {
      const { prepare, finish } = pendingPreparation();
      const t = setup({ served: shell("index-B.js"), calm: { draft: true }, prepare });
      let release!: () => void;
      const remove = vi.fn(() => new Promise<void>((resolve) => { release = resolve; }));
      vi.stubGlobal("caches", { delete: remove });
      await t.c.check(true);
      t.click();
      t.click();
      expect(remove).toHaveBeenCalledExactlyOnceWith("persona-shell-v2");
      expect(t.log).toEqual(["fetch", "notify"]);
      release();
      await vi.advanceTimersByTimeAsync(0);
      expect(t.log).toEqual(["fetch", "notify", "reload"]);
      finish();
      await vi.advanceTimersByTimeAsync(0);
      expect(t.log).toEqual(["fetch", "notify", "reload"]);
    });

    it("keeps the prepared shell for an automatic reload", async () => {
      const remove = vi.fn();
      vi.stubGlobal("caches", { delete: remove });
      const t = setup({ served: shell("index-B.js"), prepare: async () => {} });
      await t.c.check(true);
      await vi.advanceTimersByTimeAsync(0);
      expect(t.log).toEqual(["fetch", "reload"]);
      expect(remove).not.toHaveBeenCalled();
    });

    it("waits quietly for preparation before reloading an idle page once", async () => {
      const { prepare, finish } = pendingPreparation();
      const t = setup({ served: shell("index-B.js"), prepare });
      await t.c.check(true);
      t.c.tick();
      expect(t.log).toEqual(["fetch"]);
      finish();
      await vi.advanceTimersByTimeAsync(0);
      expect(t.log).toEqual(["fetch", "reload"]);
      await vi.advanceTimersByTimeAsync(PREPARE_MAX_MS);
      expect(t.log).toEqual(["fetch", "reload"]);
    });

    it("reloads at the preparation deadline when preparation never finishes", async () => {
      const { prepare } = pendingPreparation();
      const t = setup({ served: shell("index-B.js"), prepare });
      await t.c.check(true);
      await vi.advanceTimersByTimeAsync(PREPARE_MAX_MS - 1);
      expect(t.log).toEqual(["fetch"]);
      await vi.advanceTimersByTimeAsync(1);
      expect(t.log).toEqual(["fetch", "reload"]);
    });

    it("reloads when preparation rejects", async () => {
      const t = setup({ served: shell("index-B.js"), prepare: vi.fn().mockRejectedValue(new Error("unavailable")) });
      await t.c.check(true);
      await vi.advanceTimersByTimeAsync(0);
      expect(t.log).toEqual(["fetch", "reload"]);
    });

    it("shows the notice over a draft and reloads on click while preparation is pending", async () => {
      const { prepare, finish } = pendingPreparation();
      const t = setup({ served: shell("index-B.js"), calm: { draft: true }, prepare });
      await t.c.check(true);
      expect(t.log).toEqual(["fetch", "notify"]);
      t.click();
      expect(t.log).toEqual(["fetch", "notify", "reload"]);
      finish();
      await vi.advanceTimersByTimeAsync(0);
      expect(t.log).toEqual(["fetch", "notify", "reload"]);
    });

    it("prepares only once across repeated and overlapping forced checks", async () => {
      const { prepare } = pendingPreparation();
      const t = setup({ served: shell("index-B.js"), prepare });
      await Promise.all([t.c.check(true), t.c.check(true)]);
      await t.c.check(true);
      await t.c.check(true);
      expect(prepare).toHaveBeenCalledTimes(1);
    });

    it("prepares a new build that changed only its stylesheet", async () => {
      const { prepare } = pendingPreparation();
      const t = setup({ prepare });
      await t.c.check(true);
      expect(prepare).not.toHaveBeenCalled();
      t.serve(shell("index-A.js", "styles-NEW.css"));
      await t.c.check(true);
      expect(prepare).toHaveBeenCalledTimes(1);
      expect(t.log).toEqual(["fetch", "fetch"]);
    });
  });
});

describe("asking the service worker to prepare the shell", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("uses the same message type as the worker", () => {
    expect(KEEP_SHELL_MESSAGE).toBe(WORKER_KEEP_SHELL_MESSAGE);
  });

  it("ends immediately without a service worker", async () => {
    vi.stubGlobal("navigator", {});
    await expect(prepareShell()).resolves.toBeUndefined();
  });

  it("asks the active worker after checking for an update and ends on any reply", async () => {
    const postMessage = vi.fn((_message: unknown, _ports: MessagePort[]) => {});
    const update = vi.fn().mockImplementation(async () => {
      registration.active = { postMessage };
      throw new Error("offline");
    });
    const registration = { update, active: null as { postMessage: typeof postMessage } | null };
    const getRegistration = vi.fn().mockResolvedValue(registration);
    vi.stubGlobal("navigator", { serviceWorker: { getRegistration } });
    const prepared = vi.fn();
    const pending = prepareShell().then(prepared);
    await vi.waitFor(() => expect(postMessage).toHaveBeenCalledTimes(1));
    expect(getRegistration).toHaveBeenCalledOnce();
    expect(update).toHaveBeenCalledBefore(postMessage);
    const [[message, ports]] = postMessage.mock.calls;
    expect(message).toEqual({ type: "persona.keep-shell" });
    expect(ports).toHaveLength(1);
    expect(ports[0]).toBeInstanceOf(MessagePort);
    expect(prepared).not.toHaveBeenCalled();
    ports[0].postMessage({ ok: false });
    await pending;
    expect(prepared).toHaveBeenCalledOnce();
  });

  it("reloadForNewVersion nudges the service worker (bounded) and clears stale shell cache before reloading", async () => {
    const deleted: string[] = [];
    const update = vi.fn().mockResolvedValue(undefined);
    vi.stubGlobal("caches", { delete: async (name: string) => { deleted.push(name); return true; } });
    vi.stubGlobal("navigator", { serviceWorker: { getRegistration: vi.fn().mockResolvedValue({ update }) } });
    const reload = vi.fn();

    reloadForNewVersion("/assets/index-OLD.js", reload);
    await vi.waitFor(() => expect(reload).toHaveBeenCalledOnce());
    expect(update).toHaveBeenCalled();
    expect(deleted).toEqual(["persona-shell-v2"]);
  });
});

// #22594: a meeting recorded in the page holds its reloads; the toast says why in the holder's words.
describe("holding the reload", () => {
  it("is the newest hold's words until each is let go", () => {
    expect(reloadHeld()).toBeUndefined();
    const a = holdReload(() => "a");
    const b = holdReload(() => "b");
    expect(reloadHeld()).toBe("b");
    b();
    expect(reloadHeld()).toBe("a");
    a();
    expect(reloadHeld()).toBeUndefined();
  });
});

describe("old-tab app_too_old draft protection", () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
    sessionStorage.clear();
    document.head.innerHTML = "";
    document.body.innerHTML = "";
  });

  function rejectedPage(entry: string) {
    document.head.innerHTML = `<script type="module" src="./assets/${entry}"></script>`;
    const reload = vi.fn();
    const notify = vi.fn();
    const guard = appTooOldCoordinator({
      calm: () => ({ hidden: true, draft: false, overlay: false, quietMs: 0 }),
      draftSaved: () => false,
      reload, notify,
    });
    guard.trigger();
    return { ...guard, reload, notify };
  }

  it("limits automatic recovery across pages of the same build and leaves manual reload available", () => {
    vi.useFakeTimers();
    expect(rejectedPage("index-A.js").reload).toHaveBeenCalledOnce();
    vi.advanceTimersByTime(QUIET_MS + 1);
    const repeated = rejectedPage("index-A.js");
    expect(repeated.notify).toHaveBeenCalledOnce();
    expect(repeated.pending()).toBe(true);
    vi.advanceTimersByTime(6 * 60_000);
    repeated.tick();
    repeated.trigger();
    expect(repeated.reload).not.toHaveBeenCalled();
    repeated.notify.mock.calls[0][0]();
    expect(repeated.reload).toHaveBeenCalledOnce();
    expect(rejectedPage("index-A.js").reload).toHaveBeenCalledOnce();
    expect(rejectedPage("index-B.js").reload).toHaveBeenCalledOnce();
  });

  it("offers a manual reload when the tab cannot persist a reload marker", () => {
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new Error("storage blocked"); });
    const page = rejectedPage("index-A.js");
    expect(page.reload).not.toHaveBeenCalled();
    expect(page.notify).toHaveBeenCalledOnce();
  });

  function fakeStorage(entries: Record<string, string>) {
    const map = new Map(Object.entries(entries));
    return {
      get length() { return map.size; },
      key: (i: number) => [...map.keys()][i] ?? null,
      getItem: (k: string) => map.get(k) ?? null,
    };
  }

  it("promises a saved draft only when every non-empty editable field is verified in persistent draft storage", () => {
    document.body.innerHTML = '<textarea id="composer">unsent reply</textarea>';
    expect(hasVerifiedSavedDraft(document, null)).toBe(false);
    expect(hasVerifiedSavedDraft(document, fakeStorage({ "other.key": "unsent reply" }))).toBe(false);
    expect(hasVerifiedSavedDraft(document, fakeStorage({ "persona.draft:assistant": "different text" }))).toBe(false);
    expect(hasVerifiedSavedDraft(document, fakeStorage({ "persona.draft:assistant": "unsent reply" }))).toBe(true);

    // A second unpersisted text field prevents claiming all unsent text is saved.
    document.body.innerHTML = '<textarea id="composer">unsent reply</textarea><input type="text" value="unsaved note">';
    expect(hasVerifiedSavedDraft(document, fakeStorage({ "persona.draft:assistant": "unsent reply" }))).toBe(false);
    expect(hasVerifiedSavedDraft(document, fakeStorage({
      "persona.draft:assistant": "unsent reply",
      "draft:notes": "unsaved note",
    }))).toBe(true);
  });

  it("reuses mayReload() so active editors, drafts, overlays, and holds are never force-reloaded", () => {
    const log: string[] = [];
    let calm: Calm = { hidden: false, draft: true, overlay: false, quietMs: 0 };
    let saved = true;
    let reloadNow: (() => void) | undefined;
    const coord = appTooOldCoordinator({
      calm: () => calm,
      draftSaved: () => saved,
      reload: () => log.push("reload"),
      notify: (reload, info) => {
        reloadNow = reload;
        log.push(`notify:saved=${info.draftSaved}:held=${info.held ?? ""}`);
      },
    });

    coord.trigger();
    coord.tick();
    expect(log).toEqual(["notify:saved=true:held="]);

    // Clearing the draft while still active still waits for quietMs >= QUIET_MS.
    calm = { ...calm, draft: false, quietMs: QUIET_MS - 1 };
    coord.tick();
    expect(log).toEqual(["notify:saved=true:held="]);

    // Once quiet and clear, reloads automatically once.
    calm = { ...calm, quietMs: QUIET_MS };
    coord.tick();
    coord.tick();
    expect(log).toEqual(["notify:saved=true:held=", "reload"]);

    // Explicit click on a held/unverified draft reloads immediately when the user chooses.
    const log2: string[] = [];
    saved = false;
    calm = { hidden: false, draft: true, overlay: false, quietMs: 0, held: "Recording in progress" };
    const coord2 = appTooOldCoordinator({
      calm: () => calm,
      draftSaved: () => saved,
      reload: () => log2.push("reload"),
      notify: (reload, info) => {
        reloadNow = reload;
        log2.push(`notify:saved=${info.draftSaved}:held=${info.held ?? ""}`);
      },
    });
    coord2.trigger();
    expect(log2).toEqual(["notify:saved=false:held=Recording in progress"]);
    reloadNow?.();
    expect(log2).toEqual(["notify:saved=false:held=Recording in progress", "reload"]);
  });
});
