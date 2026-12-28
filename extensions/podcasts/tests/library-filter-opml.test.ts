import { test } from "node:test";
import assert from "node:assert/strict";
import { Renderer } from "@persona/extension/ui";
import { buildOPML, cleanFilter, matchesShow, parseShow, ReadError, xmlAttribute } from "../src/model.ts";
import { encodeState, initialState, page, readState, transition, type PageState } from "../src/page.tsx";
import { MemoryStore } from "../src/store.ts";
import { Podcasts } from "../src/service.ts";
import { sampleShow } from "./fixtures.ts";
function render(node: ReturnType<typeof page>): any {
  const renderer = new Renderer({ authorize: () => false });
  try { return renderer.mount(node).view; }
  finally { renderer.dispose(); }
}
const service = () => new Podcasts(async () => new Response(), {}, { locale: "en", limits: { gap: 0 } });
const showA = parseShow(sampleShow);
const showB = parseShow({ ...sampleShow, collectionId: 42, collectionName: "Another Show", artistName: "Other Studio", primaryGenreName: "Comedy", feedUrl: undefined });
const showC = parseShow({ ...sampleShow, collectionId: 43, collectionName: "Design Weekly", artistName: "Example Studio", primaryGenreName: "Design", feedUrl: "https://feeds.example.com/design.xml" });
const items = (view: any): any[] => view.sections.flatMap((section: any) => section.items);
test("listening-list filter text drops controls and BiDi marks and caps at 120 runes", () => {
  assert.equal(cleanFilter("  Example\u0000\u0007\u001f\u007f\u0085\u202e\u200f\u2066\ufeff  Studio  "), "Example Studio");
  assert.equal(cleanFilter("Systems\n\tPodcast"), "Systems Podcast");
  assert.equal(cleanFilter("bad\ud800text"), "badtext");
  assert.equal(cleanFilter("\u0000\u202e"), "");
  const long = "a".repeat(130) + "Z";
  assert.equal(Array.from(cleanFilter(long)).length, 120);
  assert.equal(cleanFilter(long), "a".repeat(120));
  const emoji = "😀".repeat(121);
  assert.equal(Array.from(cleanFilter(emoji)).length, 120);
  assert.equal(cleanFilter("  keep   one   space  "), "keep one space");
  assert.equal(cleanFilter(cleanFilter("a\u0000b")), cleanFilter("a\u0000b"));
});
test("listening-list filter matches title, publisher or genre case-insensitively", () => {
  assert.equal(matchesShow(showA, ""), true);
  assert.equal(matchesShow(showA, "ENGINEERING"), true);
  assert.equal(matchesShow(showA, "example studio"), true);
  assert.equal(matchesShow(showA, "technology"), true);
  assert.equal(matchesShow(showA, "comedy"), false);
  assert.equal(matchesShow(showA, "", "tech"), true);
  assert.equal(matchesShow(showA, "", "studio"), false);
  assert.equal(matchesShow(showB, "another"), true);
  assert.equal(matchesShow(showC, "example", "design"), true);
  assert.equal(matchesShow(showC, "example", "comedy"), false);
});
test("XML attribute escaping neutralizes markup and strips XML-illegal controls", () => {
  assert.equal(xmlAttribute(`Tom & Jerry <"tag"> 'x'`), "Tom &amp; Jerry &lt;&quot;tag&quot;&gt; &apos;x&apos;");
  assert.equal(xmlAttribute("a\u0000b\u0001c\u000bd\u000ce\u001ff\u007fg\u0085h\u009fi\u202ej\u2066k\ufeffl\ud800m\ufffen\uffffo"), "abcdefghijklmno");
  assert.equal(xmlAttribute("Café 😀 播客"), "Café 😀 播客");
  assert.equal(xmlAttribute("&amp;"), "&amp;amp;");
});
test("OPML 2.0 export escapes attributes and skips shows without valid HTTPS links", () => {
  const tricky = { ...showA, id: 99, title: `Tom & Jerry <"tag"> 'x'\u0000\u202e`, url: "https://podcasts.apple.com/us/podcast/id99?a=1&b=2", feedURL: "https://feeds.example.com/rss?a=1&b=2" };
  const insecure = { ...showA, id: 100, feedURL: "http://insecure.example/feed.xml" };
  const credentials = { ...showA, id: 101, feedURL: "https://user:pass@feeds.example.com/feed.xml" };
  const port = { ...showA, id: 102, feedURL: "https://feeds.example.com:8443/feed.xml" };
  const badHTML = { ...showA, id: 103, url: "http://podcasts.apple.com/us/podcast/id103" };
  const noFeed = { ...showB, id: 104, feedURL: undefined };
  const result = buildOPML([tricky, insecure, credentials, port, badHTML, noFeed, showC], "Podcasts & More");
  assert.equal(result.total, 7);
  assert.equal(result.included, 2);
  assert.equal(result.skipped, 5);
  assert.equal(result.truncated, false);
  assert.ok(result.xml.startsWith('<?xml version="1.0" encoding="UTF-8"?><opml version="2.0"><head><title>Podcasts &amp; More</title></head><body>'));
  assert.ok(result.xml.endsWith("</body></opml>"));
  assert.ok(!result.xml.includes("insecure.example"));
  assert.ok(!result.xml.includes("user:pass"));
  assert.ok(!result.xml.includes(":8443"));
  assert.ok(!result.xml.includes("http://"));
  assert.ok(result.xml.includes('text="Tom &amp; Jerry &lt;&quot;tag&quot;&gt; &apos;x&apos;"'));
  assert.ok(result.xml.includes('xmlUrl="https://feeds.example.com/rss?a=1&amp;b=2"'));
  assert.ok(result.xml.includes('htmlUrl="https://podcasts.apple.com/us/podcast/id99?a=1&amp;b=2"'));
  assert.ok(result.xml.includes('xmlUrl="https://feeds.example.com/design.xml"'));
  assert.ok(!result.xml.includes("\u0000") && !result.xml.includes("\u202e"));
  assert.equal(/&(?!amp;|lt;|gt;|quot;|apos;)/.test(result.xml), false);
  const single = buildOPML([showA]);
  assert.equal(single.total, 1);
  assert.equal(single.included, 1);
  assert.equal(single.skipped, 0);
  assert.equal(single.truncated, false);
  assert.ok(single.xml.includes(`<outline type="rss" text="Example Engineering" title="Example Engineering" xmlUrl="https://feeds.example.com/show.xml" htmlUrl="https://podcasts.apple.com/us/podcast/id1860072717"/>`));
});
test("OPML export closes safely and stays within 2000 characters and bytes when truncated", () => {
  const shows = Array.from({ length: 40 }, (_, i) => ({
    ...showA, id: 500 + i, title: `Show ${i} ` + "长".repeat(40) + ` & <"x">`,
    url: `https://podcasts.apple.com/us/podcast/id${500 + i}`,
    feedURL: `https://feeds.example.com/show-${i}.xml?a=1&b=2`,
  }));
  const result = buildOPML(shows);
  assert.equal(result.total, 40);
  assert.equal(result.skipped, 0);
  assert.equal(result.truncated, true);
  assert.ok(result.included > 0 && result.included < 40);
  assert.ok(Array.from(result.xml).length <= 2000);
  assert.ok(new TextEncoder().encode(result.xml).byteLength <= 2000);
  assert.ok(result.xml.endsWith("</body></opml>"));
  assert.equal(result.xml.split("<outline ").length - 1, result.included);
  assert.equal(result.xml.split("/>").length - 1, result.included);
  const body = result.xml.slice(result.xml.indexOf("<body>") + 6, -"</body></opml>".length);
  assert.ok(body.endsWith("/>"));
  const huge = buildOPML([{ ...showA, id: 900, feedURL: "https://feeds.example.com/" + "a".repeat(2020) }]);
  assert.equal(huge.included, 0);
  assert.equal(huge.truncated, true);
  assert.ok(huge.xml.endsWith("<body></body></opml>"));
  assert.ok(Array.from(huge.xml).length <= 2000);
  const skipped = buildOPML([{ ...showB, id: 901, feedURL: undefined }]);
  assert.equal(skipped.included, 0);
  assert.equal(skipped.skipped, 1);
  assert.equal(skipped.truncated, false);
});
test("listening-list filter and OPML state round-trip and survive show details", () => {
  let state = transition(initialState, "library");
  assert.equal(state.v, "library");
  state = transition(state, "library-search", { filter: "  Example\u202e Studio\u0000 " });
  assert.equal(state.f, "Example Studio");
  assert.equal(state.v, "library");
  assert.equal(readState(encodeState(state)).f, "Example Studio");
  const cleared = transition(state, "library-clear");
  assert.equal(cleared.f, undefined);
  const shown = transition(state, "opml");
  assert.equal(shown.o, true);
  assert.equal(readState(encodeState(shown)).o, true);
  const hidden = transition(shown, "opml");
  assert.equal(hidden.o, undefined);
  const detail: PageState = { v: "show", q: "", k: showA.id, from: "library", b: showA, f: "Example Studio", o: true };
  const back = transition(readState(encodeState(detail)), "back");
  assert.deepEqual(back, { v: "library", q: "", k: 0, f: "Example Studio", o: true });
  const raw = readState(JSON.stringify({ v: "library", q: "", k: 0, f: "\u0000" + "x".repeat(200) + "\u202e", o: true }));
  assert.equal(raw.f, "x".repeat(120));
  assert.equal(raw.o, true);
  const bad = readState(JSON.stringify({ v: "library", q: "", k: 0, f: 7, o: "yes" }));
  assert.equal(bad.f, undefined);
  assert.equal(bad.o, undefined);
  assert.deepEqual(transition(state, "library-search", {}), state);
  assert.deepEqual(transition(state, "library-search", { filter: 7 }), state);
  const huge = { ...showA, title: "t".repeat(20_000), publisher: "p".repeat(20_000), genre: "g".repeat(20_000) };
  const slim = encodeState({ v: "show", q: "", k: huge.id, from: "library", b: huge, f: "keep", o: true });
  assert.ok(new TextEncoder().encode(slim).byteLength <= 16_384);
  assert.deepEqual(readState(slim), { v: "library", q: "", k: 0, f: "keep", o: true });
});
test("library page filters rows, shows match count, and preserves filter in detail navigation state", () => {
  const svc = service(), store = new MemoryStore(), shows = [showA, showB, showC];
  const renderLibrary = (state: PageState, uiVersion = 5) => render(page({ service: svc, store, state, loaded: { kind: "library", shows }, uiVersion }));
  const unfiltered = renderLibrary({ v: "library", q: "", k: 0 });
  const unfilteredItems = items(unfiltered);
  assert.ok(unfilteredItems.some(item => item.key === "library-filter"));
  assert.ok(unfilteredItems.some(item => item.key === "library-filter-submit"));
  assert.ok(unfilteredItems.some(item => item.key === "library-opml-toggle"));
  assert.equal(unfilteredItems.some(item => item.key === "library-match-count"), false);
  assert.equal(unfilteredItems.filter(item => item.type === "row").length, 3);
  assert.equal(unfilteredItems.some(item => item.key === "library-filter-clear"), false);
  const filtered = renderLibrary({ v: "library", q: "", k: 0, f: "example" });
  const filteredItems = items(filtered), rows = filteredItems.filter(item => item.type === "row");
  assert.deepEqual(rows.map(row => row.key), [`library-${showA.id}`, `library-${showC.id}`]);
  const count = filteredItems.find(item => item.key === "library-match-count");
  assert.ok(count && count.type === "text" && count.text === "Matching 2 of 3 shows");
  assert.ok(filteredItems.some(item => item.key === "library-filter-clear"));
  const withOpml = renderLibrary({ v: "library", q: "", k: 0, f: "example", o: true });
  const rowA = items(withOpml).find(item => item.key === `library-${showA.id}`);
  assert.ok(rowA && rowA.type === "row" && rowA.action && rowA.action.push);
  const pushed = readState(rowA.action.push.state);
  assert.equal(pushed.v, "show");
  assert.equal(pushed.k, showA.id);
  assert.equal(pushed.from, "library");
  assert.equal(pushed.f, "example");
  assert.equal(pushed.o, true);
  assert.equal(transition(pushed, "back").f, "example");
  const none = renderLibrary({ v: "library", q: "", k: 0, f: "zzz" });
  const noneItems = items(none);
  assert.equal(noneItems.filter(item => item.type === "row").length, 0);
  assert.ok(noneItems.some(item => item.key === "library-no-matches" && item.type === "empty" && item.title === "No saved shows match. Try another name, publisher or category."));
  assert.ok(noneItems.some(item => item.key === "library-filter-clear"));
});
test("library empty state and OPML text degrade cleanly for UI versions 1 through 4", () => {
  const svc = service(), store = new MemoryStore();
  const renderVersion = (state: PageState, shows: typeof showA[], uiVersion: number) => render(page({ service: svc, store, state, loaded: { kind: "library", shows }, uiVersion }));
  for (const version of [1, 2, 3, 4, 5]) {
    const emptyItems = items(renderVersion({ v: "library", q: "", k: 0 }, [], version));
    if (version < 3) {
      assert.equal(emptyItems.filter(item => item.type === "empty").length, 0);
      assert.ok(emptyItems.some(item => item.key === "library-empty" && item.type === "text"));
      assert.equal(emptyItems.some(item => item.key === "library-filter"), false);
      assert.equal(emptyItems.some(item => item.key === "library-opml-toggle"), false);
    } else {
      assert.equal(emptyItems.filter(item => item.type === "empty").length, 1);
      assert.ok(emptyItems.some(item => item.key === "library-empty" && item.type === "empty"));
    }
    const opmlItems = items(renderVersion({ v: "library", q: "", k: 0, o: true }, [showA, showB], version));
    const codes = opmlItems.filter(item => item.type === "code");
    const codeTexts = opmlItems.filter(item => item.type === "text" && item.style === "code");
    if (version < 4) {
      assert.equal(codes.length, 0);
      assert.equal(codeTexts.length, 1);
      assert.ok(codeTexts[0].text.startsWith('<?xml version="1.0" encoding="UTF-8"?>'));
      assert.ok(codeTexts[0].text.endsWith("</body></opml>"));
    } else {
      assert.equal(codes.length, 1);
      assert.equal(codes[0].language, "xml");
      assert.equal(codeTexts.length, 0);
      assert.ok(codes[0].text.endsWith("</body></opml>"));
    }
    assert.ok(opmlItems.some(item => item.type === "text" && item.text === "Not included: 1 without a public RSS link."));
    const noMatchItems = items(renderVersion({ v: "library", q: "", k: 0, f: "missing" }, [showA], version));
    if (version < 3) assert.ok(noMatchItems.some(item => item.key === "library-no-matches" && item.type === "text"));
    else assert.ok(noMatchItems.some(item => item.key === "library-no-matches" && item.type === "empty"));
  }
});
test("library page respects item, key, text and frame budgets with filters and OPML", () => {
  const svc = service(), store = new MemoryStore();
  const manyShows = Array.from({ length: 320 }, (_, i) => ({
    ...showA, id: i + 1, title: `Podcast ${i} ` + "x".repeat(300) + ` & <"q">`,
    url: `https://podcasts.apple.com/us/podcast/id${i + 1}`,
    feedURL: `https://feeds.example.com/show-${i}.xml`,
  }));
  for (const uiVersion of [1, 4, 5]) {
    for (const state of [{ v: "library", q: "", k: 0 } as PageState, { v: "library", q: "", k: 0, f: "podcast", o: true } as PageState]) {
      const view = render(page({ service: svc, store, state, loaded: { kind: "library", shows: manyShows }, uiVersion }));
      const all = view.sections.flatMap((section: any) => section.items);
      assert.ok(all.length <= 300, `items ${all.length}`);
      assert.ok(new TextEncoder().encode(JSON.stringify(view)).byteLength <= 512 * 1024);
      const keys = new Set<string>();
      for (const section of view.sections) {
        assert.ok(section.items.length > 0);
        assert.equal(keys.has(section.key), false);
        keys.add(section.key);
        for (const item of section.items) {
          assert.ok(typeof item.key === "string" && Array.from(item.key).length <= 128);
          assert.equal(keys.has(item.key), false);
          keys.add(item.key);
          if (item.type === "text") assert.ok(Array.from(item.text as string).length <= 2000);
          if (item.type === "row") {
            assert.ok(Array.from(item.title).length <= 2000);
            assert.ok(Array.from(item.subtitle ?? "").length <= 2000);
          }
          if (item.type === "code") {
            assert.ok(Array.from(item.text).length <= 2000);
            assert.ok(new TextEncoder().encode(item.text).byteLength <= 2000);
          }
        }
      }
    }
  }
  const emptyView = render(page({ service: svc, store, state: { v: "library", q: "", k: 0, f: "podcast", o: true }, loaded: { kind: "library", shows: [] }, uiVersion: 5 }));
  assert.equal(items(emptyView).some(item => item.key === "library-opml-toggle"), false);
  assert.equal(items(emptyView).some(item => item.key === "library-controls"), false);
  assert.equal(items(emptyView).some(item => item.type === "code"), false);
});
test("invalid page state is normalized without throwing", () => {
  const svc = service(), store = new MemoryStore();
  const view = render(page({ service: svc, store, state: { v: "library", q: "", k: 0, f: "\u0000bad", o: true } as PageState, loaded: { kind: "library", shows: [showA] }, uiVersion: 5 }));
  assert.equal(readState(view.state).f, "bad");
  assert.equal(readState(view.state).o, true);
  assert.throws(() => page({ service: svc, store, state: { v: "library", q: "", k: 0 }, loaded: { kind: "empty" }, uiVersion: 5 }), ReadError);
});

test("library state clears residual search query and message and keeps library on encode fallback", () => {
  const searched = transition(initialState, "search", { query: "synthetic" });
  const fromSearch = transition(searched, "library");
  assert.equal(fromSearch.v, "library");
  assert.equal(fromSearch.q, "");
  assert.equal(fromSearch.message, undefined);
  const fromDetail = transition({ ...searched, v: "show", k: showA.id, from: "library", b: showA, message: "saved" }, "library");
  assert.equal(fromDetail.v, "library");
  assert.equal(fromDetail.q, "");
  assert.equal(fromDetail.message, undefined);
  const filtered = transition({ ...searched, message: "saved" }, "library-search", { filter: "example" });
  assert.equal(filtered.v, "library");
  assert.equal(filtered.f, "example");
  assert.equal(filtered.q, "");
  assert.equal(filtered.message, undefined);
  const cleared = transition({ ...searched, f: "example", message: "saved" }, "library-clear");
  assert.equal(cleared.v, "library");
  assert.equal(cleared.f, undefined);
  assert.equal(cleared.q, "");
  assert.equal(cleared.message, undefined);
  const svc = service(), store = new MemoryStore();
  const view = render(page({ service: svc, store, state: { v: "library", q: "", k: 0, f: "example", o: true }, loaded: { kind: "library", shows: [showA] }, uiVersion: 5 }));
  const row = items(view).find(item => item.key === `library-${showA.id}`);
  assert.ok(row && row.type === "row" && row.action && row.action.push);
  const pushed = JSON.parse(row.action.push.state);
  assert.equal(pushed.v, "show");
  assert.equal(pushed.q, "");
  assert.equal(pushed.f, "example");
  assert.equal(pushed.o, true);
  const huge = { ...showA, title: "t".repeat(20_000), publisher: "p".repeat(20_000), genre: "g".repeat(20_000) };
  const slim = encodeState({ v: "show", q: "residual", k: huge.id, from: "library", b: huge, f: "keep", o: true });
  assert.ok(new TextEncoder().encode(slim).byteLength <= 16_384);
  assert.deepEqual(readState(slim), { v: "library", q: "", k: 0, f: "keep", o: true });
  const librarySlim = encodeState({ v: "library", q: "residual", k: 0, f: "keep", o: true, b: huge } as PageState);
  assert.deepEqual(readState(librarySlim), { v: "library", q: "", k: 0, f: "keep", o: true });
});
