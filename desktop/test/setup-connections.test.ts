import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import test from "node:test";
import { runInNewContext } from "node:vm";
import { describeConnection, parseConnectionEdit } from "../src/connection-settings.js";
import type { ConnectionEdit, ConnectionEditResult, ConnectionSnapshot } from "../src/connection-settings.js";
import { toHubGroup } from "../src/hub-group.js";

const source = (name: string) => readFile(join(import.meta.dirname, "..", "..", "src", name), "utf8");
const PRIMARY = "https://hub.example.test/";
const SPARE = "https://spare.example.test/";
const MEMBER = "https://member.example.test:18662/";

class FakeNode {
  readonly children: FakeNode[] = [];
  readonly attributes = new Map<string, string>();
  readonly dataset: Record<string, string> = {};
  readonly listeners = new Map<string, (event: unknown) => void>();
  readonly toggled = new Set<string>();
  readonly classList = { toggle: (name: string, on: boolean) => { if (on) this.toggled.add(name); else this.toggled.delete(name); } };
  hidden = false;
  disabled = false;
  checked = false;
  open = false;
  className = "";
  type = "";
  name = "";
  value = "";
  title = "";
  focused = 0;
  private words = "";
  constructor(readonly tag: string) {}
  get textContent(): string { return this.words + this.children.map(child => child.textContent).join(" "); }
  set textContent(value: string) { this.words = value; this.children.length = 0; }
  append(...nodes: FakeNode[]) { this.children.push(...nodes); }
  replaceChildren(...nodes: FakeNode[]) { this.children.splice(0, this.children.length, ...nodes); }
  setAttribute(name: string, value: string) { this.attributes.set(name, value); }
  addEventListener(event: string, listener: (event: unknown) => void) { this.listeners.set(event, listener); }
  fire(event: string, detail: object = {}) { this.listeners.get(event)!({ preventDefault() {}, ...detail }); }
  focus() { this.focused += 1; }
  all(): FakeNode[] { return this.children.flatMap(child => [child, ...child.all()]); }
  querySelectorAll(): FakeNode[] { return this.all().filter(node => node.dataset.key); }
}

function snapshot(change: Partial<ConnectionSnapshot> = {}): ConnectionSnapshot {
  const group = toHubGroup({
    primary: PRIMARY,
    hubId: "hub-a",
    addresses: [
      { url: PRIMARY, source: "paired", enabled: true },
      { url: SPARE, source: "manual", enabled: true, pin: "a".repeat(43), pinNext: "b".repeat(43) },
      { url: MEMBER, source: "mesh", enabled: false, member: true, memberHubId: "hub-m", memberName: "Studio", offline: true },
    ],
  });
  return { ...describeConnection(group, PRIMARY, new Map([[PRIMARY, { outcome: "answers", rttMs: 12 }], [SPARE, { outcome: "tls_error" }]])), ...change };
}

async function mount(options: {
  snapshot?: ConnectionSnapshot;
  edit?: (edit: ConnectionEdit) => Promise<ConnectionEditResult>;
}) {
  const nodes = new Map<string, FakeNode>();
  const get = (selector: string) => {
    if (!nodes.has(selector)) nodes.set(selector, new FakeNode(selector));
    return nodes.get(selector)!;
  };
  let changed = () => {};
  const calls = { edits: [] as unknown[], tests: 0, reads: 0 };
  const strings = JSON.parse(await source("locales/en.json"));
  const window = { desktopSetup: {
    getHub: async () => ({ strings }),
    getConnection: async () => { calls.reads += 1; return options.snapshot; },
    testConnection: async () => { calls.tests += 1; return options.snapshot; },
    editConnection: async (edit: ConnectionEdit) => { calls.edits.push({ ...edit }); return options.edit ? options.edit(edit) : { ok: true }; },
    onConnectionChange: (listener: () => void) => { changed = listener; },
  } };
  const body = new FakeNode("body");
  const document = {
    querySelector: get,
    createElement: (tag: string) => new FakeNode(tag),
    createElementNS: (_: string, tag: string) => new FakeNode(tag),
    body,
    activeElement: body,
  };
  runInNewContext(await source("setup-connections.js"), { document, window, URL });
  const settle = () => new Promise(resolve => setImmediate(resolve));
  await settle();
  const list = get("#connection-addresses");
  return {
    get, calls, settle,
    changed: () => changed(),
    rows: () => list.children,
    press: async (key: string) => {
      const button = list.querySelectorAll().find(node => node.dataset.key === key);
      assert.ok(button && !button.disabled, `${key} must be available`);
      list.fire("submit", { submitter: button });
      await settle();
    },
  };
}

test("the connection card shows the address in use, linked hubs and each address with its last result", async () => {
  const page = await mount({ snapshot: snapshot() });
  assert.equal(page.get("#connection-settings").hidden, false);
  assert.equal(page.get("#connection-status").textContent, "In use: hub.example.test");
  assert.match(page.get("#connection-members").textContent, /Studio · Offline/);
  const [primary, spare, member] = page.rows().map(row => row.textContent);
  assert.match(primary!, /hub\.example\.test.*In Use.*Paired.*12 ms/);
  assert.match(spare!, /spare\.example\.test.*Added by you.*Certificate pinned, renewal ready.*Certificate not trusted/);
  assert.match(member!, /member\.example\.test:18662.*Linked through Studio.*Offline/);
  const keys = page.rows().map(row => row.querySelectorAll().filter(node => !node.disabled).map(node => node.dataset.key!.split(" ")[0]));
  assert.deepEqual(keys, [["down"], ["use", "up", "down", "remove", "enabled"], ["up", "enabled"]]);
});

test("the connection card stays hidden without a hub and appears when one connects", async () => {
  const options: { snapshot?: ConnectionSnapshot } = {};
  const page = await mount(options);
  assert.equal(page.get("#connection-settings").hidden, true);
  options.snapshot = snapshot();
  page.changed();
  await page.settle();
  assert.equal(page.get("#connection-settings").hidden, false);
});

test("the connection card sends each edit and explains a refused one", async () => {
  const page = await mount({
    snapshot: snapshot(),
    edit: async edit => edit.action === "use" ? { ok: false, error: "different_hub" } : { ok: true },
  });
  await page.press(`up ${SPARE}`);
  await page.press(`remove ${SPARE}`);
  await page.press(`use ${SPARE}`);
  assert.equal(page.get("#connection-feedback").textContent, "This address belongs to a different Hub.");
  const toggle = page.rows()[2]!.querySelectorAll().find(node => node.dataset.key === `enabled ${MEMBER}`)!;
  toggle.checked = true;
  toggle.fire("change");
  await page.settle();
  assert.deepEqual(page.calls.edits, [
    { action: "up", url: SPARE }, { action: "remove", url: SPARE }, { action: "use", url: SPARE }, { action: "enable", url: MEMBER },
  ]);
  page.get("#connection-test").fire("submit");
  await page.settle();
  assert.equal(page.calls.tests, 1);
  assert.equal(page.get("#connection-feedback").textContent, "1 of 3 addresses are reachable");
});

test("adding an address keeps the text after an error and clears it after success", async () => {
  let result: ConnectionEditResult = { ok: false, error: "pin" };
  const page = await mount({ snapshot: snapshot(), edit: async () => result });
  page.get("#connection-add").fire("submit");
  assert.equal(page.get("#connection-url").focused, 1);
  page.get("#connection-url").value = " new.example.test ";
  page.get("#connection-pin").value = "bad";
  page.get("#connection-add").fire("submit");
  await page.settle();
  assert.equal(page.get("#connection-url").value, " new.example.test ");
  assert.equal(page.get("#connection-pin-wrap").open, true);
  assert.match(page.get("#connection-feedback").textContent, /fingerprint is not valid/);
  result = { ok: true };
  page.get("#connection-add").fire("submit");
  await page.settle();
  assert.equal(page.get("#connection-url").value, "");
  assert.deepEqual(page.calls.edits, [{ action: "add", url: "new.example.test", pin: "bad" }, { action: "add", url: "new.example.test", pin: "bad" }]);
});

test("a connection edit accepts only known actions with an address", () => {
  assert.deepEqual(parseConnectionEdit({ action: "add", url: SPARE, pin: "", other: 1 }), { action: "add", url: SPARE });
  assert.deepEqual(parseConnectionEdit({ action: "use", url: SPARE, pin: "ignored" }), { action: "use", url: SPARE });
  for (const bad of [undefined, null, [], "use", {}, { action: "use" }, { action: "erase", url: SPARE }, { action: "add", url: "x".repeat(4097) }, { action: "add", url: SPARE, pin: "x".repeat(129) }]) {
    assert.equal(parseConnectionEdit(bad), undefined);
  }
});

test("every connection message exists in all three languages with the same placeholders", async () => {
  const [en, zh, ja] = await Promise.all(["en", "zh-Hans", "ja"].map(async name => JSON.parse(await source(`locales/${name}.json`)) as Record<string, string>));
  const keys = Object.keys(en!).filter(key => /^(?:connection|pair)_/.test(key));
  assert.ok(keys.length >= 50);
  const placeholders = (text: string) => (text.match(/\{\w+\}/g) ?? []).sort();
  for (const key of keys) for (const words of [zh!, ja!]) {
    assert.ok(words[key]?.trim(), `${key} is missing`);
    assert.deepEqual(placeholders(words[key]!), placeholders(en![key]!), key);
  }
  const script = await source("setup-connections.js");
  for (const [, key] of script.matchAll(/t\("(connection_\w+)"/g)) assert.ok(en![key!], `${key} is not translated`);
});
