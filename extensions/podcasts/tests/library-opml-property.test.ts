import { test } from "node:test";
import assert from "node:assert/strict";
import { Renderer } from "@persona/extension/ui";
import { buildOPML, cleanFilter, httpsURL, matchesShow, type Show } from "../src/model.ts";
import { encodeState, page, readState, transition, type PageState } from "../src/page.tsx";
import { MemoryStore } from "../src/store.ts";
import { Podcasts } from "../src/service.ts";
function rng(seed: number) {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}
const pool = ["a", "B", "7", " ", "&", "<", ">", "\"", "'", "\u0000", "\u0001", "\u000b", "\u001f", "\u007f", "\u0085", "\u009f", "\u202e", "\u2066", "\u200f", "\ufeff", "\ud800", "\ufffe", "长", "😀", "·", "é", "\n", "\t"];
function pick(rand: () => number, list: readonly string[]): string { return list[Math.floor(rand() * list.length) % list.length]; }
function int(rand: () => number, most: number): number { return Math.floor(rand() * most); }
function randomText(rand: () => number, most: number): string {
  let out = "";
  const n = 1 + int(rand, most);
  for (let i = 0; i < n; i++) out += pick(rand, pool);
  return out;
}
function ascii(rand: () => number, most: number): string {
  const chars = "abcdefghijklmnopqrstuvwxyz0123456789";
  let out = "";
  const n = 1 + int(rand, most);
  for (let i = 0; i < n; i++) out += chars[int(rand, chars.length)];
  return out;
}
function randomShow(rand: () => number, id: number): Show {
  const feedKind = int(rand, 6);
  const feedURL = feedKind === 0 ? undefined
    : feedKind === 1 ? "http://insecure.example/feed.xml"
    : feedKind === 2 ? "https://user:pass@feeds.example.com/x.xml"
    : feedKind === 3 ? `https://feeds.example.com/show-${id}.xml?a=1&b=${id}`
    : feedKind === 4 ? `https://feeds.example.com/${ascii(rand, 10)}?x=${ascii(rand, 8)}`
    : `https://feeds.example.com/feed/${ascii(rand, 8)}.xml`;
  const urlKind = int(rand, 6);
  const url = urlKind === 0 ? `http://podcasts.apple.com/us/podcast/id${id}`
    : urlKind === 1 ? "javascript:alert(1)"
    : urlKind === 2 ? `https://podcasts.apple.com/us/podcast/id${id}`
    : urlKind === 3 ? `https://podcasts.apple.com/us/podcast/id${id}?i=${id}`
    : urlKind === 4 ? `https://example.com/show/${id}`
    : `https://podcasts.apple.com/us/podcast/id${id}?uo=4`;
  const title = randomText(rand, 90) || `Show ${id}`;
  return { id, title, publisher: randomText(rand, 40), genre: randomText(rand, 20), url, feedURL };
}
function seededShows(seed: number): { shows: Show[]; title: string } {
  const rand = rng(seed);
  const shows: Show[] = [
    { id: 1, title: `Tricky & <"tag"> 'x'\u0000\u202e ${randomText(rand, 20)}`, publisher: randomText(rand, 20), genre: "Technology", url: "https://podcasts.apple.com/us/podcast/id1?a=1&b=2", feedURL: "https://feeds.example.com/1.xml?a=1&b=2" },
    { id: 2, title: "Alpha Show", publisher: "Alpha Studio", genre: "Design", url: "https://podcasts.apple.com/us/podcast/id2", feedURL: undefined },
    { id: 3, title: "Beta Show", publisher: "Beta", genre: "Comedy", url: "http://insecure.example/show", feedURL: "http://insecure.example/feed.xml" },
  ];
  const count = 24 + int(rand, 16);
  for (let i = 0; i < count; i++) shows.push(randomShow(rand, 100 + i));
  for (let i = 0; i < 6; i++) {
    shows.push({
      id: 900 + i, title: `Long ${i} ` + "长".repeat(80) + ` & <"x">`, publisher: "Long Studio", genre: "Technology",
      url: `https://podcasts.apple.com/us/podcast/id${900 + i}`, feedURL: `https://feeds.example.com/long-${i}.xml?a=1&b=${i}`,
    });
  }
  return { shows, title: `List & <${randomText(rand, 12)}>` };
}
const badXml = /[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f-\u009f\u202a-\u202e\u2066-\u2069\ud800-\udfff\ufffe\uffff]/u;
const badFilter = /[\u0000-\u001f\u007f-\u009f\u202a-\u202e\u2066-\u2069\ufeff\ud800-\udfff]/u;
const bareEntity = /&(?!amp;|lt;|gt;|quot;|apos;)/;
const rawControls = /[\u0000-\u001f\u007f-\u009f\u202a-\u202e\u2066-\u2069\ufeff]/;
function unescapeXml(value: string): string {
  return value.replace(/&(amp|lt|gt|quot|apos);/g, (_, name) => ({ amp: "&", lt: "<", gt: ">", quot: "\"", apos: "'" } as Record<string, string>)[name]);
}
test("deterministic seeded property checks cover OPML, filters, and low-version rendering", () => {
  const svc = new Podcasts(async () => new Response(), {}, { locale: "en", limits: { gap: 0 } });
  const store = new MemoryStore();
  const stats = {
    seeds: 0, outlines: 0, validOutlines: 0, skippedOutlines: 0, truncatedDocs: 0, escapedDocs: 0, strippedDocs: 0,
    filters: 0, filterHits: 0, filterMisses: 0, renders: 0, rows: 0, codeViews: 0, textCodeViews: 0,
    emptyViews: 0, noMatchViews: 0, maxRunes: 0, maxBytes: 0,
  };
  const versionsSeen = new Set<number>();
  const digests: string[] = [];
  for (let seed = 1; seed <= 24; seed++) {
    const { shows, title } = seededShows(seed), rand = rng(seed + 1000);
    const result = buildOPML(shows, title);
    stats.seeds++;
    stats.outlines += result.total;
    stats.validOutlines += result.included;
    stats.skippedOutlines += result.skipped;
    if (result.truncated) stats.truncatedDocs++;
    const runes = Array.from(result.xml).length, bytes = new TextEncoder().encode(result.xml).byteLength;
    stats.maxRunes = Math.max(stats.maxRunes, runes);
    stats.maxBytes = Math.max(stats.maxBytes, bytes);
    assert.ok(runes <= 2000 && bytes <= 2000, `seed ${seed}: ${runes}/${bytes}`);
    assert.ok(result.xml.startsWith('<?xml version="1.0" encoding="UTF-8"?><opml version="2.0"><head><title>'));
    assert.ok(result.xml.endsWith("</body></opml>"));
    assert.equal(badXml.test(result.xml), false, `seed ${seed}: illegal XML character`);
    assert.equal(bareEntity.test(result.xml), false, `seed ${seed}: bare ampersand`);
    const expectedSkipped = shows.filter(show => !httpsURL(show.feedURL) || !httpsURL(show.url)).length;
    assert.equal(result.skipped, expectedSkipped, `seed ${seed}: skipped`);
    assert.ok(result.included + result.skipped <= result.total);
    if (result.truncated) assert.ok(result.included + result.skipped < result.total);
    else assert.equal(result.included + result.skipped, result.total);
    const outlines = [...result.xml.matchAll(/<outline type="rss" text="([^"]*)" title="([^"]*)" xmlUrl="([^"]*)" htmlUrl="([^"]*)"\/>/g)];
    assert.equal(outlines.length, result.included, `seed ${seed}: outline count`);
    assert.equal(result.xml.split("<outline ").length - 1, result.included);
    for (const match of outlines) {
      const text = unescapeXml(match[1]), xmlUrl = unescapeXml(match[3]), htmlUrl = unescapeXml(match[4]);
      assert.equal(match[1], match[2]);
      assert.ok(httpsURL(xmlUrl) && httpsURL(htmlUrl), `seed ${seed}: exported URL`);
      assert.ok(xmlUrl.startsWith("https://") && htmlUrl.startsWith("https://"));
      assert.equal(badXml.test(text), false);
      if (/[&<>"']/.test(text)) stats.escapedDocs++;
    }
    if (shows.some(show => rawControls.test(show.title) || rawControls.test(show.publisher) || rawControls.test(show.genre)) && !badXml.test(result.xml)) stats.strippedDocs++;
    const filterSamples = [cleanFilter(randomText(rand, 40)), "alpha", "zzzqqqzz", cleanFilter("  Alpha\u0000 Studio  "), "", cleanFilter("长".repeat(200))];
    for (const filter of filterSamples) {
      stats.filters++;
      assert.ok(Array.from(filter).length <= 120);
      assert.equal(badFilter.test(filter), false, `seed ${seed}: filter control`);
      assert.equal(cleanFilter(filter), filter, `seed ${seed}: filter idempotent`);
      assert.equal(filter.startsWith(" ") || filter.endsWith(" ") || filter.includes("  "), false);
      const genre = rand() < 0.3 ? cleanFilter(randomText(rand, 10)) : "";
      for (const show of shows) {
        const expected = (!genre || show.genre.toLowerCase().includes(genre.toLowerCase())) && (!filter || [show.title, show.publisher, show.genre].some(field => field.toLowerCase().includes(filter.toLowerCase())));
        assert.equal(matchesShow(show, filter, genre), expected, `seed ${seed}: match`);
        if (filter && matchesShow(show, filter)) stats.filterHits++; else if (filter) stats.filterMisses++;
      }
    }
    assert.equal(matchesShow(shows[1], "alpha"), true);
    assert.equal(matchesShow(shows[0], "zzzqqqzz"), false);
    const viewFilter = seed % 3 === 0 ? "alpha" : seed % 3 === 1 ? "zzzqqqzz" : "";
    const state: PageState = { v: "library", q: "", k: 0, ...(viewFilter ? { f: viewFilter } : {}), ...(seed % 2 === 0 ? { o: true } : {}) };
    for (const uiVersion of [1, 2, 3, 4, 5]) {
      versionsSeen.add(uiVersion);
      stats.renders++;
      const renderer = new Renderer({ authorize: () => false });
      let view: any;
      try { view = renderer.mount(page({ service: svc, store, state, loaded: { kind: "library", shows }, uiVersion })).view; }
      finally { renderer.dispose(); }
      const all = view.sections.flatMap((section: any) => section.items);
      assert.ok(all.length <= 300, `seed ${seed} v${uiVersion}: items ${all.length}`);
      assert.ok(new TextEncoder().encode(JSON.stringify(view)).byteLength <= 512 * 1024, `seed ${seed} v${uiVersion}: frame bytes`);
      assert.ok(new TextEncoder().encode(view.state).byteLength <= 16_384);
      const keys = new Set<string>();
      for (const section of view.sections) {
        assert.ok(section.items.length > 0, `seed ${seed} v${uiVersion}: empty section ${section.key}`);
        assert.equal(keys.has(section.key), false);
        keys.add(section.key);
        for (const item of section.items) {
          assert.ok(typeof item.key === "string" && item.key.length > 0 && Array.from(item.key).length <= 128);
          assert.equal(keys.has(item.key), false, `seed ${seed} v${uiVersion}: duplicate key ${item.key}`);
          keys.add(item.key);
          if (item.type === "text") assert.ok(Array.from(item.text as string).length <= 2000);
          if (item.type === "row") {
            assert.ok(Array.from(item.title).length <= 2000);
            assert.ok(Array.from(item.subtitle ?? "").length <= 2000);
            stats.rows++;
          }
          if (item.type === "empty") {
            assert.ok(uiVersion >= 3);
            stats.emptyViews++;
          }
          if (item.type === "code") {
            assert.ok(uiVersion >= 4);
            assert.ok(Array.from(item.text).length <= 2000 && new TextEncoder().encode(item.text).byteLength <= 2000);
            stats.codeViews++;
          }
          if (item.type === "text" && item.style === "code") {
            assert.ok(uiVersion < 4);
            assert.ok(Array.from(item.text as string).length <= 2000 && new TextEncoder().encode(item.text as string).byteLength <= 2000);
            stats.textCodeViews++;
          }
        }
      }
      const rows = all.filter((item: any) => item.type === "row").length;
      const matched = viewFilter ? shows.filter(show => matchesShow(show, viewFilter)).length : shows.length;
      assert.ok(rows <= matched);
      if (matched > 0) assert.ok(rows > 0, `seed ${seed} v${uiVersion}: expected rows`);
      if (viewFilter) {
        assert.ok(all.some((item: any) => item.key === "library-match-count" && item.type === "text" && item.text === `Matching ${matched} of ${shows.length} shows`));
        assert.ok(all.some((item: any) => item.key === "library-filter-clear"));
        if (matched === 0) {
          stats.noMatchViews++;
          if (uiVersion < 3) assert.ok(all.some((item: any) => item.key === "library-no-matches" && item.type === "text"));
          else assert.ok(all.some((item: any) => item.key === "library-no-matches" && item.type === "empty"));
        }
      }
      if (state.o) {
        const expected = buildOPML(shows, "Podcasts");
        const xmlNode = all.find((item: any) => item.type === "code" || (item.type === "text" && item.style === "code"));
        assert.ok(xmlNode, `seed ${seed} v${uiVersion}: OPML node missing`);
        assert.equal(xmlNode.text, expected.xml);
        if (expected.skipped > 0) assert.ok(all.some((item: any) => item.key === "library-opml-skipped" && item.type === "text"));
        if (expected.truncated) assert.ok(all.some((item: any) => item.key === "library-opml-truncated" && item.type === "text"));
      }
      const emptyRenderer = new Renderer({ authorize: () => false });
      let emptyView: any;
      try { emptyView = emptyRenderer.mount(page({ service: svc, store, state: { v: "library", q: "", k: 0, f: viewFilter, o: true }, loaded: { kind: "library", shows: [] }, uiVersion })).view; }
      finally { emptyRenderer.dispose(); }
      const emptyItems = emptyView.sections.flatMap((section: any) => section.items);
      assert.equal(emptyItems.some((item: any) => item.key === "library-filter"), false);
      assert.equal(emptyItems.some((item: any) => item.key === "library-opml-toggle"), false);
      if (uiVersion < 3) {
        assert.equal(emptyItems.some((item: any) => item.type === "empty"), false);
        assert.ok(emptyItems.some((item: any) => item.key === "library-empty" && item.type === "text"));
      } else {
        assert.ok(emptyItems.some((item: any) => item.key === "library-empty" && item.type === "empty"));
        stats.emptyViews++;
      }
      const roundTrip = readState(encodeState(transition(state, "opml")));
      assert.equal(roundTrip.f, state.f);
      assert.equal(Boolean(roundTrip.o), !Boolean(state.o));
    }
    digests.push(JSON.stringify({ result, state, viewFilter }));
  }
  for (let seed = 1; seed <= 24; seed++) {
    const { shows, title } = seededShows(seed), result = buildOPML(shows, title);
    const viewFilter = seed % 3 === 0 ? "alpha" : seed % 3 === 1 ? "zzzqqqzz" : "";
    const state: PageState = { v: "library", q: "", k: 0, ...(viewFilter ? { f: viewFilter } : {}), ...(seed % 2 === 0 ? { o: true } : {}) };
    assert.equal(JSON.stringify({ result, state, viewFilter }), digests[seed - 1], `seed ${seed}: nondeterministic`);
  }
  assert.ok(stats.seeds >= 16, `seeds ${stats.seeds}`);
  assert.ok(stats.validOutlines >= 50, `validOutlines ${stats.validOutlines}`);
  assert.ok(stats.skippedOutlines >= 10, `skippedOutlines ${stats.skippedOutlines}`);
  assert.ok(stats.truncatedDocs >= 8, `truncatedDocs ${stats.truncatedDocs}`);
  assert.ok(stats.escapedDocs >= 8, `escapedDocs ${stats.escapedDocs}`);
  assert.ok(stats.strippedDocs >= 8, `strippedDocs ${stats.strippedDocs}`);
  assert.ok(stats.filters >= 100, `filters ${stats.filters}`);
  assert.ok(stats.filterHits >= 50, `filterHits ${stats.filterHits}`);
  assert.ok(stats.filterMisses >= 50, `filterMisses ${stats.filterMisses}`);
  assert.ok(stats.renders >= 120, `renders ${stats.renders}`);
  assert.ok(stats.rows >= 500, `rows ${stats.rows}`);
  assert.ok(stats.codeViews >= 20, `codeViews ${stats.codeViews}`);
  assert.ok(stats.textCodeViews >= 30, `textCodeViews ${stats.textCodeViews}`);
  assert.ok(stats.emptyViews >= 20, `emptyViews ${stats.emptyViews}`);
  assert.ok(stats.noMatchViews >= 8, `noMatchViews ${stats.noMatchViews}`);
  assert.deepEqual([...versionsSeen].sort((a, b) => a - b), [1, 2, 3, 4, 5]);
  assert.ok(stats.maxRunes <= 2000 && stats.maxBytes <= 2000);
  assert.ok(stats.maxBytes >= 1500, `maxBytes ${stats.maxBytes}`);
});
