import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import test from "node:test";
import { SETUP_SCHEME, SETUP_URL, setupAsset, setupFile } from "../src/setup-page.js";

const source = (name: string) => readFile(join(import.meta.dirname, "..", "..", "src", name), "utf8");

test("the setup scheme serves its page's allowlisted files with fixed content types and nothing else", () => {
  assert.equal(SETUP_SCHEME, "persona-setup");
  assert.equal(SETUP_URL, "persona-setup://app/setup.html");
  const expected: ReadonlyArray<readonly [string, string]> = [
    ["setup.html", "text/html; charset=utf-8"],
    ["setup.css", "text/css; charset=utf-8"],
    ["setup.cjs", "text/javascript; charset=utf-8"],
    ["setup-connections.cjs", "text/javascript; charset=utf-8"],
    ["app-icon.png", "image/png"],
    ["app-icon-dark.png", "image/png"],
  ];
  for (const [name, contentType] of expected) {
    const url = `persona-setup://app/${name}`;
    const asset = setupAsset(url);
    assert.ok(asset?.file.startsWith("file://") && asset.file.endsWith(`/setup/${name}`), `${name}: ${asset?.file}`);
    assert.equal(asset?.contentType, contentType);
    assert.equal(setupFile(url), asset?.file);
    assert.deepEqual(setupAsset(url, "HEAD"), asset);
  }
  assert.equal(setupAsset(SETUP_URL, "POST"), undefined);
  assert.equal(setupFile(SETUP_URL, "PUT"), undefined);
  for (const raw of [
    "persona-setup://app/setup-preload.cjs", "persona-setup://app/main.js", "persona-setup://app/locales/en.json",
    "persona-setup://app/", "persona-setup://app/setup/setup.html", "persona-setup://app/../main.js",
    "persona-setup://app/%2e%2e/main.js", "persona-setup://app/setup%2Ehtml", "persona-setup://app/..\\main.js",
    "persona-setup://other/setup.html", "persona-setup://app:1/setup.html", "persona-setup://someone@app/setup.html",
    "persona-setup://app/setup.html?x=1", "persona-setup://app/setup.html#top", "persona-island://app/setup.html",
    "file:///setup.html", "https://app/setup.html", "not a url",
  ]) assert.equal(setupAsset(raw), undefined, raw);
});

test("packaged setup loads through the registered persona-setup scheme without relaxing fuses", async () => {
  const main = await source("main.ts");
  const registerMatches = main.match(/protocol\.registerSchemesAsPrivileged\(/g) ?? [];
  assert.equal(registerMatches.length, 1, "Electron accepts only one registerSchemesAsPrivileged call");
  assert.match(main, /scheme:\s*ISLAND_SCHEME[\s\S]*scheme:\s*SETUP_SCHEME/);
  assert.match(main, /installSetupProtocol\(\);/);
  assert.match(main, /await setup\.loadURL\(SETUP_URL\);/);
  assert.ok(!main.includes("setup.loadFile("), "setup must not load from file:// inside app.asar");

  const setupIPC = await source("setup-ipc.ts");
  assert.match(setupIPC, /sender\.getURL\(\)\s*===\s*SETUP_URL/);
  assert.ok(!setupIPC.includes("pathToFileURL"), "setup IPC must authorize only the persona-setup URL");

  const builder = await readFile(join(import.meta.dirname, "..", "..", "electron-builder.yml"), "utf8");
  assert.match(builder, /grantFileProtocolExtraPrivileges:\s*false/);
  assert.match(builder, /onlyLoadAppFromAsar:\s*true/);
  assert.match(builder, /enableEmbeddedAsarIntegrityValidation:\s*true/);
});

test("connection recovery keeps diagnostics behind the closed disclosure in all three languages", async () => {
  const { runInNewContext } = await import("node:vm");
  const html = await source("setup.html");
  assert.match(html, /<details id="error-tech-wrap"[^>]*>[\s\S]*id="error-tech-guidance"[\s\S]*id="error-tech-code"[\s\S]*<\/details>/);
  const js = await source("setup.js");
  const render = js.slice(js.indexOf("function showError("), js.indexOf("function syncLayout("));
  for (const locale of ["en", "zh-Hans", "ja"]) {
    const words: Record<string, string> = JSON.parse(await source(`locales/${locale}.json`));
    const errorTitle = { textContent: "" };
    const errorBody = { textContent: "" };
    const errorTechWrap = { open: true, hidden: true };
    const errorTechGuidance = { textContent: "", hidden: true };
    const errorTechCode = { textContent: "", hidden: true };
    const scope = {
      response: { errorCode: "", technical: "ERR_SSL_PROTOCOL_ERROR", error: "personad TLS on 18660 or 18662" },
      t: (key: string) => words[key] ?? key, errorTitle, errorBody, errorTechWrap, errorTechGuidance, errorTechCode,
      errorCard: { hidden: true },
    };
    for (const code of ["invalid_url", "tls_protocol", "connection_refused", "cert_untrusted", "unknown", "retry_failed"]) {
      scope.response.errorCode = code;
      errorTechWrap.open = true;
      runInNewContext(render + "\nshowError(response);", scope);
      assert.doesNotMatch(errorTitle.textContent + errorBody.textContent, /\b(?:personad|TLS|18660|18662|ERR_SSL_PROTOCOL_ERROR)\b/);
      assert.equal(errorTechWrap.open, false);
      assert.equal(errorTechWrap.hidden, false);
      assert.equal(errorTechCode.textContent, "ERR_SSL_PROTOCOL_ERROR");
      if (code === "tls_protocol") assert.match(errorTechGuidance.textContent, /18660.*18662/);
      if (code === "connection_refused" || code === "invalid_url") assert.match(errorTechGuidance.textContent, /personad/);
    }
    scope.response = { errorCode: "unknown", technical: "https://example.com/?token=fixture", error: "personad TLS on 18660" };
    runInNewContext(render + "\nshowError(response);", scope);
    assert.equal(errorTechWrap.hidden, true);
    assert.equal(errorBody.textContent, words.err_unknown_body);
  }
});

test("setup input detection preserves subpaths, gates HTTP-to-TLS upgrade on valid pin/port, and recognizes trailing-slash links", async () => {
  const { runInNewContext } = await import("node:vm");
  const js = await source("setup.js");
  const helpers = js.slice(js.indexOf("function stripQuotes("), js.indexOf("function updateInputDetection("));
  const scope = { URL, URLSearchParams };
  const detect = runInNewContext(`${helpers}\ndetectInputKind;`, scope) as (raw: string) => {
    kind: string;
    linkURL?: string;
    suggestedHub?: string;
    hasPin?: boolean;
  };
  const validFP = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA";

  // Direct-TLS link with subpath preserves /persona/ on the upgraded HTTPS hub address.
  const subpathTLS = detect(
    `persona-link pair 'persona://link?url=http%3A%2F%2F192.0.2.10%3A18660%2Fpersona&tls=18662&fp=${validFP}&token=jp_1'`,
  );
  assert.equal(subpathTLS.kind, "link");
  assert.equal(subpathTLS.suggestedHub, "https://192.0.2.10:18662/persona/");

  // Without a valid SPKI pin or with an out-of-range tls port, HTTP stays HTTP instead of upgrading to broken HTTPS.
  const noPin = detect("persona://link?url=http%3A%2F%2F192.0.2.10%3A18660%2Fpersona&tls=18662&token=jp_1");
  assert.equal(noPin.kind, "link");
  assert.equal(noPin.suggestedHub, "http://192.0.2.10:18660/persona/");

  const badPort = detect(`persona://link?url=http%3A%2F%2F192.0.2.10%3A18660%2Fpersona&tls=70000&fp=${validFP}&token=jp_1`);
  assert.equal(badPort.kind, "link");
  assert.equal(badPort.suggestedHub, "http://192.0.2.10:18660/persona/");

  // Non-HTTP(S) or credentialed url parameters must not be suggested as a Hub address.
  assert.equal(detect("persona://link?url=javascript%3Aalert(1)&token=jp_1").suggestedHub, "");
  assert.equal(detect("persona://link?url=https%3A%2F%2Fuser%3Apass%40hub.example&token=jp_1").suggestedHub, "");

  // Trailing-slash persona://link/? and persona://pair/? match link-contract.cts and connect-input.ts; fragments on link are rejected.
  const trailingLink = detect("persona://link/?url=https%3A%2F%2Fhub.example%2Fpersona&token=jp_1");
  assert.equal(trailingLink.kind, "link");
  assert.equal(trailingLink.suggestedHub, "https://hub.example/persona/");
  assert.equal(detect("persona://link?url=https%3A%2F%2Fhub.example&token=jp_1#frag").kind, "hub");

  const trailingPair = detect(`persona://pair/?url=https%3A%2F%2Fhub.example%2Fpersona&token=jp_1&fp=${validFP}`);
  assert.equal(trailingPair.kind, "pair");
  assert.equal(trailingPair.hasPin, true);

  // Pasted POST /api/v1/auth/pair-codes JSON replies are detected as pair (with fallback to pair_url), while
  // computer-pairing JSON replies stay link (or non-pair when machine is set without pair_url).
  const pairJSON = detect(JSON.stringify({
    token: "",
    url: "",
    fp: "",
    pair_url: `persona://pair?url=http%3A%2F%2F192.0.2.10%3A18660&token=jp_json&fp=${validFP}&tls=18662`,
  }));
  assert.equal(pairJSON.kind, "pair");
  assert.equal(pairJSON.hasPin, true);

  const directPairJSON = detect(`'${JSON.stringify({ token: "jp_plain", url: "https://hub.example.com" })}'`);
  assert.equal(directPairJSON.kind, "pair");
  assert.equal(directPairJSON.hasPin, false);

  const machineJSON = detect(JSON.stringify({ token: "jp_machine", url: "https://hub.example.com", machine: "laptop" }));
  assert.equal(machineJSON.kind, "hub");

  const escapedLinkJSON = detect(
    `{"pair_url":"persona:\\/\\/link?url=http%3A%2F%2F192.0.2.10%3A18660&tls=18662&fp=${validFP}&token=jp_1"}`,
  );
  assert.equal(escapedLinkJSON.kind, "link");
  assert.equal(escapedLinkJSON.suggestedHub, "https://192.0.2.10:18662/");
});

test("first-run onboarding keeps the no-hub guidance inside the collapsed help region with keyboard-accessible disclosure", async () => {
  const { runInNewContext } = await import("node:vm");
  const html = await source("setup.html");
  assert.match(
    html,
    /<button id="toggle-help"[^>]*aria-expanded="false"[^>]*aria-controls="onboarding-help"/,
    "help toggle must start collapsed with aria-expanded and aria-controls",
  );
  const helpMatch = html.match(/<div id="onboarding-help"([^>]*)>([\s\S]*?)<\/div>\s*<\/div>\s*<!-- Persona Link section -->/);
  assert.ok(helpMatch, "setup.html must define #onboarding-help");
  const helpAttrs = helpMatch[1] ?? "";
  const helpInner = helpMatch[2] ?? "";
  assert.match(helpAttrs, /\bhidden\b/, "#onboarding-help must start hidden so default first-screen layout stays clean");
  assert.match(helpAttrs, /role="region"/, "#onboarding-help must expose a region landmark");
  assert.match(helpAttrs, /aria-labelledby="toggle-help"/, "#onboarding-help must be labelled by #toggle-help");

  const disclosureMatch = helpInner.match(/<details id="onboarding-no-hub"([^>]*)>([\s\S]*?)<\/details>/);
  assert.ok(disclosureMatch, "#onboarding-no-hub disclosure must live inside #onboarding-help");
  const disclosureAttrs = disclosureMatch[1] ?? "";
  const disclosureInner = disclosureMatch[2] ?? "";
  assert.doesNotMatch(disclosureAttrs, /\bopen\b/, "#onboarding-no-hub must start closed");
  assert.match(disclosureInner, /<summary[^>]*>[\s\S]*<svg[\s\S]*<span data-i18n="help_no_hub_toggle"><\/span>[\s\S]*<\/summary>/);
  for (const key of ["help_no_hub_what", "help_no_hub_others", "help_no_hub_yours"]) {
    assert.match(disclosureInner, new RegExp(`data-i18n="${key}"`), `#onboarding-no-hub must render ${key}`);
  }

  const js = await source("setup.js");
  const start = js.indexOf('toggleHelpButton.addEventListener("click"');
  const end = js.indexOf('openLinkViewButton.addEventListener("click"', start);
  assert.notEqual(start, -1, "setup.js must wire toggleHelpButton");
  assert.notEqual(end, -1, "setup.js must keep openLinkViewButton after help handlers");
  const snippet = js.slice(start, end);

  let clickHandler: (() => void) | undefined;
  let toggleHandler: (() => void) | undefined;
  let helpScrolled = 0;
  let noHubScrolled = 0;
  const attrs = new Map<string, string>([["aria-expanded", "false"]]);
  const onboardingHelp = {
    hidden: true,
    scrollIntoView() { helpScrolled += 1; },
  };
  const onboardingNoHub = {
    open: false,
    addEventListener(event: string, fn: () => void) {
      if (event === "toggle") toggleHandler = fn;
    },
    scrollIntoView() { noHubScrolled += 1; },
  };
  const toggleHelpButton = {
    addEventListener(event: string, fn: () => void) {
      if (event === "click") clickHandler = fn;
    },
    setAttribute(name: string, value: string) {
      attrs.set(name, value);
    },
  };
  runInNewContext(snippet, { toggleHelpButton, onboardingHelp, onboardingNoHub });
  assert.ok(clickHandler, "toggleHelpButton must register a click listener");
  assert.ok(toggleHandler, "onboardingNoHub must register a toggle listener");

  clickHandler();
  assert.equal(onboardingHelp.hidden, false);
  assert.equal(attrs.get("aria-expanded"), "true");
  assert.equal(helpScrolled, 1);

  onboardingNoHub.open = true;
  toggleHandler();
  assert.equal(noHubScrolled, 1);

  clickHandler();
  assert.equal(onboardingHelp.hidden, true);
  assert.equal(attrs.get("aria-expanded"), "false");
  assert.equal(onboardingNoHub.open, false, "collapsing help resets the nested no-hub disclosure");
});

test("beginner onboarding and connection-failure copy are complete, aligned with current paths, and free of CLI walls in all locales", async () => {
  const expectedPaths: Record<"en" | "zh-Hans" | "ja", readonly string[]> = {
    en: [
      "Settings › Devices",
      "Settings › Devices & Persona Server › Devices & Pairing › Devices",
      "Settings › Advanced › Devices",
    ],
    "zh-Hans": [
      "设置 › 设备",
      "设置 › 设备与 Persona 服务器 › 设备与配对 › 设备",
      "设置 › 高级 › 设备",
    ],
    ja: [
      "設定 › デバイス",
      "設定 › デバイスと Persona サーバー › デバイスとペアリング › デバイス",
      "設定 › 詳細 › デバイス",
    ],
  };
  const cliWall = /\b(?:personad|persona-link|curl|docker|brew|npm|ssh)\b|`|\$\s/;
  const techLeak = /\b(?:personad|TLS|18660|18662|ERR_[A-Z0-9_]+)\b/;
  const requiredHelpKeys = [
    "hub_hint",
    "help_toggle",
    "help_step_1",
    "help_step_2",
    "help_no_hub_toggle",
    "help_no_hub_what",
    "help_no_hub_others",
    "help_no_hub_yours",
  ] as const;
  const recoveryErrorBodies = [
    "err_invalid_url_body",
    "err_cert_untrusted_body",
    "err_cert_pin_mismatch_body",
    "err_cert_expired_body",
    "err_tls_protocol_body",
    "err_connection_refused_body",
    "err_dns_failed_body",
    "err_timeout_body",
    "err_offline_body",
    "err_unknown_body",
    "hub_connection_failed",
    "hub_connection_retry_failed",
  ] as const;

  for (const locale of ["en", "zh-Hans", "ja"] as const) {
    const words: Record<string, string> = JSON.parse(await source(`locales/${locale}.json`));
    for (const key of requiredHelpKeys) {
      const value = words[key];
      assert.ok(typeof value === "string" && value.trim().length > 0, `${locale}.${key} must be non-empty`);
      assert.doesNotMatch(value, cliWall, `${locale}.${key} must not contain raw CLI commands`);
      assert.doesNotMatch(value, techLeak, `${locale}.${key} must stay plain-language`);
    }
    for (const path of expectedPaths[locale]) {
      assert.ok((words.help_step_1 ?? "").includes(path), `${locale}.help_step_1 must include current Settings path: ${path}`);
    }
    for (const key of recoveryErrorBodies) {
      const value = words[key];
      assert.ok(typeof value === "string" && value.trim().length > 0, `${locale}.${key} must be non-empty`);
      assert.doesNotMatch(value, techLeak, `${locale}.${key} must keep technical details behind disclosure`);
    }
  }
});

interface MockElement {
  id: string;
  hidden: boolean;
  disabled: boolean;
  checked: boolean;
  open: boolean;
  value: string;
  textContent: string;
  className: string;
  dataset: Record<string, string>;
  attributes: Map<string, string>;
  listeners: Map<string, Array<(event?: unknown) => unknown>>;
  children: Map<string, MockElement>;
  classList: { add: (...c: string[]) => void; toggle: (c: string, force?: boolean) => void; values: Set<string> };
  addEventListener: (event: string, fn: (event?: unknown) => unknown) => void;
  dispatch: (event: string, payload?: unknown) => Promise<void>;
  setAttribute: (name: string, value: string) => void;
  querySelector: (selector: string) => MockElement;
  closest: (selector: string) => MockElement;
  cloneNode: () => MockElement;
  append: (...nodes: unknown[]) => void;
  focus: () => void;
  scrollIntoView: () => void;
}

function makeElement(id: string): MockElement {
  const classes = new Set<string>();
  const children = new Map<string, MockElement>();
  const listeners = new Map<string, Array<(event?: unknown) => unknown>>();
  const el: MockElement = {
    id,
    hidden: false,
    disabled: false,
    checked: false,
    open: false,
    value: "",
    textContent: "",
    className: "",
    dataset: {},
    attributes: new Map(),
    listeners,
    children,
    classList: {
      values: classes,
      add(...names: string[]) { for (const n of names) classes.add(n); },
      toggle(name: string, force?: boolean) {
        if (force === undefined) {
          if (classes.has(name)) classes.delete(name);
          else classes.add(name);
        } else if (force) classes.add(name);
        else classes.delete(name);
      },
    },
    addEventListener(event, fn) {
      const list = listeners.get(event) ?? [];
      list.push(fn);
      listeners.set(event, list);
    },
    async dispatch(event, payload = { preventDefault() {} }) {
      for (const fn of listeners.get(event) ?? []) {
        await fn(payload);
      }
    },
    setAttribute(name, value) { el.attributes.set(name, value); },
    querySelector(selector) {
      let child = children.get(selector);
      if (!child) {
        child = makeElement(`${id} ${selector}`);
        children.set(selector, child);
      }
      return child;
    },
    closest(selector) {
      return el.querySelector(selector);
    },
    cloneNode() {
      return makeElement(`${id}:clone`);
    },
    append() {},
    focus() {},
    scrollIntoView() {},
  };
  return el;
}

async function mountSetupScript(desktopSetup: Record<string, unknown>) {
  const { runInNewContext } = await import("node:vm");
  const js = await source("setup.js");
  const elements = new Map<string, MockElement>();
  const get = (selector: string) => {
    let el = elements.get(selector);
    if (!el) {
      el = makeElement(selector);
      elements.set(selector, el);
    }
    return el;
  };
  const body = makeElement("body");
  const document = {
    body,
    documentElement: { lang: "en" },
    querySelector: get,
    querySelectorAll: () => [],
  };
  const window = { desktopSetup };
  runInNewContext(js, { document, window, URL, setTimeout, clearTimeout, console });
  for (let i = 0; i < 6; i += 1) await Promise.resolve();
  return { get };
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

async function flushMicrotasks() {
  for (let i = 0; i < 8; i += 1) await Promise.resolve();
}

test("setup.js recovers pluginToggle on linkCommand rejection and prevents stale refreshLink or concurrent commands from stomping state", async () => {
  const statusQueue: Array<ReturnType<typeof deferred<Record<string, unknown>>>> = [];
  const commandQueue: Array<{ value: unknown; d: ReturnType<typeof deferred<Record<string, unknown>>> }> = [];
  const baseStatus = {
    available: true,
    running: true,
    machine: "mac",
    link: { state: "connected" },
    claude_plugin: { state: "not_installed", auto: false, version: "" },
  };
  const { get } = await mountSetupScript({
    getHub: async () => ({ address: "https://hub.example", connectionFailed: false, mode: "settings", platform: "darwin", locale: "en", strings: {}, shortcuts: [] }),
    getLaunchAtLogin: async () => ({ enabled: false, requiresApproval: false }),
    setLaunchAtLogin: async (enabled: boolean) => ({ enabled, requiresApproval: false }),
    saveHub: async () => ({ ok: true }),
    openExternal: () => {},
    linkStatus: () => {
      if (statusQueue.length === 0) return Promise.resolve(baseStatus);
      const next = statusQueue.shift()!;
      return next.promise;
    },
    linkCommand: (value: unknown) => {
      const d = deferred<Record<string, unknown>>();
      commandQueue.push({ value, d });
      return d.promise;
    },
  });

  const pluginToggle = get("#claude-plugin");
  const reconnectBtn = get("#link-reconnect");
  const nodeInstallBtn = get("#node-install");
  const linkRefreshBtn = get("#link-refresh");
  const linkState = get("#link-state");
  assert.equal(pluginToggle.disabled, false);
  assert.equal(pluginToggle.checked, false);

  // 1. Out-of-order refreshLink: older response arriving after newer response must not overwrite UI.
  const slowRefresh = deferred<Record<string, unknown>>();
  const fastRefresh = deferred<Record<string, unknown>>();
  statusQueue.push(slowRefresh, fastRefresh);
  const r1 = linkRefreshBtn.dispatch("click");
  const r2 = linkRefreshBtn.dispatch("click");
  fastRefresh.resolve(baseStatus);
  await r2;
  await flushMicrotasks();
  assert.equal(reconnectBtn.disabled, false);
  slowRefresh.resolve({ available: false });
  await r1;
  await flushMicrotasks();
  assert.equal(reconnectBtn.disabled, false, "stale linkStatus must not disable link controls");
  assert.notEqual(linkState.textContent, "link_absent", "stale linkStatus must not overwrite newer link state");

  // 2. Concurrent link commands are serialized and stale refreshLink cannot prematurely re-enable controls.
  const staleDuringCommand = deferred<Record<string, unknown>>();
  statusQueue.push(staleDuringCommand);
  const staleRefreshPromise = linkRefreshBtn.dispatch("click");

  const reconnectPromise = reconnectBtn.dispatch("click");
  const duplicateInstallPromise = nodeInstallBtn.dispatch("click");
  assert.equal(commandQueue.length, 1, "concurrent link commands must be rejected while one is in flight");
  assert.equal(reconnectBtn.disabled, true);
  assert.equal(nodeInstallBtn.disabled, true);
  assert.equal(pluginToggle.disabled, true);

  // An in-flight refreshLink that started before command() resolves mid-command: must not re-enable controls.
  staleDuringCommand.resolve(baseStatus);
  await staleRefreshPromise;
  await flushMicrotasks();
  assert.equal(reconnectBtn.disabled, true, "stale refreshLink must not re-enable reconnect mid-command");
  assert.equal(pluginToggle.disabled, true, "stale refreshLink must not re-enable pluginToggle mid-command");

  // Toggle plugin while command is running: must revert immediately without sending another command.
  pluginToggle.checked = true;
  await pluginToggle.dispatch("change");
  assert.equal(pluginToggle.checked, false, "pluginToggle must revert when blocked by an active command");
  assert.equal(commandQueue.length, 1);

  commandQueue.shift()!.d.resolve({ ok: true, stdout: "ok" });
  await Promise.all([reconnectPromise, duplicateInstallPromise]);
  await flushMicrotasks();
  assert.equal(reconnectBtn.disabled, false);
  assert.equal(pluginToggle.disabled, false);

  // 3. Rejecting linkCommand on pluginToggle must still recover pluginToggle (not leave it stuck disabled/checked).
  const refreshAfterReject = deferred<Record<string, unknown>>();
  statusQueue.push(refreshAfterReject);
  pluginToggle.checked = true;
  const togglePromise = pluginToggle.dispatch("change");
  assert.equal(commandQueue.length, 1);
  assert.equal(pluginToggle.disabled, true);
  commandQueue.shift()!.d.reject(new Error("ipc failed"));
  refreshAfterReject.reject(new Error("status failed"));
  await togglePromise;
  await flushMicrotasks();
  assert.equal(pluginToggle.disabled, false, "pluginToggle must recover when linkCommand and refreshLink reject");
  assert.equal(pluginToggle.checked, false, "pluginToggle must revert checked state when refreshLink cannot confirm");
  assert.equal(reconnectBtn.disabled, false, "link buttons must recover when refreshLink fails after a command");
});

test("setup.js guards #retry against concurrent saveHub calls with #connect and double-clicks", async () => {
  const saves: Array<{ raw: string; d: ReturnType<typeof deferred<Record<string, unknown>>> }> = [];
  const { get } = await mountSetupScript({
    getHub: async () => ({ address: "https://hub.example", connectionFailed: true, mode: "recovery", platform: "darwin", locale: "en", strings: {}, shortcuts: [] }),
    getLaunchAtLogin: async () => ({ enabled: false, requiresApproval: false }),
    setLaunchAtLogin: async (enabled: boolean) => ({ enabled, requiresApproval: false }),
    saveHub: (raw: string) => {
      const d = deferred<Record<string, unknown>>();
      saves.push({ raw, d });
      return d.promise;
    },
    openExternal: () => {},
    linkStatus: async () => ({ available: false }),
    linkCommand: async () => ({ ok: true }),
  });

  const retryButton = get("#retry");
  const form = get("#connect");

  const retry1 = retryButton.dispatch("click");
  const retry2 = retryButton.dispatch("click");
  const formSubmit = form.dispatch("submit");
  assert.equal(saves.length, 1, "retry double-click and overlapping form submit must share isConnecting");
  assert.equal(retryButton.disabled, true);

  saves.shift()!.d.resolve({ ok: true });
  await Promise.all([retry1, retry2, formSubmit]);
  await flushMicrotasks();
  assert.equal(retryButton.disabled, false);
});

test("setup.js ignores superseded refreshLink during command recovery and preserves succeeded plugin toggle on refresh failure", async () => {
  const statusQueue: Array<ReturnType<typeof deferred<Record<string, unknown>>>> = [];
  const commandQueue: Array<{ value: unknown; d: ReturnType<typeof deferred<Record<string, unknown>>> }> = [];
  const baseStatus = {
    available: true,
    running: true,
    machine: "mac",
    link: { state: "connected" },
    claude_plugin: { state: "not_installed", auto: false, version: "" },
  };
  const { get } = await mountSetupScript({
    getHub: async () => ({ address: "https://hub.example", connectionFailed: false, mode: "settings", platform: "darwin", locale: "en", strings: {}, shortcuts: [] }),
    getLaunchAtLogin: async () => ({ enabled: false, requiresApproval: false }),
    setLaunchAtLogin: async (enabled: boolean) => ({ enabled, requiresApproval: false }),
    saveHub: async () => ({ ok: true }),
    openExternal: () => {},
    linkStatus: () => {
      if (statusQueue.length === 0) return Promise.resolve(baseStatus);
      return statusQueue.shift()!.promise;
    },
    linkCommand: (value: unknown) => {
      const d = deferred<Record<string, unknown>>();
      commandQueue.push({ value, d });
      return d.promise;
    },
  });

  const reconnectBtn = get("#link-reconnect");
  const nodeInstallBtn = get("#node-install");
  const linkRefreshBtn = get("#link-refresh");
  const pluginToggle = get("#claude-plugin");

  // 1. Superseded refreshLink from command 1 settling while command 2 is running must NOT re-enable controls.
  const cmd1Refresh = deferred<Record<string, unknown>>();
  const manualRefresh = deferred<Record<string, unknown>>();
  statusQueue.push(cmd1Refresh, manualRefresh);

  const cmd1 = reconnectBtn.dispatch("click");
  commandQueue.shift()!.d.resolve({ ok: true, stdout: "reconnected" });
  await flushMicrotasks();

  // Manual refresh supersedes cmd1's refreshLink and enables controls.
  const manual = linkRefreshBtn.dispatch("click");
  manualRefresh.resolve(baseStatus);
  await manual;
  await flushMicrotasks();
  assert.equal(reconnectBtn.disabled, false);

  // Command 2 starts while cmd1's refreshLink is still pending.
  const cmd2 = nodeInstallBtn.dispatch("click");
  assert.equal(commandQueue.length, 1);
  assert.equal(reconnectBtn.disabled, true);
  assert.equal(nodeInstallBtn.disabled, true);
  assert.equal(pluginToggle.disabled, true);

  // Command 1's superseded refreshLink settles (resolves) while command 2 is still running.
  cmd1Refresh.resolve(baseStatus);
  await cmd1;
  await flushMicrotasks();
  assert.equal(reconnectBtn.disabled, true, "superseded refreshLink must not re-enable reconnect while command 2 runs");
  assert.equal(nodeInstallBtn.disabled, true, "superseded refreshLink must not re-enable node-install while command 2 runs");
  assert.equal(pluginToggle.disabled, true, "superseded refreshLink must not re-enable pluginToggle while command 2 runs");

  // Finish command 2 cleanly.
  commandQueue.shift()!.d.resolve({ ok: true, stdout: "installed" });
  await cmd2;
  await flushMicrotasks();
  assert.equal(reconnectBtn.disabled, false);
  assert.equal(pluginToggle.disabled, false);

  // 2. When plugin-install linkCommand succeeds but trailing linkStatus fails, keep checked=true and re-enable toggle.
  const failedRefreshAfterSuccess = deferred<Record<string, unknown>>();
  statusQueue.push(failedRefreshAfterSuccess);
  pluginToggle.checked = true;
  const pluginInstall = pluginToggle.dispatch("change");
  commandQueue.shift()!.d.resolve({ ok: true, stdout: "plugin installed" });
  failedRefreshAfterSuccess.reject(new Error("status temporarily unavailable"));
  await pluginInstall;
  await flushMicrotasks();
  assert.equal(pluginToggle.disabled, false, "pluginToggle must re-enable after trailing refreshLink fails");
  assert.equal(pluginToggle.checked, true, "succeeded plugin-install must not revert checked state when only refreshLink fails");

  // 3. When a manual refresh supersedes a command's refresh and then fails, controls must still recover.
  const supersededRefresh = deferred<Record<string, unknown>>();
  const failingManualRefresh = deferred<Record<string, unknown>>();
  statusQueue.push(supersededRefresh, failingManualRefresh);
  const cmd3 = reconnectBtn.dispatch("click");
  commandQueue.shift()!.d.resolve({ ok: true, stdout: "ok" });
  await flushMicrotasks();
  const manualFail = linkRefreshBtn.dispatch("click");
  failingManualRefresh.reject(new Error("linkStatus failed"));
  await manualFail;
  supersededRefresh.resolve(baseStatus);
  await cmd3;
  await flushMicrotasks();
  assert.equal(reconnectBtn.disabled, false, "failing superseding manual refresh must still restore link controls");
  assert.equal(pluginToggle.disabled, false, "failing superseding manual refresh must still restore pluginToggle");
});

test("setup.js synchronizes hub form busy feedback when #retry or #use-paired-hub is pending", async () => {
  const saves: Array<{ raw: string; d: ReturnType<typeof deferred<Record<string, unknown>>> }> = [];
  const { get } = await mountSetupScript({
    getHub: async () => ({ address: "https://hub.example", connectionFailed: true, mode: "recovery", platform: "darwin", locale: "en", strings: {}, shortcuts: [] }),
    getLaunchAtLogin: async () => ({ enabled: false, requiresApproval: false }),
    setLaunchAtLogin: async (enabled: boolean) => ({ enabled, requiresApproval: false }),
    saveHub: (raw: string) => {
      const d = deferred<Record<string, unknown>>();
      saves.push({ raw, d });
      return d.promise;
    },
    openExternal: () => {},
    linkStatus: async () => ({ available: false }),
    linkCommand: async () => ({ ok: true }),
  });

  const retryButton = get("#retry");
  const localSettingsButton = get("#local-settings");
  const connectSubmit = get("#connect-submit");
  const hubField = get("#hub");

  const retryPromise = retryButton.dispatch("click");
  // User switches to Local settings while retry is still in flight.
  localSettingsButton.dispatch("click");
  assert.equal(retryButton.disabled, true);
  assert.equal(connectSubmit.disabled, true, "#connect-submit must reflect pending retry instead of staying enabled");
  assert.equal(hubField.disabled, true, "#hub must stay disabled while retry saveHub is in flight");
  assert.equal(connectSubmit.querySelector(".btn-spinner").hidden, false, "#connect-submit spinner must be visible during retry");

  saves.shift()!.d.resolve({ ok: true });
  await retryPromise;
  await flushMicrotasks();
  assert.equal(connectSubmit.disabled, false);
  assert.equal(hubField.disabled, false);
  assert.equal(retryButton.disabled, false);
  assert.equal(connectSubmit.querySelector(".btn-spinner").hidden, true);
});

test("setup.js completes startup refreshLink when shortcuts are missing or getLaunchAtLogin rejects, and handles getHub rejection", async (t) => {
  const unhandled: unknown[] = [];
  const onUnhandled = (reason: unknown) => { unhandled.push(reason); };
  process.on("unhandledRejection", onUnhandled);
  t.after(() => process.removeListener("unhandledRejection", onUnhandled));

  let linkStatusCalls = 0;
  const { get } = await mountSetupScript({
    // Mirrors setup-ipc.ts fallback payload when shortcuts is omitted.
    getHub: async () => ({ address: "" }),
    getLaunchAtLogin: async () => { throw new Error("login item unavailable"); },
    setLaunchAtLogin: async (enabled: boolean) => ({ enabled, requiresApproval: false }),
    saveHub: async () => ({ ok: true }),
    openExternal: async () => {},
    linkStatus: async () => {
      linkStatusCalls += 1;
      return {
        available: true,
        running: true,
        machine: "studio-mac",
        link: { state: "connected" },
        claude_plugin: { state: "not_installed", auto: false, version: "" },
      };
    },
    linkCommand: async () => ({ ok: true }),
  });
  await new Promise<void>(resolve => setImmediate(resolve));

  assert.deepEqual(unhandled, [], "missing shortcuts or getLaunchAtLogin failure must not cause unhandled rejections");
  assert.equal(linkStatusCalls, 1, "refreshLink must still run when shortcuts are missing and getLaunchAtLogin rejects");
  assert.match(get("#link-state").textContent, /studio-mac/, "link status UI must still initialize");

  // Also ensure a rejecting getHub() does not produce an unhandled rejection.
  await mountSetupScript({
    getHub: async () => { throw new Error("hub IPC unavailable"); },
    getLaunchAtLogin: async () => ({ enabled: false, requiresApproval: false }),
    setLaunchAtLogin: async (enabled: boolean) => ({ enabled, requiresApproval: false }),
    saveHub: async () => ({ ok: true }),
    openExternal: async () => {},
    linkStatus: async () => ({ available: false }),
    linkCommand: async () => ({ ok: true }),
  });
  await new Promise<void>(resolve => setImmediate(resolve));
  assert.deepEqual(unhandled, [], "rejecting getHub() during startup must not cause an unhandled rejection");
});

test("setup.js blocks #pair submit during active link commands and catches #link-install IPC failures", async (t) => {
  const unhandled: unknown[] = [];
  const onUnhandled = (reason: unknown) => { unhandled.push(reason); };
  process.on("unhandledRejection", onUnhandled);
  t.after(() => process.removeListener("unhandledRejection", onUnhandled));

  const commandQueue: Array<{ value: unknown; d: ReturnType<typeof deferred<Record<string, unknown>>> }> = [];
  let failGetHub = false;
  let openExternalCalls: string[] = [];
  const baseStatus = {
    available: true,
    running: true,
    machine: "mac",
    link: { state: "connected" },
    claude_plugin: { state: "not_installed", auto: false, version: "" },
  };
  const { get } = await mountSetupScript({
    getHub: async () => {
      if (failGetHub) throw new Error("ipc closed");
      return { address: "https://hub.example/", connectionFailed: false, mode: "settings", platform: "darwin", locale: "en", strings: {}, shortcuts: [] };
    },
    getLaunchAtLogin: async () => ({ enabled: false, requiresApproval: false }),
    setLaunchAtLogin: async (enabled: boolean) => ({ enabled, requiresApproval: false }),
    saveHub: async () => ({ ok: true }),
    openExternal: async (url: string) => {
      openExternalCalls.push(url);
      throw new Error("xdg-open failed");
    },
    linkStatus: async () => baseStatus,
    linkCommand: (value: unknown) => {
      const d = deferred<Record<string, unknown>>();
      commandQueue.push({ value, d });
      return d.promise;
    },
  });

  // 1. Submitting #pair with empty input while #link-reconnect is running must not overwrite the working banner with pair_hint.
  const reconnectBtn = get("#link-reconnect");
  const pairForm = get("#pair");
  const pairInput = get("#pair-link");
  const linkResult = get("#link-result");

  const reconnectPromise = reconnectBtn.dispatch("click");
  assert.equal(commandQueue.length, 1);
  assert.equal(linkResult.textContent, "working");

  pairInput.value = "";
  await pairForm.dispatch("submit");
  assert.equal(linkResult.textContent, "working", "submitting empty #pair during an active link command must not clobber #link-result");
  assert.equal(commandQueue.length, 1);

  commandQueue.shift()!.d.resolve({ ok: true, stdout: "reconnected" });
  await reconnectPromise;
  await flushMicrotasks();

  // 2. #link-install must handle both openExternal() and getHub() rejections without unhandledRejection.
  const linkInstallBtn = get("#link-install");
  await linkInstallBtn.dispatch("click");
  await new Promise<void>(resolve => setImmediate(resolve));
  assert.deepEqual(openExternalCalls, ["https://hub.example/machines"]);
  assert.deepEqual(unhandled, [], "openExternal rejection in #link-install must not escape as unhandledRejection");

  failGetHub = true;
  await linkInstallBtn.dispatch("click");
  await new Promise<void>(resolve => setImmediate(resolve));
  assert.deepEqual(unhandled, [], "getHub rejection in #link-install must not escape as unhandledRejection");
});

test("an opened pairing link fills the address field, names its host and waits for the user", async () => {
  let link: string | undefined = "persona://pair?url=https%3A%2F%2Fnew.example.test%3A8443&token=jp_once";
  let opened = () => {};
  const connected: string[] = [];
  const strings = JSON.parse(await source("locales/en.json"));
  const { get } = await mountSetupScript({
    getHub: async () => ({ address: "", connectionFailed: false, mode: "onboarding", platform: "darwin", locale: "en", strings }),
    setHub: async (address: string) => { connected.push(address); return { ok: true }; },
    takePairingLink: async () => { const taken = link; link = undefined; return taken; },
    onPairingLink: (listener: () => void) => { opened = listener; },
    getLaunchAtLogin: async () => ({ enabled: false }),
    linkStatus: async () => ({ available: false }),
  });
  await new Promise(resolve => setImmediate(resolve));
  assert.match(get("#hub").value, /^persona:\/\/pair/);
  assert.equal(get("#input-detect-text").textContent, "Pairing link for new.example.test:8443. Connect only if you requested it.");
  get("#hub").value = "typed.example.test";
  opened();
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(get("#hub").value, "typed.example.test");
  link = "persona://pair?url=https%3A%2F%2Fsecond.example.test&token=jp_two";
  opened();
  await new Promise(resolve => setImmediate(resolve));
  assert.match(get("#input-detect-text").textContent, /second\.example\.test/);
  assert.deepEqual(connected, []);
});
