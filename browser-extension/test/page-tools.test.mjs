import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";
import { readState } from "../lib/storage.js";

const read = path => readFileSync(new URL("../" + path, import.meta.url), "utf8");
const scripts = JSON.parse(read("manifest.json")).content_scripts[0].js;

// Run the actual classic scripts in manifest order. Record page interactions
// at the DOM boundary, without depending on the layout of either shadow tree.
async function page(data = {}, getSettings = readState) {
  const handlers = new Map(), messages = [], requests = [];
  const listeners = {
    addEventListener(type, fn) {
      if (!handlers.has(type)) handlers.set(type, new Set());
      handlers.get(type).add(fn);
    },
    removeEventListener(type, fn) { handlers.get(type)?.delete(fn); },
  };
  const fire = (type, event) => handlers.get(type)?.forEach(fn => fn(event));
  const area = { get: async () => data };
  const hosts = new Set();
  const document = {
    ...listeners,
    documentElement: {
      appendChild(el) { hosts.add(el); },
      contains(el) { return hosts.has(el); },
    },
    querySelectorAll() { return []; },
    querySelector() { return null; },
    createElement() {
      return {
        ownerDocument: document,
        style: {},
        addEventListener() {}, setAttribute() {}, append() {}, appendChild() {},
        querySelector() { return null; },
        attachShadow() { return document.createElement(); },
        remove() { hosts.delete(this); },
      };
    },
  };
  let changed, selectionReads = 0;
  const world = vm.createContext({
    ...listeners, document, URL, location: { href: "https://article.example.com/" },
    getSelection() { selectionReads++; return null; },
    clearTimeout() {}, setTimeout(fn) { fn(); },
    chrome: {
      runtime: {
        id: "test",
        onMessage: { addListener(fn) { messages.push(fn); } },
        sendMessage({ type }, callback) {
          requests.push(type);
          if (type === "persona.getSettings") return getSettings(area).then(callback);
          if (type === "persona.getCommandBindings") callback({ ok: true, commands: [] });
        },
      },
      storage: { onChanged: { addListener(fn) { changed = fn; } } },
    },
  });
  world.window = world;
  for (const path of scripts) vm.runInContext(read(path), world, { filename: path });
  await new Promise(setImmediate);
  return {
    hosts, requests, runtime: world.chrome.runtime,
    message(type) {
      let result;
      for (const listener of messages) listener({ type }, { id: "test" }, res => { result = res; });
      return result;
    },
    async set(key, value) {
      if (value === undefined) delete data[key];
      else data[key] = value;
      changed({ [key]: { newValue: value } }, "local");
      await new Promise(setImmediate);
    },
    select() {
      const before = selectionReads;
      fire("mouseup", { composedPath: () => [] });
      return selectionReads > before;
    },
    key(key) {
      let intercepted = false;
      fire("keydown", {
        isTrusted: true, key, ctrlKey: true, shiftKey: true,
        preventDefault() { intercepted = true; }, stopPropagation() {},
      });
      return intercepted;
    },
  };
}

test("a clean page leaves text and shortcuts alone but accepts an explicit popup request", async () => {
  const p = await page();
  assert.equal(p.select(), false);
  assert.equal(p.key("e"), false);
  assert.equal(p.key("p"), false);
  assert.equal(p.message("persona.startAnnotationFromPopup").reason, "disabled");
  assert.equal(p.message("persona.openPopover").ok, false);
  assert.equal(p.message("persona.commentSelection").reason, "no-selection");
  assert.equal(p.hosts.size, 0);
  assert.deepEqual(p.requests, ["persona.getSettings"]);
});

test("selection, menu and shortcuts opt in independently and reset on removal", async () => {
  const p = await page({ "persona.showSelectionButton": true });
  assert.equal(p.select(), true);
  await p.set("persona.showSelectionButton", undefined);
  assert.equal(p.select(), false);
  await p.set("persona.contextMenusEnabled", true);
  assert.equal(p.message("persona.openPopover").reason, "no-selection");
  assert.equal(p.select(), false);
  await p.set("persona.inPageHotkeys", true);
  assert.equal(p.key("p"), true);
  assert.ok(p.requests.includes("persona.toggleEnabled"));
  assert.equal(p.key("e"), false);
  await p.set("persona.inPageHotkeys", undefined);
  assert.equal(p.key("p"), false);
  assert.equal(p.hosts.size, 0);
});

test("a stale tab handles a rejected toggle without changing the selection preference", async () => {
  const p = await page({ "persona.inPageHotkeys": true });
  p.runtime.sendMessage = () => Promise.reject(new Error("Extension context invalidated"));
  assert.equal(p.key("p"), true);
  await new Promise(setImmediate);
  assert.equal(p.select(), false);
});

test("picker requires its own opt-in, stops on removal and obeys site rules", async () => {
  const p = await page({ "persona.annotateEnabled": true });
  assert.equal(p.message("persona.startAnnotation").ok, false);
  assert.equal(p.message("persona.startAnnotationFromPopup").ok, true);
  assert.equal([...p.hosts][0].id, "persona-annotation-host");
  await p.set("persona.annotateEnabled", undefined);
  assert.equal(p.hosts.size, 0);
  await p.set("persona.inPageHotkeys", true);
  await p.set("persona.annotateEnabled", true);
  assert.equal(p.key("e"), true);
  assert.equal(p.hosts.size, 1);
  await p.set("persona.urlRulesList", "article.example.com");
  assert.equal(p.hosts.size, 0);
  assert.equal(p.key("e"), false);
  assert.equal(p.message("persona.startAnnotationFromPopup").reason, "url-blocked");
  assert.equal(p.message("persona.commentSelection").reason, "url-blocked");
  assert.equal(p.hosts.size, 0);
});

test("a cached pre-update worker cannot present implicit defaults as saved choices", async () => {
  const p = await page({}, async () => ({
    showSelectionButton: true, annotateEnabled: true, inPageHotkeys: true,
    urlRulesMode: "blacklist", urlRules: "", hubUrl: "",
  }));
  assert.equal(p.select(), false);
  assert.equal(p.key("e"), false);
  assert.equal(p.message("persona.startAnnotationFromPopup").ok, false);
  assert.equal(p.hosts.size, 0);
});

test("a late settings reply cannot re-enable injection after all page tools are turned off", async () => {
  const first = Promise.withResolvers();
  let reads = 0;
  const p = await page({}, area => reads++ ? readState(area) : first.promise);
  const keys = ["showSelectionButton", "inPageHotkeys", "annotateEnabled", "contextMenusEnabled"];
  for (const key of keys) await p.set("persona." + key, true);
  assert.equal(p.select(), true);
  assert.equal(p.key("e"), true);
  assert.equal(p.hosts.size, 1);
  for (const key of keys) await p.set("persona." + key, false);
  const before = p.requests.length;
  first.resolve(Object.fromEntries(keys.map(k => [k, true])));
  await new Promise(setImmediate);
  assert.equal(p.select(), false);
  assert.equal(p.key("e"), false);
  assert.equal(p.key("p"), false);
  for (const type of ["persona.startAnnotation", "persona.startAnnotationFromPopup", "persona.openPopover"]) {
    assert.equal(p.message(type).reason, "disabled");
  }
  assert.equal(p.message("persona.unregistered"), undefined);
  assert.equal(p.message("persona.commentSelection").reason, "no-selection");
  assert.equal(p.requests.length, before);
  assert.equal(p.hosts.size, 0);
});

async function popoverPage(data = {}, options = {}) {
  const docHandlers = new Map(), messages = [], requests = [];
  const listeners = {
    addEventListener(type, fn) {
      if (!docHandlers.has(type)) docHandlers.set(type, new Set());
      docHandlers.get(type).add(fn);
    },
    removeEventListener(type, fn) { docHandlers.get(type)?.delete(fn); },
  };
  const area = { get: async () => data };
  const hosts = new Set();
  const makeEl = (tag = "div") => {
    const elHandlers = new Map();
    const childrenBySelector = new Map();
    const el = {
      tagName: tag.toUpperCase(),
      nodeType: 1,
      style: { setProperty() {}, removeProperty() {} },
      classList: { add() {}, remove() {}, toggle() {}, contains() { return false; } },
      className: "",
      type: "",
      hidden: false,
      disabled: false,
      value: "",
      textContent: "",
      title: "",
      placeholder: "",
      innerHTML: "",
      attributes: new Map(),
      addEventListener(type, fn) {
        if (!elHandlers.has(type)) elHandlers.set(type, new Set());
        elHandlers.get(type).add(fn);
      },
      removeEventListener(type, fn) { elHandlers.get(type)?.delete(fn); },
      dispatch(type, event = {}) {
        elHandlers.get(type)?.forEach(fn => fn({
          preventDefault() {},
          stopPropagation() {},
          ...event,
        }));
      },
      setAttribute(k, v) { this.attributes.set(k, String(v)); },
      getAttribute(k) { return this.attributes.get(k) ?? null; },
      removeAttribute(k) { this.attributes.delete(k); },
      closest() { return null; },
      contains() { return false; },
      append() {},
      appendChild() {},
      replaceChildren() {},
      focus() {},
      querySelector(sel) {
        if (!childrenBySelector.has(sel)) childrenBySelector.set(sel, makeEl());
        return childrenBySelector.get(sel);
      },
      querySelectorAll() { return []; },
      attachShadow() {
        const shadowRoot = makeEl("shadow");
        shadowRoot.ownerDocument = document;
        this.shadowRoot = shadowRoot;
        return shadowRoot;
      },
      remove() { hosts.delete(this); },
    };
    return el;
  };
  const created = [];
  const document = {
    ...listeners,
    title: "Test Article",
    hidden: false,
    documentElement: {
      clientHeight: 768,
      append(el) { hosts.add(el); },
      appendChild(el) { hosts.add(el); },
      contains(el) { return hosts.has(el); },
    },
    querySelectorAll() { return []; },
    querySelector() { return null; },
    createElement(tag) {
      const el = makeEl(tag);
      el.ownerDocument = document;
      created.push(el);
      return el;
    },
  };
  let changed;
  let preparePending = null;
  let disablePending = null;
  const world = vm.createContext({
    ...listeners,
    document,
    URL,
    Node: { ELEMENT_NODE: 1 },
    innerWidth: 1024,
    innerHeight: 768,
    location: { href: "https://article.example.com/" },
    requestAnimationFrame(fn) { fn(); },
    getSelection() {
      return {
        isCollapsed: false,
        rangeCount: 1,
        anchorNode: { nodeType: 3, parentElement: { closest: () => null } },
        focusNode: { nodeType: 3, parentElement: { closest: () => null } },
        toString: () => "Selected passage",
        getRangeAt: () => ({
          getBoundingClientRect: () => ({ left: 10, top: 20, bottom: 40, width: 100, height: 20 }),
          cloneRange() { return this; },
        }),
      };
    },
    clearTimeout() {},
    setTimeout() { return 1; },
    chrome: {
      i18n: { getMessage: key => key, getUILanguage: () => "en" },
      runtime: {
        id: "test",
        onMessage: { addListener(fn) { messages.push(fn); } },
        sendMessage(msg, callback) {
          requests.push(msg);
          if (msg.type === "persona.getSettings") return readState(area).then(callback);
          if (msg.type === "persona.getCommandBindings") return callback?.({ ok: true, commands: [] });
          if (msg.type === "persona.disableOnSite") {
            if (options.throwOnDisableSite) throw new Error("Extension context invalidated");
            if (options.deferDisableSite) {
              disablePending = Promise.withResolvers();
              disablePending.promise.then(res => callback?.(res));
              return;
            }
            return callback?.({ ok: true, mode: "blacklist", rulesText: "article.example.com" });
          }
          if (msg.type === "persona.prepareComment") {
            preparePending = Promise.withResolvers();
            return preparePending.promise;
          }
          return Promise.resolve({ ok: false });
        },
      },
      storage: { onChanged: { addListener(fn) { changed = fn; } } },
    },
  });
  world.window = world;
  world.document.defaultView = world;
  for (const path of scripts) vm.runInContext(read(path), world, { filename: path });
  await new Promise(setImmediate);
  return {
    requests,
    world,
    hosts,
    popover() { return created.find(el => el.className === "popover"); },
    open(msg = { type: "persona.commentSelection" }) {
      let result;
      for (const listener of messages) listener(msg, { id: "test" }, res => { result = res; });
      return result;
    },
    async set(key, value) {
      if (value === undefined) delete data[key];
      else data[key] = value;
      changed({ [key]: { newValue: value } }, "local");
      await new Promise(setImmediate);
    },
    resolvePrepare(value) { preparePending?.resolve(value); },
    resolveDisableSite(value) { disablePending?.resolve(value); },
  };
}

test("site-disable button resets when popover reopens and blocks untrusted or mid-send clicks", async () => {
  const p = await popoverPage();
  assert.equal(p.open().ok, true);
  const popover = p.popover();
  const disableBtn = popover.querySelector(".site-disable-btn");
  const sendBtn = popover.querySelector(".send-btn");

  // Untrusted click from host page must not disable the site.
  disableBtn.dispatch("click", { isTrusted: false });
  await new Promise(setImmediate);
  assert.equal(p.requests.filter(r => r.type === "persona.disableOnSite").length, 0);
  assert.equal(popover.hidden, false);

  // Trusted click disables the site and closes the popover.
  disableBtn.dispatch("click", { isTrusted: true });
  await new Promise(setImmediate);
  assert.equal(p.requests.filter(r => r.type === "persona.disableOnSite").length, 1);
  assert.equal(popover.hidden, true);

  // Removing the site rule and reopening the popover on the same tab must re-enable the button.
  await p.set("persona.urlRulesList", "");
  assert.equal(p.open().ok, true);
  assert.equal(disableBtn.disabled, false);

  // While a send is in flight, site-disable must be disabled and ignore clicks.
  sendBtn.dispatch("click", { isTrusted: true });
  assert.equal(disableBtn.disabled, true);
  disableBtn.dispatch("click", { isTrusted: true });
  await new Promise(setImmediate);
  assert.equal(p.requests.filter(r => r.type === "persona.disableOnSite").length, 1);
  assert.equal(popover.hidden, false);

  // After a failed send settles, site-disable is usable again.
  p.resolvePrepare({ ok: false, error: "Temporary failure" });
  await new Promise(setImmediate);
  await new Promise(setImmediate);
  assert.equal(disableBtn.disabled, false);
});

test("selection comment popover ignores IME composition Escape and Cmd+Enter", async () => {
  const p = await popoverPage();
  assert.equal(p.open().ok, true);
  const popover = p.popover();
  const commentInput = popover.querySelector(".comment-input");

  let prevented = false;
  commentInput.dispatch("keydown", { isTrusted: true, isComposing: true, key: "Escape", preventDefault() { prevented = true; } });
  commentInput.dispatch("keydown", { isTrusted: true, keyCode: 229, key: "Escape", preventDefault() { prevented = true; } });
  assert.equal(popover.hidden, false, "IME Escape must not close the comment popover");
  assert.equal(prevented, false);

  commentInput.dispatch("keydown", { isTrusted: true, isComposing: true, metaKey: true, key: "Enter", preventDefault() { prevented = true; } });
  await new Promise(setImmediate);
  assert.equal(p.requests.filter(r => r.type === "persona.prepareComment").length, 0, "IME Cmd+Enter must not submit");

  // Non-composing Escape still closes the popover.
  commentInput.dispatch("keydown", { isTrusted: true, isComposing: false, key: "Escape", preventDefault() { prevented = true; } });
  assert.equal(popover.hidden, true);
  assert.equal(prevented, true);
});

test("in-flight comment send blocks pick-element dismissal and popover re-open, and recovers from unexpected send errors", async () => {
  const p = await popoverPage({
    "persona.annotateEnabled": true,
    "persona.contextMenusEnabled": true,
  });
  assert.equal(p.open().ok, true);
  const popover = p.popover();
  const pickBtn = popover.querySelector(".pick-element-btn");
  const sendBtn = popover.querySelector(".send-btn");
  const cancelBtn = popover.querySelector(".cancel-btn");
  const commentInput = popover.querySelector(".comment-input");
  const errorBox = popover.querySelector(".error-box");

  commentInput.value = "do not lose me";
  sendBtn.dispatch("click", { isTrusted: true });

  // Header pick-element button must be disabled and ignore clicks while sending.
  assert.equal(pickBtn.disabled, true, "pick-element-btn must be disabled while comment send is in flight");
  pickBtn.dispatch("click", { isTrusted: true });
  assert.equal(popover.hidden, false, "pick-element-btn must not close popover while sending");
  assert.equal([...p.hosts].some(el => el.id === "persona-annotation-host"), false, "pick-element-btn must not launch annotation mode while sending");

  // Incoming popup/menu popover-open messages must not clobber an in-flight send.
  const fromPopup = p.open({ type: "persona.commentSelection" });
  assert.equal(fromPopup.ok, false);
  assert.equal(fromPopup.reason, "busy");
  const fromMenu = p.open({ type: "persona.openPopover", selectionText: "Other quote" });
  assert.equal(fromMenu.ok, false);
  assert.equal(fromMenu.reason, "busy");
  assert.equal(commentInput.value, "do not lose me", "re-open messages must not wipe comment input mid-send");

  // After a failed send settles, pick-element-btn re-enables.
  p.resolvePrepare({ ok: false, error: "Temporary failure" });
  await new Promise(setImmediate);
  await new Promise(setImmediate);
  assert.equal(pickBtn.disabled, false, "pick-element-btn must re-enable after send settles");

  // An unexpected rejection inside submitComment must recover UI controls rather than wedging sending=true.
  const origDest = p.world.PersonaDrafts.destination;
  p.world.PersonaDrafts.destination = () => { throw new Error("unexpected runtime error"); };
  try {
    sendBtn.dispatch("click", { isTrusted: true });
    await new Promise(setImmediate);
    await new Promise(setImmediate);
  } finally {
    p.world.PersonaDrafts.destination = origDest;
  }
  assert.equal(sendBtn.disabled, false, "sendBtn must recover after unexpected send error");
  assert.equal(cancelBtn.disabled, false, "cancelBtn must recover after unexpected send error");
  assert.equal(pickBtn.disabled, false, "pickBtn must recover after unexpected send error");
  assert.equal(errorBox.hidden, false);
  assert.equal(errorBox.textContent, "unexpected runtime error");
});

test("in-flight site-disable blocks concurrent send, draft, pick, dismiss, and re-open, and restores locked retry state on failure", async () => {
  const p = await popoverPage(
    { "persona.annotateEnabled": true, "persona.contextMenusEnabled": true },
    { deferDisableSite: true },
  );
  assert.equal(p.open().ok, true);
  const popover = p.popover();
  const disableBtn = popover.querySelector(".site-disable-btn");
  const sendBtn = popover.querySelector(".send-btn");
  const cancelBtn = popover.querySelector(".cancel-btn");
  const pickBtn = popover.querySelector(".pick-element-btn");
  const draftBtn = popover.querySelector(".draft-btn");
  const commentInput = popover.querySelector(".comment-input");

  // Trigger an in-flight site-disable request.
  disableBtn.dispatch("click", { isTrusted: true });
  assert.equal(p.requests.filter(r => r.type === "persona.disableOnSite").length, 1);
  assert.equal(sendBtn.disabled, true, "sendBtn must be disabled while site-disable is in flight");
  assert.equal(cancelBtn.disabled, true, "cancelBtn must be disabled while site-disable is in flight");
  assert.equal(pickBtn.disabled, true, "pickBtn must be disabled while site-disable is in flight");
  assert.equal(draftBtn.disabled, true, "draftBtn must be disabled while site-disable is in flight");
  assert.equal(commentInput.disabled, true, "commentInput must be disabled while site-disable is in flight");

  // Concurrent send click, Cmd+Enter, Escape, and re-open must all be ignored/rejected.
  sendBtn.dispatch("click", { isTrusted: true });
  commentInput.dispatch("keydown", { isTrusted: true, metaKey: true, key: "Enter" });
  commentInput.dispatch("keydown", { isTrusted: true, key: "Escape" });
  assert.equal(p.requests.filter(r => r.type === "persona.prepareComment").length, 0,
    "must not start a comment send while site-disable is in flight");
  assert.equal(popover.hidden, false, "must not dismiss popover while site-disable is in flight");
  assert.equal(p.open({ type: "persona.commentSelection" }).reason, "busy");

  // If site-disable fails, controls restore cleanly so the user can still send or dismiss.
  p.resolveDisableSite({ ok: false });
  await new Promise(setImmediate);
  await new Promise(setImmediate);
  assert.equal(popover.hidden, false);
  assert.equal(disableBtn.disabled, false);
  assert.equal(sendBtn.disabled, false);
  assert.equal(cancelBtn.disabled, false);
  assert.equal(pickBtn.disabled, false);
  assert.equal(draftBtn.disabled, false);
  assert.equal(commentInput.disabled, false);

  // If sendMessage throws synchronously (extension context invalidated), recover without unhandled rejection.
  let unhandled;
  const onUnhandled = (reason) => { unhandled = reason; };
  process.on("unhandledRejection", onUnhandled);
  try {
    const p2 = await popoverPage({}, { throwOnDisableSite: true });
    assert.equal(p2.open().ok, true);
    const pop2 = p2.popover();
    pop2.querySelector(".site-disable-btn").dispatch("click", { isTrusted: true });
    await new Promise(setImmediate);
    await new Promise(setImmediate);
    assert.equal(unhandled, undefined, "synchronous sendMessage throw must not leak unhandledRejection");
    assert.equal(pop2.querySelector(".send-btn").disabled, false);
    assert.equal(pop2.querySelector(".site-disable-btn").disabled, false);
  } finally {
    process.off("unhandledRejection", onUnhandled);
  }
});

test("seeded interleaving: site-disable and comment send remain mutually exclusive and preserve retry locks", async () => {
  for (let seed = 1; seed <= 32; seed++) {
    let state = (seed * 2654435761) >>> 0;
    const rand = () => {
      state = (Math.imul(state, 1664525) + 1013904223) >>> 0;
      return state;
    };
    const p = await popoverPage(
      { "persona.annotateEnabled": true, "persona.contextMenusEnabled": true },
      { deferDisableSite: true },
    );
    assert.equal(p.open().ok, true);
    const popover = p.popover();
    const disableBtn = popover.querySelector(".site-disable-btn");
    const sendBtn = popover.querySelector(".send-btn");
    const commentInput = popover.querySelector(".comment-input");

    let sendInFlight = false;
    let disableInFlight = false;
    let sendsStarted = 0;
    let disablesStarted = 0;

    for (let step = 0; step < 12; step++) {
      if (popover.hidden) {
        await p.set("persona.urlRulesList", "");
        assert.equal(p.open().ok, true);
      }
      const op = rand() % 5;
      if (op === 0) {
        disableBtn.dispatch("click", { isTrusted: true });
        const nowDisables = p.requests.filter(r => r.type === "persona.disableOnSite").length;
        if (nowDisables > disablesStarted) {
          assert.equal(sendInFlight, false, `seed=${seed} step=${step}: disable started while send in flight`);
          disablesStarted = nowDisables;
          disableInFlight = true;
        }
      } else if (op === 1) {
        if ((rand() & 1) === 0) sendBtn.dispatch("click", { isTrusted: true });
        else commentInput.dispatch("keydown", { isTrusted: true, metaKey: true, key: "Enter" });
        const nowSends = p.requests.filter(r => r.type === "persona.prepareComment").length;
        if (nowSends > sendsStarted) {
          assert.equal(disableInFlight, false, `seed=${seed} step=${step}: send started while disable in flight`);
          sendsStarted = nowSends;
          sendInFlight = true;
        }
      } else if (op === 2 && disableInFlight) {
        const ok = (rand() % 3) === 0;
        p.resolveDisableSite(ok ? { ok: true, mode: "blacklist", rulesText: "article.example.com" } : { ok: false });
        disableInFlight = false;
        await new Promise(setImmediate);
        await new Promise(setImmediate);
      } else if (op === 3 && sendInFlight) {
        p.resolvePrepare({ ok: false, error: "Temporary failure" });
        sendInFlight = false;
        await new Promise(setImmediate);
        await new Promise(setImmediate);
      } else if (op === 4) {
        commentInput.dispatch("keydown", { isTrusted: true, key: "Escape" });
        if (sendInFlight || disableInFlight) {
          assert.equal(popover.hidden, false, `seed=${seed} step=${step}: Escape dismissed busy popover`);
        }
      }
    }
    if (disableInFlight) p.resolveDisableSite({ ok: false });
    if (sendInFlight) p.resolvePrepare({ ok: false, error: "done" });
    await new Promise(setImmediate);
  }
});

test("SPA navigation and pagehide hide floating button, close idle popover, stop annotation on blocked routes, and preserve Retry-locked popover", async () => {
  const navListeners = new Map();
  const winListeners = new Map();
  const docHandlers = new Map();
  const messages = [];
  const data = {
    "persona.showSelectionButton": true,
    "persona.annotateEnabled": true,
    "persona.contextMenusEnabled": true,
    "persona.urlRulesMode": "blacklist",
    "persona.urlRulesList": "article.example.com/private/*",
  };
  const area = { get: async () => data };
  const hosts = new Set();
  const created = [];
  const makeEl = (tag = "div") => {
    const elHandlers = new Map();
    const childrenBySelector = new Map();
    const el = {
      tagName: tag.toUpperCase(),
      nodeType: 1,
      style: { setProperty() {}, removeProperty() {} },
      classList: { add() {}, remove() {}, toggle() {}, contains() { return false; } },
      className: "",
      type: "",
      hidden: false,
      disabled: false,
      value: "",
      textContent: "",
      title: "",
      placeholder: "",
      innerHTML: "",
      attributes: new Map(),
      addEventListener(type, fn) {
        if (!elHandlers.has(type)) elHandlers.set(type, new Set());
        elHandlers.get(type).add(fn);
      },
      removeEventListener(type, fn) { elHandlers.get(type)?.delete(fn); },
      dispatch(type, event = {}) {
        elHandlers.get(type)?.forEach(fn => fn({ preventDefault() {}, stopPropagation() {}, ...event }));
      },
      setAttribute(k, v) { this.attributes.set(k, String(v)); },
      getAttribute(k) { return this.attributes.get(k) ?? null; },
      removeAttribute(k) { this.attributes.delete(k); },
      closest() { return null; },
      contains() { return false; },
      append() {},
      appendChild() {},
      replaceChildren() {},
      focus() {},
      querySelector(sel) {
        if (!childrenBySelector.has(sel)) childrenBySelector.set(sel, makeEl());
        return childrenBySelector.get(sel);
      },
      querySelectorAll() { return []; },
      attachShadow() {
        const shadowRoot = makeEl("shadow");
        shadowRoot.ownerDocument = document;
        this.shadowRoot = shadowRoot;
        return shadowRoot;
      },
      remove() { hosts.delete(this); },
    };
    return el;
  };
  const document = {
    title: "Public Article",
    hidden: false,
    addEventListener(type, fn) {
      if (!docHandlers.has(type)) docHandlers.set(type, new Set());
      docHandlers.get(type).add(fn);
    },
    removeEventListener(type, fn) { docHandlers.get(type)?.delete(fn); },
    documentElement: {
      clientHeight: 768,
      append(el) { hosts.add(el); },
      appendChild(el) { hosts.add(el); },
      contains(el) { return hosts.has(el); },
    },
    querySelectorAll() { return []; },
    querySelector() { return null; },
    createElement(tag) {
      const el = makeEl(tag);
      el.ownerDocument = document;
      created.push(el);
      return el;
    },
  };
  let submitResponse = { ok: false, preserveOpId: true, error: "Uncertain" };
  let pendingSubmitResolve = null;
  let deferSubmit = false;
  let pendingDisableResolve = null;
  let deferDisable = false;
  let stopAnnotationCalls = 0;
  const world = vm.createContext({
    document,
    URL,
    Node: { ELEMENT_NODE: 1 },
    innerWidth: 1024,
    innerHeight: 768,
    location: { href: "https://article.example.com/public" },
    navigation: {
      addEventListener(type, fn) {
        if (!navListeners.has(type)) navListeners.set(type, new Set());
        navListeners.get(type).add(fn);
      },
      removeEventListener(type, fn) { navListeners.get(type)?.delete(fn); },
    },
    addEventListener(type, fn) {
      if (!winListeners.has(type)) winListeners.set(type, new Set());
      winListeners.get(type).add(fn);
    },
    removeEventListener(type, fn) { winListeners.get(type)?.delete(fn); },
    requestAnimationFrame(fn) { fn(); },
    getSelection() {
      return {
        isCollapsed: false,
        rangeCount: 1,
        anchorNode: { nodeType: 3, parentElement: { closest: () => null } },
        focusNode: { nodeType: 3, parentElement: { closest: () => null } },
        toString: () => "Selected passage",
        getRangeAt: () => ({
          getBoundingClientRect: () => ({ left: 10, top: 20, bottom: 40, width: 100, height: 20 }),
          cloneRange() { return this; },
        }),
      };
    },
    clearTimeout() {},
    setTimeout(fn) { fn(); return 1; },
    chrome: {
      i18n: { getMessage: key => key, getUILanguage: () => "en" },
      runtime: {
        id: "test",
        onMessage: { addListener(fn) { messages.push(fn); } },
        sendMessage(msg, callback) {
          if (msg.type === "persona.getSettings") return readState(area).then(callback);
          if (msg.type === "persona.getCommandBindings") return callback?.({ ok: true, commands: [] });
          if (msg.type === "persona.disableOnSite") {
            if (deferDisable) {
              pendingDisableResolve = callback;
              return;
            }
            return callback?.({ ok: false });
          }
          if (msg.type === "persona.prepareComment") return Promise.resolve({ ok: true, attempt: { opId: "u1" } });
          if (msg.type === "persona.submitComment") {
            if (deferSubmit) {
              return new Promise((resolve) => { pendingSubmitResolve = resolve; });
            }
            return Promise.resolve(submitResponse);
          }
          return Promise.resolve({ ok: false });
        },
      },
      storage: { onChanged: { addListener() {} } },
    },
  });
  world.window = world;
  world.document.defaultView = world;
  for (const path of scripts) vm.runInContext(read(path), world, { filename: path });
  await new Promise(setImmediate);

  const origStop = world.__personaStopAnnotation;
  world.__personaStopAnnotation = () => {
    stopAnnotationCalls += 1;
    origStop();
  };
  const fireNav = () => navListeners.get("currententrychange")?.forEach(fn => fn());
  const firePageHide = () => winListeners.get("pagehide")?.forEach(fn => fn());
  const openMsg = (msg) => {
    let result;
    for (const listener of messages) listener(msg, { id: "test" }, res => { result = res; });
    return result;
  };

  // Case 1: Floating selection button and active annotation mode on /public must clean up on SPA nav to blocked /private/secret.
  docHandlers.get("mouseup")?.forEach(fn => fn({ composedPath: () => [] }));
  const floatingBtn = created.find(el => el.className === "floating-btn");
  assert.equal(floatingBtn.hidden, false, "floating button should appear on allowed route");
  assert.equal(openMsg({ type: "persona.startAnnotationFromPopup" }).ok, true);

  world.location.href = "https://article.example.com/private/secret";
  fireNav();
  assert.equal(floatingBtn.hidden, true, "SPA navigation to blocked route must hide floating selection button");
  assert.ok(stopAnnotationCalls >= 1, "SPA navigation to blocked route must stop active annotation mode");

  // Case 2: Same-URL history.replaceState / updateCurrentEntry must NOT discard an open edited popover;
  // real URL change closes the idle unlocked popover so stale quotes cannot leak onto /other.
  world.location.href = "https://article.example.com/public";
  assert.equal(openMsg({ type: "persona.commentSelection" }).ok, true);
  const popover = created.find(el => el.className === "popover");
  const commentInput = popover.querySelector(".comment-input");
  commentInput.value = "unsent draft comment";
  assert.equal(popover.hidden, false);
  fireNav(); // same-URL currententrychange (e.g. history.replaceState / updateCurrentEntry)
  assert.equal(popover.hidden, false, "same-URL history state update must not close open popover");
  assert.equal(commentInput.value, "unsent draft comment", "same-URL history state update must preserve typed comment");

  world.location.href = "https://article.example.com/other";
  fireNav();
  assert.equal(popover.hidden, true, "idle unlocked popover must close on SPA navigation");

  // Case 3: Retry-locked popover survives SPA navigation, hides pick-element on blocked route,
  // closes when a later retry settles unlocked, and closes on pagehide.
  world.location.href = "https://article.example.com/public";
  assert.equal(openMsg({ type: "persona.commentSelection" }).ok, true);
  popover.querySelector(".send-btn").dispatch("click", { isTrusted: true });
  await new Promise(setImmediate);
  await new Promise(setImmediate);
  assert.equal(popover.hidden, false, "Retry-locked popover stays open after uncertain send");
  world.location.href = "https://article.example.com/private/secret";
  fireNav();
  assert.equal(popover.hidden, false, "Retry-locked popover must survive SPA navigation");
  assert.equal(popover.querySelector(".pick-element-btn").hidden, true, "pick-element button must hide on blocked SPA route");

  firePageHide();
  assert.equal(popover.hidden, true, "pagehide must close popover");

  // Case 4: SPA navigation during in-flight submit that settles unlocked must close the stale popover
  // instead of re-enabling it on the new route.
  world.location.href = "https://article.example.com/public";
  assert.equal(openMsg({ type: "persona.commentSelection" }).ok, true);
  deferSubmit = true;
  popover.querySelector(".send-btn").dispatch("click", { isTrusted: true });
  await new Promise(setImmediate);
  world.location.href = "https://article.example.com/other";
  fireNav();
  assert.equal(popover.hidden, false, "busy popover waits for in-flight submit before tearing down");
  pendingSubmitResolve({ ok: false, preserveOpId: false, error: "Rejected" });
  pendingSubmitResolve = null;
  deferSubmit = false;
  await new Promise(setImmediate);
  await new Promise(setImmediate);
  assert.equal(popover.hidden, true, "unlocked submit failure after SPA navigation must close stale popover");

  // Case 5: SPA navigation during in-flight disableOnSite that fails must close the stale unlocked popover.
  world.location.href = "https://article.example.com/public";
  assert.equal(openMsg({ type: "persona.commentSelection" }).ok, true);
  deferDisable = true;
  popover.querySelector(".site-disable-btn").dispatch("click", { isTrusted: true });
  await new Promise(setImmediate);
  world.location.href = "https://article.example.com/other";
  fireNav();
  assert.equal(popover.hidden, false, "busy popover waits for in-flight disableOnSite before tearing down");
  pendingDisableResolve({ ok: false });
  pendingDisableResolve = null;
  deferDisable = false;
  await new Promise(setImmediate);
  assert.equal(popover.hidden, true, "failed disableOnSite after SPA navigation must close stale unlocked popover");

  // Case 6: Foreign sender is rejected by content.js onMessage listener without opening popover or starting annotation.
  world.location.href = "https://article.example.com/public";
  let foreignReply;
  for (const listener of messages) {
    listener({ type: "persona.commentSelection" }, { id: "foreign-ext" }, res => { foreignReply = res; });
  }
  assert.equal(foreignReply, undefined, "foreign sender must be ignored by content script");
  assert.equal(popover.hidden, true, "foreign sender must not open popover");
});

test("seeded SPA navigation, selection debounce, Retry-lock, and pagehide interleavings uphold lifecycle invariants", async () => {
  function nextRand(state) {
    state.v ^= state.v << 13;
    state.v ^= state.v >>> 17;
    state.v ^= state.v << 5;
    return (state.v >>> 0) / 0x100000000;
  }

  for (let seed = 1; seed <= 40; seed++) {
    const rng = { v: seed * 2654435761 >>> 0 || 1 };
    const data = {
      "persona.showSelectionButton": true,
      "persona.annotateEnabled": true,
      "persona.urlRulesMode": "blacklist",
      "persona.urlRulesList": "article.example.com/private/*",
    };
    const area = { get: async () => data };
    const docHandlers = new Map();
    const navListeners = new Map();
    const winListeners = new Map();
    const messages = [];
    const created = [];
    const hosts = new Set();
    const timers = new Map();
    let nextTimerId = 1;
    let pendingSubmit = null;
    let pendingDisable = null;
    let stopAnnotationCalls = 0;

    const makeEl = (tag = "div") => {
      const nodeHandlers = new Map();
      const children = [];
      const el = {
        tagName: tag.toUpperCase(),
        className: "",
        hidden: false,
        disabled: false,
        value: "",
        textContent: "",
        style: {},
        _children: children,
        addEventListener(type, fn) {
          if (!nodeHandlers.has(type)) nodeHandlers.set(type, new Set());
          nodeHandlers.get(type).add(fn);
        },
        dispatch(type, ev = {}) { nodeHandlers.get(type)?.forEach(fn => fn(ev)); },
        setAttribute() {},
        getAttribute() { return ""; },
        removeAttribute() {},
        append(...items) { children.push(...items); },
        appendChild(item) { children.push(item); return item; },
        replaceChildren(...items) { children.length = 0; children.push(...items); },
        focus() {},
        getBoundingClientRect: () => ({ left: 10, top: 20, bottom: 40, width: 100, height: 20 }),
        set innerHTML(_v) {
          if (this.className === "popover") {
            const parts = [
              ["popover-title-text", "span"], ["pick-element-btn", "button"],
              ["site-disable-btn", "button"], ["close-btn", "button"],
              ["quote-title", "div"], ["quote-text", "div"],
              ["comment-input", "textarea"], ["send-destination", "div"],
              ["error-box", "div"], ["shortcut-hint", "span"],
              ["cancel-btn", "button"], ["draft-btn", "button"], ["send-btn", "button"],
            ];
            for (const [cls, t] of parts) {
              const part = makeEl(t);
              part.className = cls;
              children.push(part);
            }
          } else if (this.className === "floating-btn") {
            children.push(makeEl("span"));
          } else if (this.className === "toast") {
            const label = makeEl("span");
            label.className = "toast-label";
            children.push(label);
          }
        },
        querySelector(sel) {
          const match = (n) => sel.startsWith(".") ? n.className.split(/\s+/).includes(sel.slice(1)) : n.tagName.toLowerCase() === sel.toLowerCase();
          for (const c of children) {
            if (match(c)) return c;
            const nested = c.querySelector?.(sel);
            if (nested) return nested;
          }
          return null;
        },
        querySelectorAll() { return []; },
        attachShadow() {
          const shadowRoot = makeEl("shadow");
          shadowRoot.ownerDocument = document;
          this.shadowRoot = shadowRoot;
          return shadowRoot;
        },
        remove() { hosts.delete(this); },
      };
      return el;
    };
    const document = {
      title: "Public Article",
      hidden: false,
      addEventListener(type, fn) {
        if (!docHandlers.has(type)) docHandlers.set(type, new Set());
        docHandlers.get(type).add(fn);
      },
      removeEventListener(type, fn) { docHandlers.get(type)?.delete(fn); },
      documentElement: {
        clientHeight: 768,
        append(el) { hosts.add(el); },
        appendChild(el) { hosts.add(el); },
        contains(el) { return hosts.has(el); },
      },
      querySelectorAll() { return []; },
      querySelector() { return null; },
      createElement(tag) {
        const el = makeEl(tag);
        el.ownerDocument = document;
        created.push(el);
        return el;
      },
    };
    const world = vm.createContext({
      document,
      URL,
      Node: { ELEMENT_NODE: 1 },
      innerWidth: 1024,
      innerHeight: 768,
      location: { href: "https://article.example.com/public" },
      navigation: {
        addEventListener(type, fn) {
          if (!navListeners.has(type)) navListeners.set(type, new Set());
          navListeners.get(type).add(fn);
        },
        removeEventListener(type, fn) { navListeners.get(type)?.delete(fn); },
      },
      addEventListener(type, fn) {
        if (!winListeners.has(type)) winListeners.set(type, new Set());
        winListeners.get(type).add(fn);
      },
      removeEventListener(type, fn) { winListeners.get(type)?.delete(fn); },
      requestAnimationFrame(fn) { fn(); },
      getSelection() {
        return {
          isCollapsed: false,
          rangeCount: 1,
          anchorNode: { nodeType: 3, parentElement: { closest: () => null } },
          focusNode: { nodeType: 3, parentElement: { closest: () => null } },
          toString: () => "Selected passage",
          getRangeAt: () => ({
            getBoundingClientRect: () => ({ left: 10, top: 20, bottom: 40, width: 100, height: 20 }),
            cloneRange() { return this; },
          }),
        };
      },
      setTimeout(fn) {
        const id = nextTimerId++;
        timers.set(id, fn);
        return id;
      },
      clearTimeout(id) { timers.delete(id); },
      chrome: {
        i18n: { getMessage: key => key, getUILanguage: () => "en" },
        runtime: {
          id: "test",
          onMessage: { addListener(fn) { messages.push(fn); } },
          sendMessage(msg, callback) {
            if (msg.type === "persona.getSettings") return readState(area).then(callback);
            if (msg.type === "persona.getCommandBindings") return callback?.({ ok: true, commands: [] });
            if (msg.type === "persona.disableOnSite") {
              pendingDisable = callback;
              return;
            }
            if (msg.type === "persona.prepareComment") return Promise.resolve({ ok: true, attempt: { opId: `u-${seed}` } });
            if (msg.type === "persona.submitComment") {
              return new Promise((resolve) => { pendingSubmit = resolve; });
            }
            return Promise.resolve({ ok: false });
          },
        },
        storage: { onChanged: { addListener() {} } },
      },
    });
    world.window = world;
    world.document.defaultView = world;
    for (const path of scripts) vm.runInContext(read(path), world, { filename: path });
    await new Promise(setImmediate);

    const origStop = world.__personaStopAnnotation;
    world.__personaStopAnnotation = (...args) => { stopAnnotationCalls++; origStop(...args); };
    const openMsg = (msg) => {
      let result;
      for (const listener of messages) listener(msg, { id: "test" }, res => { result = res; });
      return result;
    };
    const routes = [
      "https://article.example.com/public",
      "https://article.example.com/other",
      "https://article.example.com/private/secret",
    ];
    let retryLocked = false;
    let sending = false;
    let disabling = false;
    let navigatedWhileOpen = false;

    for (let step = 0; step < 30; step++) {
      const r = nextRand(rng);
      const floatingBtn = created.find(el => el.className === "floating-btn");
      const popover = created.find(el => el.className === "popover");

      if (r < 0.14) {
        docHandlers.get("mouseup")?.forEach(fn => fn({ composedPath: () => [] }));
      } else if (r < 0.26 && timers.size > 0) {
        const [id, fn] = timers.entries().next().value;
        timers.delete(id);
        fn();
      } else if (r < 0.40) {
        const res = openMsg({ type: "persona.commentSelection" });
        if (res?.ok) {
          retryLocked = false;
          sending = false;
          disabling = false;
          navigatedWhileOpen = false;
          const pop = created.find(el => el.className === "popover");
          pop.querySelector(".comment-input").value = `note-${seed}-${step}`;
        }
      } else if (r < 0.52 && popover && !popover.hidden && !sending && !disabling) {
        sending = true;
        popover.querySelector(".send-btn").dispatch("click", { isTrusted: true });
        await new Promise(setImmediate);
      } else if (r < 0.60 && popover && !popover.hidden && !sending && !disabling) {
        disabling = true;
        popover.querySelector(".site-disable-btn").dispatch("click", { isTrusted: true });
        await new Promise(setImmediate);
      } else if (r < 0.72 && pendingSubmit) {
        const resolve = pendingSubmit;
        pendingSubmit = null;
        const outcome = nextRand(rng);
        if (outcome < 0.34) {
          resolve({ ok: true });
          await new Promise(setImmediate);
          await new Promise(setImmediate);
          sending = false;
          retryLocked = false;
          navigatedWhileOpen = false;
        } else if (outcome < 0.67) {
          resolve({ ok: false, preserveOpId: true, error: "Uncertain" });
          await new Promise(setImmediate);
          await new Promise(setImmediate);
          sending = false;
          retryLocked = Boolean(popover && !popover.hidden);
        } else {
          resolve({ ok: false, preserveOpId: false, error: "Rejected" });
          await new Promise(setImmediate);
          await new Promise(setImmediate);
          sending = false;
          retryLocked = false;
          if (navigatedWhileOpen && popover) {
            assert.equal(popover.hidden, true, `seed=${seed} step=${step}: unlocked submit failure after SPA nav must close popover`);
          }
        }
      } else if (r < 0.79 && pendingDisable) {
        const cb = pendingDisable;
        pendingDisable = null;
        cb({ ok: false });
        await new Promise(setImmediate);
        disabling = false;
        if (navigatedWhileOpen && !retryLocked && popover) {
          assert.equal(popover.hidden, true, `seed=${seed} step=${step}: failed disableOnSite after SPA nav must close unlocked popover`);
        }
      } else if (r < 0.92) {
        const prevUrl = world.location.href;
        const nextUrl = routes[Math.floor(nextRand(rng) * routes.length)];
        const urlChanged = nextUrl !== prevUrl;
        const blocked = nextUrl.includes("/private/");
        const wasPopoverOpen = Boolean(popover && !popover.hidden);
        const savedNote = popover?.querySelector(".comment-input").value;
        const stopsBefore = stopAnnotationCalls;
        world.location.href = nextUrl;
        navListeners.get("currententrychange")?.forEach(fn => fn());
        const fb = created.find(el => el.className === "floating-btn");
        const pop = created.find(el => el.className === "popover");
        if (!urlChanged) {
          if (wasPopoverOpen && pop) {
            assert.equal(pop.hidden, false, `seed=${seed} step=${step}: same-URL currententrychange must not close popover`);
            assert.equal(pop.querySelector(".comment-input").value, savedNote, `seed=${seed} step=${step}: same-URL currententrychange must keep comment`);
          }
        } else {
          if (fb) assert.equal(fb.hidden, true, `seed=${seed} step=${step}: SPA nav must hide floating button`);
          if (pop && wasPopoverOpen) {
            if (!sending && !disabling && !retryLocked) {
              assert.equal(pop.hidden, true, `seed=${seed} step=${step}: SPA nav must close idle unlocked popover`);
            } else {
              navigatedWhileOpen = true;
            }
          }
          if (pop && blocked) {
            assert.equal(pop.querySelector(".pick-element-btn").hidden, true, `seed=${seed} step=${step}: blocked SPA route must hide pick-element button`);
          }
          if (blocked) {
            assert.ok(stopAnnotationCalls > stopsBefore, `seed=${seed} step=${step}: blocked SPA route must stop annotation`);
          }
        }
      } else if (r < 0.96) {
        // BFCache pagehide (persisted: true): must preserve in-flight or Retry-locked popover and opId.
        const wasLockedOrBusy = Boolean(popover && !popover.hidden && (sending || disabling || retryLocked));
        winListeners.get("pagehide")?.forEach(fn => fn({ type: "pagehide", persisted: true }));
        const fb = created.find(el => el.className === "floating-btn");
        const pop = created.find(el => el.className === "popover");
        const t = created.find(el => el.className === "toast");
        if (fb) assert.equal(fb.hidden, true, `seed=${seed} step=${step}: persisted pagehide must hide floating button`);
        if (t) assert.equal(t.hidden, true, `seed=${seed} step=${step}: persisted pagehide must hide toast`);
        if (wasLockedOrBusy) {
          assert.equal(pop.hidden, false, `seed=${seed} step=${step}: persisted pagehide must preserve busy/Retry-locked popover`);
        } else {
          sending = false;
          disabling = false;
          retryLocked = false;
          navigatedWhileOpen = false;
          if (pop) assert.equal(pop.hidden, true, `seed=${seed} step=${step}: persisted pagehide must close idle popover`);
        }
      } else {
        winListeners.get("pagehide")?.forEach(fn => fn({ type: "pagehide", persisted: false }));
        sending = false;
        disabling = false;
        retryLocked = false;
        navigatedWhileOpen = false;
        const fb = created.find(el => el.className === "floating-btn");
        const pop = created.find(el => el.className === "popover");
        const t = created.find(el => el.className === "toast");
        if (fb) assert.equal(fb.hidden, true, `seed=${seed} step=${step}: pagehide must hide floating button`);
        if (pop) assert.equal(pop.hidden, true, `seed=${seed} step=${step}: pagehide must close popover`);
        if (t) assert.equal(t.hidden, true, `seed=${seed} step=${step}: pagehide must hide toast`);
      }

      // Invariants checked after every step:
      const curFb = created.find(el => el.className === "floating-btn");
      const curPop = created.find(el => el.className === "popover");
      if (curFb && world.location.href.includes("/private/")) {
        assert.equal(curFb.hidden, true, `seed=${seed} step=${step}: floating button visible on blocked route`);
      }
      if (curPop && !curPop.hidden && navigatedWhileOpen && !sending && !disabling && !retryLocked) {
        assert.fail(`seed=${seed} step=${step}: stale navigated popover remained open and unlocked`);
      }
    }
    if (pendingSubmit) {
      pendingSubmit({ ok: false, preserveOpId: true, error: "cleanup" });
      await new Promise(setImmediate);
    }
    if (pendingDisable) {
      pendingDisable({ ok: false });
      await new Promise(setImmediate);
    }
  }
});

test("BFCache pagehide (persisted=true) preserves in-flight and Retry-locked popover opId while closing idle popovers", async () => {
  const data = {
    "persona.showSelectionButton": true,
    "persona.annotateEnabled": true,
    "persona.urlRulesMode": "blacklist",
    "persona.urlRulesList": "",
  };
  const area = { get: async () => data };
  const docHandlers = new Map();
  const winListeners = new Map();
  const messages = [];
  const created = [];
  const hosts = new Set();
  const prepareCalls = [];
  const submitCalls = [];
  let nextOp = 0;
  let submitHandler = () => Promise.resolve({ ok: false, preserveOpId: true, error: "Uncertain" });

  const makeEl = (tag = "div") => {
    const nodeHandlers = new Map();
    const children = [];
    const el = {
      tagName: tag.toUpperCase(),
      className: "",
      hidden: false,
      disabled: false,
      value: "",
      textContent: "",
      style: { setProperty() {}, removeProperty() {} },
      _children: children,
      addEventListener(type, fn) {
        if (!nodeHandlers.has(type)) nodeHandlers.set(type, new Set());
        nodeHandlers.get(type).add(fn);
      },
      dispatch(type, ev = {}) { nodeHandlers.get(type)?.forEach(fn => fn(ev)); },
      setAttribute() {},
      getAttribute() { return ""; },
      removeAttribute() {},
      append(...items) { children.push(...items); },
      appendChild(item) { children.push(item); return item; },
      replaceChildren(...items) { children.length = 0; children.push(...items); },
      focus() {},
      getBoundingClientRect: () => ({ left: 10, top: 20, bottom: 40, width: 100, height: 20 }),
      set innerHTML(_v) {
        if (this.className === "popover") {
          const parts = [
            ["popover-title-text", "span"], ["pick-element-btn", "button"],
            ["site-disable-btn", "button"], ["close-btn", "button"],
            ["quote-title", "div"], ["quote-text", "div"],
            ["comment-input", "textarea"], ["send-destination", "div"],
            ["error-box", "div"], ["shortcut-hint", "span"],
            ["cancel-btn", "button"], ["draft-btn", "button"], ["send-btn", "button"],
          ];
          for (const [cls, t] of parts) {
            const part = makeEl(t);
            part.className = cls;
            children.push(part);
          }
        } else if (this.className === "floating-btn") {
          children.push(makeEl("span"));
        } else if (this.className === "toast") {
          const label = makeEl("span");
          label.className = "toast-label";
          children.push(label);
        }
      },
      querySelector(sel) {
        const match = (n) => sel.startsWith(".") ? n.className.split(/\s+/).includes(sel.slice(1)) : n.tagName.toLowerCase() === sel.toLowerCase();
        for (const c of children) {
          if (match(c)) return c;
          const nested = c.querySelector?.(sel);
          if (nested) return nested;
        }
        return null;
      },
      querySelectorAll() { return []; },
      attachShadow() {
        const shadowRoot = makeEl("shadow");
        shadowRoot.ownerDocument = document;
        this.shadowRoot = shadowRoot;
        return shadowRoot;
      },
      remove() { hosts.delete(this); },
    };
    return el;
  };
  const document = {
    title: "Article",
    hidden: false,
    addEventListener(type, fn) {
      if (!docHandlers.has(type)) docHandlers.set(type, new Set());
      docHandlers.get(type).add(fn);
    },
    removeEventListener(type, fn) { docHandlers.get(type)?.delete(fn); },
    documentElement: {
      clientHeight: 768,
      append(el) { hosts.add(el); },
      appendChild(el) { hosts.add(el); },
      contains(el) { return hosts.has(el); },
    },
    querySelectorAll() { return []; },
    querySelector() { return null; },
    createElement(tag) {
      const el = makeEl(tag);
      el.ownerDocument = document;
      created.push(el);
      return el;
    },
  };
  const world = vm.createContext({
    document,
    URL,
    Node: { ELEMENT_NODE: 1 },
    innerWidth: 1024,
    innerHeight: 768,
    location: { href: "https://article.example.com/bfcache" },
    addEventListener(type, fn) {
      if (!winListeners.has(type)) winListeners.set(type, new Set());
      winListeners.get(type).add(fn);
    },
    removeEventListener(type, fn) { winListeners.get(type)?.delete(fn); },
    requestAnimationFrame(fn) { fn(); },
    getSelection() {
      return {
        isCollapsed: false,
        rangeCount: 1,
        anchorNode: { nodeType: 3, parentElement: { closest: () => null } },
        focusNode: { nodeType: 3, parentElement: { closest: () => null } },
        toString: () => "Selected passage",
        getRangeAt: () => ({
          getBoundingClientRect: () => ({ left: 10, top: 20, bottom: 40, width: 100, height: 20 }),
          cloneRange() { return this; },
        }),
      };
    },
    clearTimeout() {},
    setTimeout(fn) { fn(); return 1; },
    chrome: {
      i18n: { getMessage: key => key, getUILanguage: () => "en" },
      runtime: {
        id: "test",
        onMessage: { addListener(fn) { messages.push(fn); } },
        sendMessage(msg, callback) {
          if (msg.type === "persona.getSettings") return readState(area).then(callback);
          if (msg.type === "persona.getCommandBindings") return callback?.({ ok: true, commands: [] });
          if (msg.type === "persona.prepareComment") {
            const opId = `op-${++nextOp}`;
            prepareCalls.push(opId);
            return Promise.resolve({ ok: true, attempt: { opId } });
          }
          if (msg.type === "persona.submitComment") {
            submitCalls.push({ opId: msg.attempt.opId, retry: msg.retry });
            return submitHandler(msg);
          }
          return Promise.resolve({ ok: false });
        },
      },
      storage: { onChanged: { addListener() {} } },
    },
  });
  world.window = world;
  world.document.defaultView = world;
  for (const path of scripts) vm.runInContext(read(path), world, { filename: path });
  await new Promise(setImmediate);

  const openMsg = (msg) => {
    let result;
    for (const listener of messages) listener(msg, { id: "test" }, res => { result = res; });
    return result;
  };
  const firePageHide = (event) => winListeners.get("pagehide")?.forEach(fn => fn(event));
  const setPageDestination = (target) => {
    const got = openMsg({ type: "persona.getDestination" });
    assert.equal(openMsg({ type: "persona.setDestination", pageKey: got.pageKey, target }).ok, true);
  };
  const pickerTrigger = (pop) => {
    const dest = pop.querySelector(".send-destination");
    const find = (n) => {
      if (n.className === "destination-trigger") return n;
      for (const c of n._children || []) {
        const hit = find(c);
        if (hit) return hit;
      }
      return null;
    };
    return find(dest);
  };

  // 1. Idle unlocked popover closes cleanly on persisted pagehide.
  assert.equal(openMsg({ type: "persona.commentSelection" }).ok, true);
  const popover = created.find(el => el.className === "popover");
  assert.equal(popover.hidden, false);
  firePageHide({ type: "pagehide", persisted: true });
  assert.equal(popover.hidden, true, "idle popover must close on persisted pagehide");

  // 2. Retry-locked popover with an explicit destination survives BFCache pagehide,
  //    keeps displaying the locked conversation even after idle draft-queue cleanup, and replays op-1.
  const designTarget = { hubUrl: "https://hub.example.com", machineId: "box", sessionId: "design", label: "Design" };
  setPageDestination(designTarget);
  assert.equal(openMsg({ type: "persona.commentSelection" }).ok, true);
  assert.equal(pickerTrigger(popover).title, "Design", "popover picker must show selected conversation");
  popover.querySelector(".comment-input").value = "keep my opId";
  popover.querySelector(".send-btn").dispatch("click", { isTrusted: true });
  await new Promise(setImmediate);
  await new Promise(setImmediate);
  assert.equal(popover.hidden, false);
  assert.equal(popover.querySelector(".comment-input").disabled, true);
  assert.deepEqual(prepareCalls, ["op-1"]);
  assert.deepEqual(submitCalls, [{ opId: "op-1", retry: false }]);

  firePageHide({ type: "pagehide", persisted: true });
  assert.equal(popover.hidden, false, "BFCache pagehide must keep Retry-locked popover open");
  assert.equal(popover.querySelector(".comment-input").disabled, true, "BFCache pagehide must keep inputs locked");
  assert.equal(pickerTrigger(popover).title, "Design", "BFCache pagehide must not reset displayed destination of a Retry-locked popover to Main");

  submitHandler = () => Promise.resolve({ ok: true });
  popover.querySelector(".send-btn").dispatch("click", { isTrusted: true });
  await new Promise(setImmediate);
  await new Promise(setImmediate);
  assert.deepEqual(prepareCalls, ["op-1"], "retry after BFCache restore must not mint a new opId");
  assert.deepEqual(submitCalls, [
    { opId: "op-1", retry: false },
    { opId: "op-1", retry: true },
  ]);
  assert.equal(popover.hidden, true, "successful retry after BFCache restore must close popover");

  // 3. In-flight send to an explicit destination across BFCache pagehide that loses IPC stays locked on op-2
  //    and keeps displaying the explicit destination; settling unlocked syncs the picker back to current destination.
  setPageDestination(designTarget);
  let resolveInFlight;
  submitHandler = () => new Promise((resolve) => { resolveInFlight = resolve; });
  assert.equal(openMsg({ type: "persona.commentSelection" }).ok, true);
  assert.equal(pickerTrigger(popover).title, "Design");
  popover.querySelector(".send-btn").dispatch("click", { isTrusted: true });
  await new Promise(setImmediate);
  assert.deepEqual(prepareCalls, ["op-1", "op-2"]);

  firePageHide({ type: "pagehide", persisted: true });
  assert.equal(popover.hidden, false, "BFCache pagehide must preserve in-flight popover");
  assert.equal(pickerTrigger(popover).title, "Design", "in-flight popover picker must retain Design during BFCache");
  resolveInFlight(null); // Simulated message port close when entering BFCache.
  await new Promise(setImmediate);
  await new Promise(setImmediate);
  assert.equal(popover.hidden, false, "IPC disconnect on BFCache must keep Retry-locked popover open");
  assert.equal(popover.querySelector(".comment-input").disabled, true);
  assert.equal(pickerTrigger(popover).title, "Design", "Retry-locked popover after BFCache disconnect must still show Design");

  submitHandler = () => Promise.resolve({ ok: true });
  popover.querySelector(".send-btn").dispatch("click", { isTrusted: true });
  await new Promise(setImmediate);
  await new Promise(setImmediate);
  assert.deepEqual(prepareCalls, ["op-1", "op-2"], "retry after BFCache disconnect must reuse op-2");
  assert.deepEqual(submitCalls.slice(-2), [
    { opId: "op-2", retry: false },
    { opId: "op-2", retry: true },
  ]);
  assert.equal(popover.hidden, true);

  // 3b. In-flight send to Design across BFCache pagehide that settles UNLOCKED (preserveOpId: false)
  //     resyncs the re-enabled picker to the current page destination (Main) so display and next send stay aligned.
  setPageDestination(designTarget);
  submitHandler = () => new Promise((resolve) => { resolveInFlight = resolve; });
  assert.equal(openMsg({ type: "persona.commentSelection" }).ok, true);
  assert.equal(pickerTrigger(popover).title, "Design");
  popover.querySelector(".send-btn").dispatch("click", { isTrusted: true });
  await new Promise(setImmediate);
  firePageHide({ type: "pagehide", persisted: true });
  assert.equal(pickerTrigger(popover).title, "Design");
  resolveInFlight({ ok: false, preserveOpId: false, error: "Rejected" });
  await new Promise(setImmediate);
  await new Promise(setImmediate);
  assert.equal(popover.hidden, false);
  assert.equal(popover.querySelector(".comment-input").disabled, false);
  assert.equal(pickerTrigger(popover).title, "draftMain", "unlocked popover picker must resync to current destination after BFCache reset");
  firePageHide({ type: "pagehide", persisted: false });
  assert.equal(popover.hidden, true);

  // 4. Non-persisted pagehide (permanent unload) still closes a Retry-locked popover.
  submitHandler = () => Promise.resolve({ ok: false, preserveOpId: true, error: "Uncertain" });
  assert.equal(openMsg({ type: "persona.commentSelection" }).ok, true);
  popover.querySelector(".send-btn").dispatch("click", { isTrusted: true });
  await new Promise(setImmediate);
  await new Promise(setImmediate);
  assert.equal(popover.hidden, false);
  firePageHide({ type: "pagehide", persisted: false });
  assert.equal(popover.hidden, true, "non-persisted pagehide must tear down Retry-locked popover");
});
