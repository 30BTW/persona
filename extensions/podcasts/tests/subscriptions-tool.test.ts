import { test } from "node:test";
import assert from "node:assert/strict";
import { ExactJSON } from "@persona/extension";
import { parseShow, ReadError, type Show } from "../src/model.ts";
import { encodeList, ListeningStore, MemoryStore, type Storage } from "../src/store.ts";
import { callTool, connector, toolsFor } from "../src/tools.ts";
import { Podcasts } from "../src/service.ts";
import { textsFor } from "../src/i18n.ts";
import { Fixture, sampleShow } from "./fixtures.ts";
const service = (locale = "en", fixture = new Fixture()) => new Podcasts(fixture.fetch, {}, { now: () => fixture.clock, monotonic: () => fixture.clock, limits: { gap: 0 }, locale });
const showA = parseShow(sampleShow);
const showB = parseShow({ ...sampleShow, collectionId: 42, collectionName: "Another Show", artistName: "Other Studio", primaryGenreName: "Comedy", feedUrl: undefined });
const showC = parseShow({ ...sampleShow, collectionId: 43, collectionName: "Design Weekly", artistName: "Example Studio", primaryGenreName: "Design", feedUrl: "https://feeds.example.com/design.xml" });
type ToolSchema = { required?: unknown; properties: Record<string, { minimum?: number; maximum?: number; description?: string }> };
test("subscriptions tool is registered with optional query, genre and bounded limit", () => {
  const en = toolsFor("en"), names = en.map(tool => tool.name);
  assert.deepEqual(names, ["podcasts_search", "podcasts_episodes", "podcasts_subscriptions"]);
  const schema = en[2].input_schema as unknown as ToolSchema;
  assert.equal(schema.required, undefined);
  assert.deepEqual(Object.keys(schema.properties), ["query", "genre", "limit"]);
  assert.equal(schema.properties.limit.minimum, 1);
  assert.equal(schema.properties.limit.maximum, 50);
  const ja = toolsFor("ja")[2], jaSchema = ja.input_schema as unknown as ToolSchema;
  assert.ok(ja.description.includes("再生リスト"));
  assert.ok(jaSchema.properties.query.description?.includes("120"));
});
test("subscriptions tool lists local saved shows with validated links and no network requests", async () => {
  const fixture = new Fixture(), svc = service("en", fixture), store = new MemoryStore();
  await store.save(showA); await store.save(showB); await store.save(showC);
  const text = await callTool(svc, "podcasts_subscriptions", {}, undefined, undefined, store);
  assert.match(text, /^Listening list · 3 shows/);
  assert.ok(text.includes("1. Design Weekly"));
  assert.ok(text.includes("2. Another Show"));
  assert.ok(text.includes("3. Example Engineering"));
  assert.ok(text.includes("Example Engineering\n   Example Studio · Technology\n   https://podcasts.apple.com/us/podcast/id1860072717\n   Podcast ID: 1860072717\n   Publisher RSS: https://feeds.example.com/show.xml"));
  assert.ok(text.includes("Another Show\n   Other Studio · Comedy\n   https://podcasts.apple.com/us/podcast/id42\n   Podcast ID: 42"));
  assert.ok(text.includes("Design Weekly\n   Example Studio · Design\n   https://podcasts.apple.com/us/podcast/id43\n   Podcast ID: 43\n   Publisher RSS: https://feeds.example.com/design.xml"));
  assert.equal(fixture.requests.length, 0);
  assert.equal(fixture.hits.size, 0);
  assert.equal(svc.cacheStats().entries, 0);
  assert.equal(svc.status().state, "ok");
  const unsafe = new MemoryStore();
  await unsafe.save({ ...showA, id: 99, title: "Unsafe Feed", feedURL: "http://insecure.example/feed.xml", url: "http://bad.example/show" } as Show);
  const safeText = await callTool(svc, "podcasts_subscriptions", {}, undefined, undefined, unsafe);
  assert.ok(safeText.includes("Unsafe Feed"));
  assert.ok(safeText.includes("https://podcasts.apple.com/us/podcast/id99"));
  assert.ok(!safeText.includes("insecure.example"));
  assert.ok(!safeText.includes("Publisher RSS"));
});
test("subscriptions tool gives localized empty-list and no-match answers", async () => {
  for (const locale of ["en", "zh-Hans", "ja"]) {
    const fixture = new Fixture(), svc = service(locale, fixture), store = new MemoryStore(), t = textsFor(locale);
    assert.equal(await callTool(svc, "podcasts_subscriptions", {}, undefined, undefined, store), t.subEmpty);
    await store.save(showA);
    assert.equal(await callTool(svc, "podcasts_subscriptions", { query: "nothing" }, undefined, undefined, store), t.subNoMatches);
    assert.equal(fixture.requests.length, 0);
  }
  const zh = service("zh-Hans"), store = new MemoryStore();
  assert.match(await callTool(zh, "podcasts_subscriptions", {}, undefined, undefined, store), /收听清单/);
  await store.save(showA);
  assert.equal(await callTool(zh, "podcasts_subscriptions", { query: "missing" }, undefined, undefined, store), textsFor("zh-Hans").subNoMatches);
});
test("subscriptions tool filters by query and genre case-insensitively with cleaned bounded text", async () => {
  const store = new MemoryStore();
  await store.save(showA); await store.save(showB); await store.save(showC);
  const svc = service("en");
  let text = await callTool(svc, "podcasts_subscriptions", { query: "engineering" }, undefined, undefined, store);
  assert.ok(text.startsWith("Listening list · 1 of 3 shows match"));
  assert.ok(text.includes("Example Engineering") && !text.includes("Another Show"));
  text = await callTool(svc, "podcasts_subscriptions", { query: "EXAMPLE studio" }, undefined, undefined, store);
  assert.ok(text.includes("Example Engineering") && text.includes("Design Weekly") && !text.includes("Another Show"));
  text = await callTool(svc, "podcasts_subscriptions", { query: "comedy" }, undefined, undefined, store);
  assert.ok(text.includes("Another Show") && !text.includes("Example Engineering"));
  text = await callTool(svc, "podcasts_subscriptions", { genre: "Design" }, undefined, undefined, store);
  assert.ok(text.includes("Design Weekly") && !text.includes("Example Engineering"));
  text = await callTool(svc, "podcasts_subscriptions", { genre: "Example Studio" }, undefined, undefined, store);
  assert.equal(text, textsFor("en").subNoMatches);
  text = await callTool(svc, "podcasts_subscriptions", { query: "example", genre: "technology" }, undefined, undefined, store);
  assert.ok(text.includes("Example Engineering") && !text.includes("Design Weekly"));
  text = await callTool(svc, "podcasts_subscriptions", { query: "\u0000\u202eengineering\u200f\ufeff" }, undefined, undefined, store);
  assert.ok(text.includes("Example Engineering"));
  text = await callTool(svc, "podcasts_subscriptions", { genre: "De\u202esig\u0000n" }, undefined, undefined, store);
  assert.ok(text.includes("Design Weekly"));
  text = await callTool(svc, "podcasts_subscriptions", { limit: 2 }, undefined, undefined, store);
  assert.ok(text.includes("1. Design Weekly") && text.includes("2. Another Show") && !text.includes("3. Example Engineering"));
  assert.ok(text.includes("Showing the first 2 of 3 matching shows."));
  const longStore = new MemoryStore();
  const title = "😀".repeat(120);
  await longStore.save({ ...showA, id: 77, title, publisher: "", genre: "", feedURL: undefined, url: "https://podcasts.apple.com/us/podcast/id77" });
  text = await callTool(svc, "podcasts_subscriptions", { query: title + "Z" }, undefined, undefined, longStore);
  assert.ok(text.includes(title));
  const many = new MemoryStore();
  for (let i = 0; i < 50; i++) await many.save({ ...showA, id: 1000 + i, title: `Show ${i}`, url: `https://podcasts.apple.com/us/podcast/id${1000 + i}` });
  const all = await callTool(svc, "podcasts_subscriptions", {}, undefined, undefined, many);
  assert.ok(all.startsWith("Listening list · 50 shows"));
  assert.ok(all.includes("50. Show 0"));
  const capped = await callTool(svc, "podcasts_subscriptions", { limit: 49 }, undefined, undefined, many);
  assert.ok(capped.includes("Showing the first 49 of 50 matching shows."));
});
test("subscriptions tool validates ExactJSON and legacy argument shapes strictly", async () => {
  const fixture = new Fixture(), svc = service("en", fixture), store = new MemoryStore();
  await store.save(showA);
  const ok = (raw: string) => callTool(svc, "podcasts_subscriptions", {}, undefined, ExactJSON.parse(raw), store);
  assert.ok((await ok("null")).includes("Example Engineering"));
  assert.ok((await ok("{}")).includes("Example Engineering"));
  assert.ok((await ok('{"query":"engineering","genre":"tech","limit":1}')).includes("Example Engineering"));
  assert.ok((await ok('{"query":null,"genre":null,"limit":null}')).includes("Example Engineering"));
  assert.ok((await ok('{"query":"engineering","extra":123}')).includes("Example Engineering"));
  for (const raw of [
    "[]", "1", '"x"', "true", "false",
    '{"query":5}', '{"query":true}', '{"query":[]}', '{"query":{}}',
    '{"genre":5}', '{"genre":false}', '{"genre":{}}',
    '{"limit":0}', '{"limit":-1}', '{"limit":51}', '{"limit":1.5}', '{"limit":1e2}', '{"limit":"5"}', '{"limit":true}',
    '{"limit":9223372036854775808}', '{"limit":-9223372036854775809}', '{"limit":999999999999999999999999999999999}',
    '{"query":"ok","limit":51}',
  ]) {
    await assert.rejects(ok(raw), (error: unknown) => error instanceof ReadError && error.code === "invalid", raw);
  }
  for (const raw of [[], 1, "x", true, { query: 2 }, { genre: 2 }, { limit: 0 }, { limit: 51 }, { limit: 1.5 }, { limit: "5" }, { limit: Number.MAX_SAFE_INTEGER + 1 }]) {
    await assert.rejects(callTool(svc, "podcasts_subscriptions", raw, undefined, undefined, store), (error: unknown) => error instanceof ReadError && error.code === "invalid", JSON.stringify(raw));
  }
  assert.match(await callTool(svc, "podcasts_search", { query: "synthetic" }), /Example Engineering/);
  assert.match(await callTool(svc, "podcasts_episodes", { show: 1860072717 }), /useful conversation/);
  assert.match(await callTool(svc, "podcasts_search", { query: "synthetic", extra: 1 }), /Example Engineering/);
  await assert.rejects(callTool(svc, "podcasts_unknown"), /unknown method/);
});
test("connector serves subscriptions text and maps invalid arguments to invalid", async () => {
  const fixture = new Fixture(), svc = service("en", fixture), store = new MemoryStore();
  await store.save(showA);
  const handler = connector(() => svc, () => store);
  const listed = await handler("tools.list", {}) as { tools: { name: string }[] };
  assert.ok(listed.tools.some(tool => tool.name === "podcasts_subscriptions"));
  const result = await handler("tools.call", { name: "podcasts_subscriptions", args: { query: "engineering" } }) as { text: string };
  assert.ok(result.text.includes("Example Engineering"));
  await assert.rejects(async () => await handler("tools.call", { name: "podcasts_subscriptions", args: { limit: 0 } }), (error: unknown) => (error as { code?: string }).code === "invalid");
  await assert.rejects(async () => await handler("tools.call", { name: "podcasts_subscriptions", args: { genre: 7 } }), (error: unknown) => (error as { code?: string }).code === "invalid");
  assert.equal(fixture.requests.length, 0);
  const withoutStore = connector(() => svc);
  await assert.rejects(async () => await withoutStore("tools.call", { name: "podcasts_subscriptions", args: {} }), (error: unknown) => (error as Error).message === textsFor("en").storage);
});
test("subscriptions tool propagates storage errors without inventing data", async () => {
  const svc = service("en"), failing: Storage = { load: async () => { throw new ReadError("storage"); }, has: () => false, save: async () => {}, remove: async () => {} };
  await assert.rejects(callTool(svc, "podcasts_subscriptions", {}, undefined, undefined, failing), (error: unknown) => error instanceof ReadError && error.code === "storage");
});
class ReadHub {
  reads = 0;
  constructor(private readonly data: string) {}
  async call<T>(method: string): Promise<T> {
    if (method !== "storage.get") throw new Error("unexpected method " + method);
    this.reads++;
    await new Promise(resolve => setTimeout(resolve, 5));
    return { revision: "r1", data: this.data } as T;
  }
}
test("subscriptions reads are safe under concurrent calls and coalesced local loads", async () => {
  const fixture = new Fixture(), svc = service("en", fixture), store = new MemoryStore();
  for (let i = 0; i < 10; i++) await store.save({ ...showA, id: 1000 + i, title: `Show ${i}`, url: `https://podcasts.apple.com/us/podcast/id${1000 + i}` });
  const queries = Array.from({ length: 24 }, (_, i) => i % 2 ? { query: `Show ${i % 10}`, limit: 1 } : { limit: 5 });
  const results = await Promise.all(queries.map(args => callTool(svc, "podcasts_subscriptions", args, undefined, undefined, store)));
  assert.equal(results.length, 24);
  for (let i = 0; i < results.length; i++) {
    if (i % 2) assert.ok(results[i].includes(`Show ${i % 10}`));
    else assert.ok(results[i].startsWith("Listening list · 10 shows"));
  }
  assert.equal(fixture.requests.length, 0);
  const hub = new ReadHub(encodeList({ schema_version: 1, shows: [showA] }));
  const listening = new ListeningStore(hub as unknown as ConstructorParameters<typeof ListeningStore>[0]);
  const outputs = await Promise.all(Array.from({ length: 8 }, () => callTool(svc, "podcasts_subscriptions", {}, undefined, undefined, listening)));
  assert.equal(hub.reads, 1);
  for (const output of outputs) assert.ok(output.includes("Example Engineering"));
});

test("subscriptions tool filters malformed stored IDs before counting and keeps numbering continuous", async () => {
  const fixture = new Fixture(), svc = service("en", fixture), store = new MemoryStore();
  const valid1 = { ...showA, id: 11, title: "Valid One", url: "https://podcasts.apple.com/us/podcast/id11", feedURL: undefined };
  const valid2 = { ...showA, id: 12, title: "Valid Two", url: "https://podcasts.apple.com/us/podcast/id12", feedURL: undefined };
  const valid3 = { ...showA, id: 13, title: "Valid Three", url: "https://podcasts.apple.com/us/podcast/id13", feedURL: undefined };
  const invalid = [
    { ...showA, id: 0, title: "Zero ID" },
    { ...showA, id: -4, title: "Negative ID" },
    { ...showA, id: 2_000_000_000_001, title: "Too Big ID" },
    { ...showA, id: 1.5, title: "Fractional ID" },
    { ...showA, id: "bad" as unknown as number, title: "Valid Invalid" },
  ];
  for (const item of [valid1, ...invalid, valid2, valid3]) await store.save(item);
  const all = await callTool(svc, "podcasts_subscriptions", {}, undefined, undefined, store);
  assert.ok(all.startsWith("Listening list · 3 shows"));
  assert.ok(all.includes("1. Valid Three"));
  assert.ok(all.includes("2. Valid Two"));
  assert.ok(all.includes("3. Valid One"));
  assert.ok(!all.includes("4."));
  assert.ok(!all.includes("Zero ID") && !all.includes("Negative ID") && !all.includes("Too Big ID") && !all.includes("Fractional ID") && !all.includes("Valid Invalid"));
  const limited = await callTool(svc, "podcasts_subscriptions", { limit: 2 }, undefined, undefined, store);
  assert.ok(limited.startsWith("Listening list · 3 shows"));
  assert.ok(limited.includes("1. Valid Three"));
  assert.ok(limited.includes("2. Valid Two"));
  assert.ok(!limited.includes("3. Valid One"));
  assert.ok(limited.includes("Showing the first 2 of 3 matching shows."));
  const filtered = await callTool(svc, "podcasts_subscriptions", { query: "valid" }, undefined, undefined, store);
  assert.ok(filtered.startsWith("Listening list · 3 of 3 shows match"));
  assert.ok(!filtered.includes("Valid Invalid"));
  const onlyBad = new MemoryStore();
  await onlyBad.save({ ...showA, id: 0, title: "Zero Only" });
  const emptyText = await callTool(svc, "podcasts_subscriptions", {}, undefined, undefined, onlyBad);
  assert.equal(emptyText, textsFor("en").subEmpty);
  assert.equal(fixture.requests.length, 0);
});
