import assert from "node:assert/strict";
import { setImmediate } from "node:timers/promises";
import test from "node:test";
import "../lib/actions.js";
import "../lib/destination-picker.js";

const { popup, shortcuts } = globalThis.PersonaActions;

// Exercise the real module's DOM bindings, storage writes and tab dispatch.
test("connected popup retains navigation and explicit comments with every optional entry off", async t => {
  const elements = new Map(), bindings = [], opened = [], sent = [];
  const data = { "persona.hubUrl": "https://hub.example.com", "persona.deviceToken": "fixture" };
  const element = id => {
    if (!elements.has(id)) elements.set(id, {
      classList: { toggle() {} },
      dataset: {},
      closest: () => element(id + "-line"),
      replaceChildren() {},
      addEventListener(event, handler) {
        bindings.push([id, event]);
        this[event] = handler;
      },
    });
    return elements.get(id);
  };
  globalThis.document = {
    getElementById: element, querySelector: element, querySelectorAll: () => [],
    head: { append() {} }, createElement: () => ({}),
  };
  globalThis.window = { addEventListener() {}, close() {} };
  globalThis.chrome = {
    storage: { local: { get: async () => data, set: async patch => Object.assign(data, patch) } },
    i18n: { getUILanguage: () => "en", getMessage: key => key },
    runtime: {},
    commands: { getAll: cb => cb([{ name: shortcuts.toggle.command, shortcut: "Ctrl+Alt+K" }]) },
    tabs: {
      create: ({ url }) => opened.push(url),
      query: (_, callback) => {
        const tabs = [{ id: 1, url: "https://article.example.com/" }];
        return callback ? callback(tabs) : Promise.resolve(tabs);
      },
      sendMessage: (_, message) => { sent.push(message.type); return { ok: true }; },
    },
  };
  t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {} }));
  t.after(() => { delete globalThis.chrome; delete globalThis.document; delete globalThis.window; });
  await import("../popup.js");
  await setImmediate();
  const expected = Object.values(popup).filter(control => control.event).map(({ elementId, event }) => [elementId, event]);
  expected.push(["confirm-number", "input"], ["url-rules-list", "input"], ["url-rules-mode", "change"]);
  assert.deepEqual(bindings.sort(), expected.sort());

  const set = async (id, checked) => {
    element(id).checked = checked;
    await element(id).change();
  };
  for (const [id, key] of [
    [popup.toggleSelectionBtn.elementId, "persona.showSelectionButton"], [popup.toggleContextMenus.elementId, "persona.contextMenusEnabled"],
    [popup.toggleAnnotateBtn.elementId, "persona.annotateEnabled"], [popup.toggleInPageHotkeys.elementId, "persona.inPageHotkeys"],
  ]) {
    assert.equal(element(id).checked, false);
    await set(id, true);
    assert.equal(data[key], true);
    if (id === popup.toggleInPageHotkeys.elementId) {
      assert.equal(element(shortcuts.toggle.label).textContent, "Ctrl+Alt+K");
      assert.equal(element(shortcuts.toggle.label).closest().hidden, false);
      assert.equal(element(shortcuts.annotate.label).closest().hidden, true);
    }
    await set(id, false);
    assert.equal(data[key], false);
  }
  assert.equal(element("view-connected").hidden, false);
  assert.equal(element(popup.pickElementBtn.elementId).hidden, true);
  assert.equal(element(shortcuts.toggle.label).closest().hidden, true);
  assert.equal(element(".shortcuts-hint").hidden, true);
  element(popup.pickElementBtn.elementId).click();
  element(popup.openPersonaBtn.elementId).click();
  element(popup.shortcutsSettingsBtn.elementId).click();
  assert.deepEqual(opened, [data["persona.hubUrl"], "chrome://extensions/shortcuts"]);
  await element(popup.commentForm.elementId).submit({ preventDefault() {} });
  assert.deepEqual(sent, ["persona.getDestination", popup.commentForm.message]);
});

test("changing URL rules mode within the input debounce window does not cancel saving edited rules", async t => {
  const elements = new Map();
  const data = { "persona.hubUrl": "https://hub.example.com", "persona.deviceToken": "fixture" };
  const element = id => {
    if (!elements.has(id)) elements.set(id, {
      classList: { toggle() {} },
      dataset: {},
      closest: () => element(id + "-line"),
      replaceChildren() {},
      appendChild() {},
      addEventListener(event, handler) { this[event] = handler; },
    });
    return elements.get(id);
  };
  globalThis.document = {
    getElementById: element, querySelector: element, querySelectorAll: () => [],
    head: { append() {} },
    createElement: () => ({
      className: "", textContent: "",
      setAttribute() {}, addEventListener() {}, append() {},
    }),
  };
  globalThis.window = { addEventListener() {}, close() {} };
  globalThis.chrome = {
    storage: { local: { get: async () => data, set: async patch => Object.assign(data, patch) } },
    i18n: { getUILanguage: () => "en", getMessage: key => key },
    runtime: {},
    commands: { getAll: cb => cb([]) },
    tabs: {
      create() {},
      query: (_, callback) => {
        const tabs = [{ id: 1, url: "https://article.example.com/" }];
        return callback ? callback(tabs) : Promise.resolve(tabs);
      },
      sendMessage: () => ({ ok: true }),
    },
  };
  t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {}, dispose() {} }));
  t.mock.timers.enable({ apis: ["setTimeout"] });
  t.after(() => { delete globalThis.chrome; delete globalThis.document; delete globalThis.window; });
  await import("../popup.js?url-rules-timer");
  await setImmediate();

  // Type a new URL rule, then switch mode before the 350ms debounce fires.
  element("url-rules-list").value = "docs.example.com";
  element("url-rules-list").input();
  element("url-rules-mode").value = "whitelist";
  await element("url-rules-mode").change();
  assert.equal(data["persona.urlRulesMode"], "whitelist");
  assert.equal(element("url-rules-saved").hidden, false);

  t.mock.timers.tick(350);
  await setImmediate();
  assert.equal(data["persona.urlRulesList"], "docs.example.com", "mode change flash must not cancel pending debounced rulesText save");
  assert.equal(element("url-rules-saved").hidden, false);

  t.mock.timers.tick(1400);
  assert.equal(element("url-rules-saved").hidden, true);
});

test("confirm-state polling focuses confirm-number only when entering confirm view", async t => {
  const elements = new Map();
  let focusCalls = 0;
  let pollCalls = 0;
  const data = {
    "persona.hubUrl": "https://hub.example.com",
    "persona.pendingPairing": {
      hubUrl: "https://hub.example.com",
      hubName: "Example Hub",
      id: "req-1",
      secret: "sec-1",
      qr: null,
      expiresAt: "2099-01-01T00:00:00Z",
    },
  };
  const element = id => {
    if (!elements.has(id)) elements.set(id, {
      hidden: false,
      value: "",
      textContent: "",
      classList: { toggle() {} },
      dataset: {},
      closest: () => element(id + "-line"),
      replaceChildren() {},
      appendChild() {},
      focus() { if (id === "confirm-number") focusCalls++; },
      addEventListener(event, handler) { this[event] = handler; },
    });
    return elements.get(id);
  };
  globalThis.document = {
    getElementById: element, querySelector: element, querySelectorAll: () => [],
    head: { append() {} },
    createElement: () => ({
      className: "", textContent: "",
      setAttribute() {}, addEventListener() {}, append() {},
    }),
  };
  globalThis.window = {
    addEventListener(event, handler) { this[event] = handler; },
    close() {},
  };
  globalThis.chrome = {
    storage: {
      local: {
        get: async () => data,
        set: async patch => Object.assign(data, patch),
        remove: async keys => { for (const k of [].concat(keys)) delete data[k]; },
      },
    },
    i18n: { getUILanguage: () => "en", getMessage: key => key },
    runtime: {},
    commands: { getAll: cb => cb([]) },
    tabs: {
      create() {},
      query: (_, callback) => {
        const tabs = [{ id: 1, url: "https://article.example.com/" }];
        return callback ? callback(tabs) : Promise.resolve(tabs);
      },
      sendMessage: () => ({ ok: true }),
    },
  };
  const origFetch = globalThis.fetch;
  globalThis.fetch = async () => {
    pollCalls++;
    return { ok: true, status: 200, text: async () => JSON.stringify({ state: "confirm" }) };
  };
  t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {}, dispose() {} }));
  t.mock.timers.enable({ apis: ["setTimeout"] });
  t.after(() => {
    globalThis.window?.unload?.();
    globalThis.fetch = origFetch;
    delete globalThis.chrome;
    delete globalThis.document;
    delete globalThis.window;
  });

  await import("../popup.js?confirm-focus");
  await setImmediate();
  await setImmediate();
  assert.equal(pollCalls, 1);
  assert.equal(element("confirm-form").hidden, false);
  assert.equal(focusCalls, 1, "entering confirm state must focus confirm-number once");

  t.mock.timers.tick(1500);
  await setImmediate();
  await setImmediate();
  assert.equal(pollCalls, 2);
  assert.equal(focusCalls, 1, "subsequent confirm polls must not steal focus back to confirm-number");

  t.mock.timers.tick(1500);
  await setImmediate();
  await setImmediate();
  assert.equal(pollCalls, 3);
  assert.equal(focusCalls, 1);
});

test("immediate URL-rule actions and sign-out cancel pending debounced rulesText saves", async t => {
  const elements = new Map();
  const createdButtons = [];
  let rulesListWrites = 0;
  const data = {
    "persona.hubUrl": "https://hub.example.com",
    "persona.deviceToken": "tok-1",
    "persona.deviceId": "dev-1",
    "persona.urlRulesList": "alpha.example\nbeta.example",
  };
  const element = id => {
    if (!elements.has(id)) elements.set(id, {
      hidden: false,
      value: "",
      textContent: "",
      classList: { toggle() {} },
      dataset: {},
      closest: () => element(id + "-line"),
      replaceChildren() {},
      appendChild() {},
      addEventListener(event, handler) { this[event] = handler; },
    });
    return elements.get(id);
  };
  globalThis.document = {
    getElementById: element, querySelector: element, querySelectorAll: () => [],
    head: { append() {} },
    createElement: tag => {
      const node = {
        tagName: tag.toUpperCase(),
        className: "",
        textContent: "",
        setAttribute() {},
        append() {},
        addEventListener(event, handler) { this[event] = handler; },
      };
      if (tag === "button") createdButtons.push(node);
      return node;
    },
  };
  globalThis.window = {
    addEventListener(event, handler) { this[event] = handler; },
    close() {},
  };
  globalThis.chrome = {
    storage: {
      local: {
        get: async () => data,
        set: async patch => {
          if (Object.hasOwn(patch, "persona.urlRulesList")) rulesListWrites++;
          Object.assign(data, patch);
        },
        remove: async keys => { for (const k of [].concat(keys)) delete data[k]; },
      },
    },
    i18n: { getUILanguage: () => "en", getMessage: key => key },
    runtime: {},
    commands: { getAll: cb => cb([]) },
    tabs: {
      create() {},
      query: (_, callback) => {
        const tabs = [{ id: 1, url: "https://article.example.com/" }];
        return callback ? callback(tabs) : Promise.resolve(tabs);
      },
      sendMessage: () => ({ ok: true }),
    },
  };
  const origFetch = globalThis.fetch;
  globalThis.fetch = async () => ({ ok: true, status: 200, text: async () => JSON.stringify({ ok: true }) });
  t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {}, dispose() {} }));
  t.mock.timers.enable({ apis: ["setTimeout"] });
  t.after(() => {
    globalThis.window?.unload?.();
    globalThis.fetch = origFetch;
    delete globalThis.chrome;
    delete globalThis.document;
    delete globalThis.window;
  });

  await import("../popup.js?url-rules-cancel");
  await setImmediate();

  // Case 1: Typing then clicking a chip remove button must cancel the pending debounced write.
  element("url-rules-list").value = "alpha.example\nbeta.example\ngamma.example";
  element("url-rules-list").input();
  const removeAlpha = createdButtons.at(-3);
  assert.ok(removeAlpha?.click, "expected chip remove button for alpha.example");
  await removeAlpha.click();
  assert.equal(rulesListWrites, 1);
  assert.equal(data["persona.urlRulesList"], "beta.example\ngamma.example");
  t.mock.timers.tick(350);
  await setImmediate();
  assert.equal(rulesListWrites, 1, "chip removal must cancel pending debounced rulesText save");

  // Case 2: Typing then clicking 'Disable on current site' must cancel the pending debounced write.
  element("url-rules-list").value = "beta.example\ngamma.example\ndelta.example";
  element("url-rules-list").input();
  await element(popup.urlRuleCurrentSiteBtn.elementId).click();
  assert.equal(rulesListWrites, 2);
  t.mock.timers.tick(350);
  await setImmediate();
  assert.equal(rulesListWrites, 2, "disable-current-site must cancel pending debounced rulesText save");

  // Case 3: Typing then signing out must cancel the pending debounced save and not overwrite storage after sign-out.
  const beforeSignOut = data["persona.urlRulesList"];
  element("url-rules-list").value = "stale-after-signout.example";
  element("url-rules-list").input();
  element(popup.signOutBtn.elementId).click();
  await element(popup.signOutYesBtn.elementId).click();
  t.mock.timers.tick(350);
  await setImmediate();
  assert.equal(rulesListWrites, 2, "leaving connected view on sign-out must cancel pending debounced rulesText save");
  assert.equal(data["persona.urlRulesList"], beforeSignOut);
});
