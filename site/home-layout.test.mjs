import assert from "node:assert/strict";
import { readdir, readFile } from "node:fs/promises";
import test from "node:test";
import vm from "node:vm";

function stylesheet(html) {
  const styles = [...html.matchAll(/<style\b[^>]*>([\s\S]*?)<\/style>/g)].map((match) => match[1]).join("\n");
  return styles.replace(/\/\*[\s\S]*?\*\//g, "");
}

function selectors(html) {
  return [...stylesheet(html).matchAll(/([^{}]+)\{/g)].flatMap((match) => match[1].split(",").map((selector) => selector.trim()));
}

function atRule(css, prelude) {
  const start = css.indexOf(prelude);
  let depth = 0;
  for (let i = start < 0 ? -1 : css.indexOf("{", start); i >= 0 && i < css.length; i++) {
    if (css[i] === "{") depth++;
    else if (css[i] === "}" && --depth === 0) return css.slice(start, i + 1);
  }
  return "";
}

function atRules(css, pattern) {
  const blocks = [];
  for (const match of css.matchAll(pattern)) {
    const start = match.index;
    let depth = 0;
    for (let i = css.indexOf("{", start); i >= 0 && i < css.length; i++) {
      if (css[i] === "{") depth++;
      else if (css[i] === "}" && --depth === 0) {
        blocks.push({ text: css.slice(start, i + 1), start });
        break;
      }
    }
  }
  return blocks;
}

function declarations(css, selector) {
  return css.split("}").map((rule) => rule.split("{")).filter((parts) => parts.length > 1 && (
    parts.at(-2).trim() === selector || parts.at(-2).split(",").some((s) => s.trim() === selector)))
    .map((parts) => parts.at(-1)).join(";");
}

test("the site ships only the smaller WOFF2 version of Persona Serif", async () => {
  const site = new URL("./", import.meta.url);
  const fontPath = "public/fonts/persona-serif.woff2";
  const font = await readFile(new URL(fontPath, site));
  assert.equal(font.toString("ascii", 0, 4), "wOF2");
  assert.equal(font.readUInt32BE(8), font.length, "declared WOFF2 length");
  assert.ok(font.length < 40_188);
  await assert.rejects(readFile(new URL(fontPath.replace(".woff2", ".woff"), site)), { code: "ENOENT" });
  for (const path of await readdir(site, { recursive: true })) {
    if (/\.(?:html|css|js|mjs|jsonc|md)$/.test(path) || path.endsWith("_headers")) {
      assert.doesNotMatch(await readFile(new URL(path, site), "utf8"), /persona-serif\.woff\b/, path);
    }
  }
});

function checkTypography(css, { counters = [], mono = ["code", "pre", ".cmd"], darkBody = false, darkSurfaces = [] } = {}) {
  const darkBlocks = atRules(css, /@media\s*\(\s*prefers-color-scheme\s*:\s*dark\s*\)/g);
  const baseCss = darkBlocks.reduce((acc, block) => acc.replace(block.text, ""), css);
  const darkCss = darkBlocks.map((block) => block.text).join("\n");

  function entries(source, selector) {
    return declarations(source, selector)
      .split(";")
      .map((d) => {
        const i = d.indexOf(":");
        return i < 0 ? [] : [d.slice(0, i).trim(), d.slice(i + 1).trim()];
      })
      .filter((pair) => pair.length === 2);
  }

  function check(selectors, property, value, source = baseCss) {
    for (const selector of selectors) {
      assert.equal(entries(source, selector).findLast(([key]) => key === property)?.[1], value, selector + " " + property);
    }
  }

  check(["body"], "font-synthesis", "style");
  check(["body"], "line-break", "strict");
  check(["body"], "text-autospace", "normal");
  check(["body"], "font-optical-sizing", "auto");
  check(["body"], "font-kerning", "normal");
  check(["body"], "-webkit-font-smoothing", "auto");

  const bodyEntries = entries(baseCss, "body");
  const bodyFontIdx = bodyEntries.findLastIndex(([key]) => key === "font");
  if (bodyFontIdx >= 0) {
    assert.ok(bodyEntries.findLastIndex(([key]) => key === "font-optical-sizing") > bodyFontIdx,
      "body font-optical-sizing must follow font shorthand");
    assert.ok(bodyEntries.findLastIndex(([key]) => key === "font-kerning") > bodyFontIdx,
      "body font-kerning must follow font shorthand");
  }

  if (darkBody) {
    check(["body"], "-webkit-font-smoothing", "antialiased", darkCss);
    const maskedCss = darkBlocks.reduce(
      (acc, block) => acc.slice(0, block.start) + " ".repeat(block.text.length) + acc.slice(block.start + block.text.length),
      css,
    );
    const baseBodyPos = maskedCss.search(/(?:^|[\n}])\s*body\s*\{/);
    const darkBodyBlock = darkBlocks.find((block) =>
      entries(block.text, "body").some(([key, val]) => key === "-webkit-font-smoothing" && val === "antialiased"));
    assert.ok(baseBodyPos >= 0 && darkBodyBlock && darkBodyBlock.start > baseBodyPos,
      "dark-mode body -webkit-font-smoothing must follow base body rule");
  } else {
    assert.equal(darkBlocks.length, 0, "light-only page should not declare dark media blocks");
  }
  check(darkSurfaces, "-webkit-font-smoothing", "antialiased");

  check(["h1", "h2", "h3"], "text-wrap", "balance");
  check(["p", ".lede", ".sec-lede", ".cta-note"], "text-wrap", "pretty");
  check(["code"], "font-size", "0.875em");
  check(["pre code"], "font-size", "inherit");
  check(mono, "text-autospace", "no-autospace");
  check(mono, "font-feature-settings", '"liga" 0, "calt" 0');
  for (const selector of mono) {
    const monoEntries = entries(baseCss, selector);
    const fontIdx = monoEntries.findLastIndex(([key]) => key === "font");
    if (fontIdx >= 0) {
      assert.ok(monoEntries.findLastIndex(([key]) => key === "font-feature-settings") > fontIdx,
        selector + " font-feature-settings must follow font shorthand");
    }
  }
  for (const [, list, body] of css.matchAll(/([^{}]+)\{([^{}]+)\}/g)) {
    if (list.trim() !== "pre code" && /\bcode\b/.test(list) && body.includes("font-size")) {
      assert.match(body, /font-size:\s*0\.875em\b/, list.trim());
    }
    for (const decl of body.split(";")) {
      const i = decl.indexOf(":");
      if (i < 0) continue;
      const prop = decl.slice(0, i).trim();
      const val = decl.slice(i + 1).trim();
      if (prop === "font-size" || prop === "font") {
        assert.doesNotMatch(val, /\d+\.\d+px\b/, `${list.trim()} ${prop}: ${val}`);
      }
    }
  }
  check(counters, "font-variant-numeric", "tabular-nums");
}

test("legal and error pages share heading, prose and code styles", async () => {
  checkTypography(await readFile(new URL("./public/style.css", import.meta.url), "utf8"), {
    mono: ["code", "pre"],
    darkBody: true,
  });
});

test("no site/public page or stylesheet uses fractional pixel font sizes", async () => {
  const pub = new URL("./public/", import.meta.url);
  for (const path of await readdir(pub, { recursive: true })) {
    if (!/\.(?:html|css)$/.test(path)) continue;
    const source = await readFile(new URL(path, pub), "utf8");
    const css = path.endsWith(".css") ? source : stylesheet(source);
    assert.doesNotMatch(css, /(?:font-size|\bfont)\s*:[^;{}]*\d+\.\d+px\b/, path);
    if (path.endsWith(".html")) {
      for (const [, inlineStyle] of source.matchAll(/\bstyle="([^"]*)"/g)) {
        assert.doesNotMatch(inlineStyle, /(?:font-size|\bfont)\s*:[^;]*\d+\.\d+px\b/, path);
      }
    }
  }
});

const pages = {
  "index.html": {
    counters: [".top nav a.ver", ".status", "#badge", ".timeline time", ".steps li::before", ".dl-btn small"],
    darkBody: false,
    darkSurfaces: [".mc", ".node.hubnode", ".cmd", ".market code"],
  },
  "releases/index.html": {
    counters: [".tk-ver", ".tk-stats dd", ".rel-ver", ".rel-meta", ".dl .r", ".file small"],
    darkBody: true,
    darkSurfaces: [],
  },
  "extensions/index.html": {
    counters: [".stats b", ".chip small", ".result", ".rank", ".dl", ".facts b"],
    darkBody: true,
    darkSurfaces: [".how"],
  },
};

for (const [path, config] of Object.entries(pages)) {
  for (const page of [path, "en/" + path]) {
    test(`${page}: font preload, fallback metrics and typography`, async () => {
      const html = await readFile(new URL(`./public/${page}`, import.meta.url), "utf8");
      const css = stylesheet(html);
      const preload = /<link rel="preload" href="\/fonts\/persona-serif\.woff2" as="font" type="font\/woff2" crossorigin>/;
      if (page.startsWith("en/")) assert.doesNotMatch(html, preload);
      else assert.match(html, preload);
      const faces = [...css.matchAll(/@font-face\s*\{([^}]+)\}/g)].map((match) => match[1]);
      const serif = faces.find((face) => face.includes('font-family:"Persona Serif"'));
      assert.match(serif, /src:url\(\/fonts\/persona-serif\.woff2\) format\("woff2"\)/);
      // The adjusted ascent and descent should reproduce the web font's hhea metrics.
      for (const [variable, family, ascent, descent] of [
        ["serif", "Persona Serif", 1151, 286],
        ["mono", "JetBrains Mono", 1020, 300],
        ["mark", "Unbounded", 995, 245],
      ]) {
        const fallback = family + " Fallback";
        assert.ok(css.includes(`--${variable}:"${family}","${fallback}",`));
        const face = faces.find((rule) => rule.includes(`font-family:"${fallback}"`));
        assert.match(face, /src:local\("[^"]+"\)/);
        const percent = (key) => Number(face.match(new RegExp(key + ":([0-9.]+)%"))?.[1]) / 100;
        const scale = percent("size-adjust");
        assert.equal(Math.round(scale * 1000), variable === "mark" ? 1346 : 1000);
        assert.equal(Math.round(1000 * scale * percent("ascent-override")), ascent);
        assert.equal(Math.round(1000 * scale * percent("descent-override")), descent);
        assert.equal(percent("line-gap-override"), 0);
      }
      if (path === "index.html") assert.match(html, /<h1><span class="clause">.*<br><span class="clause">/);
      checkTypography(css, config);
    });
  }
}

for (const page of ["index.html", "en/index.html"]) {
  test(`${page}: demo message styles cannot match a platform download tile`, async () => {
    const html = await readFile(new URL(`./public/${page}`, import.meta.url), "utf8");
    assert.ok(html.includes('add(TASK, \'mine\')'), "the demo still uses the shared class name checked here");
    assert.ok(html.includes('tile.classList.add("mine")'), "the detected platform tile still uses the shared class name checked here");
    assert.ok(!selectors(html).includes(".mine"),
      "a bare .mine rule meant for the demo bubble also applies max-width and align-self to .dl-tile.mine");
  });

  test(`${page}: two buttons at the end of a getting-started card do not touch`, async () => {
    const html = await readFile(new URL(`./public/${page}`, import.meta.url), "utf8");
    const start = html.match(/<section\b[^>]*\bid="start"[\s\S]*?<\/section>/)?.[0] ?? "";
    assert.ok((start.match(/<a class="btn\b/g) ?? []).length >= 2, "the getting-started cards still end in the .btn links checked here");
    const outsideRows = start.replace(/<div class="path-actions">[\s\S]*?<\/div>/g, "");
    assert.doesNotMatch(outsideRows, /<\/a>\s*<a class="btn\b/,
      ".path is a column without a gap, so two buttons placed straight under it touch; put them in a .path-actions row");
    const row = stylesheet(html).match(/\.path-actions\{([^}]*)\}/)?.[1] ?? "";
    assert.match(row, /(?:^|;)gap:[1-9]/, "the .path-actions row keeps its buttons apart");
  });

  test(`${page}: the FAQ heading follows its list only while they sit side by side`, async () => {
    const html = await readFile(new URL(`./public/${page}`, import.meta.url), "utf8");
    const faq = html.match(/<section\b[^>]*\bid="faq"[\s\S]*?<\/section>/)?.[0] ?? "";
    assert.match(faq, /<div class="faq-head">\s*<h2\b/, "the FAQ's heading column still has the class checked here");
    const css = stylesheet(html);
    const oneColumn = atRule(css, "@media (max-width:860px)");
    assert.match(declarations(oneColumn, ".two"), /grid-template-columns:minmax\(0,1fr\)/, "860px is still where .two becomes one column");
    assert.match(declarations(css.replace(oneColumn, ""), ".faq-head"), /(?:^|;)position:sticky(?:;|$)/,
      "beside a list that grows as answers open, the heading stays in view");
    assert.match(declarations(oneColumn, ".faq-head"), /(?:^|;)position:static(?:;|$)/,
      "in one column a sticky heading sits on top of the questions scrolling under it");
  });

  test(`${page}: an FAQ answer slides open, and snaps for readers who asked for less motion`, async () => {
    const html = await readFile(new URL(`./public/${page}`, import.meta.url), "utf8");
    const css = stylesheet(html);
    const lessMotion = atRule(css, "@media (prefers-reduced-motion:reduce)");
    assert.match(declarations(lessMotion, "*,*::before,*::after"), /transition:none/, "the reduced-motion rule is still the universal one checked here");
    const always = css.replace(lessMotion, "");
    assert.match(declarations(always, ".faq details::details-content"), /(?:^|;)transition:[^;]*\bblock-size\b/,
      "an answer's height is animated, so the cards under it slide instead of jumping its whole height in one frame");
    assert.match(declarations(always, ".faq details"), /(?:^|;)interpolate-size:allow-keywords(?:;|$)/,
      "a height can only be animated to auto with interpolate-size");
    assert.match(declarations(lessMotion, ".faq details::details-content"), /(?:^|;)transition:none(?:;|$)/,
      "* does not match ::details-content, so the answers keep sliding under reduced motion without a rule of their own");
  });
}

function runExtensionsPageScript(html, initialHash) {
  const scripts = [...html.matchAll(/<script>([\s\S]*?)<\/script>/g)].map((m) => m[1]);
  const mainScript = scripts.at(-1);
  assert.ok(mainScript && mainScript.includes("openFromHash"), "expected inline catalog script");

  const elements = new Map();
  const windowListeners = new Map();
  const makeEl = (tag = "div", id = "") => ({
    tagName: tag.toUpperCase(),
    id,
    className: "",
    value: "",
    hidden: id === "error" || id === "empty" || id.startsWith("st-"),
    open: false,
    scrollTop: 0,
    innerHTML: "",
    title: "",
    dataset: {},
    style: { setProperty() {} },
    classList: { toggle() {}, add() {}, remove() {} },
    children: [],
    _first: { textContent: "" },
    _text: "",
    get firstElementChild() { return this.children[0] || this._first; },
    get textContent() { return this._text; },
    set textContent(v) {
      this._text = String(v);
      if (v === "") this.children = [];
    },
    append(...items) {
      for (const it of items) {
        if (typeof it === "string") this._text += it;
        else if (it?.isFragment) this.children.push(...it.children);
        else if (it) this.children.push(it);
      }
    },
    setAttribute() {},
    addEventListener() {},
    showModal() { this.open = true; },
    close() { this.open = false; },
  });

  const location = { pathname: "/extensions/", search: "", hash: initialHash };
  const document = {
    activeElement: { tagName: "BODY", focus() {} },
    getElementById(id) {
      if (!elements.has(id)) elements.set(id, makeEl("div", id));
      return elements.get(id);
    },
    createElement(tag) { return makeEl(tag); },
    createDocumentFragment() {
      return { isFragment: true, children: [], append(...items) { this.children.push(...items); } };
    },
    addEventListener() {},
  };
  const sandbox = {
    document,
    location,
    history: { replaceState() {}, back() {} },
    window: { addEventListener(type, fn) { windowListeners.set(type, fn); } },
    Image: class { set src(_) {} remove() {} get classList() { return { add() {} }; } },
    IntersectionObserver: class { observe() {} },
    URLSearchParams,
    Intl,
    setTimeout,
    clearTimeout,
    fetch: async () => ({
      ok: true,
      async json() {
        return {
          extensions: [
            { id: "github", name: "GitHub", description: "GitHub integration", tags: ["code"], categories: ["Dev"], downloads: 42 },
          ],
        };
      },
    }),
  };
  vm.runInNewContext(mainScript, sandbox);
  return { elements, location, windowListeners };
}

for (const page of ["extensions/index.html", "en/extensions/index.html"]) {
  test(`${page}: malformed URL hash does not trigger error state or throw on hashchange`, async () => {
    const html = await readFile(new URL(`./public/${page}`, import.meta.url), "utf8");
    const { elements, location, windowListeners } = runExtensionsPageScript(html, "#100%");
    await new Promise((resolve) => setImmediate(resolve));

    assert.equal(elements.get("error").hidden, true, "catalog load must not enter error state on malformed hash");
    assert.equal(elements.get("grid").children.length, 1, "rendered extension cards must remain in grid");
    assert.equal(elements.get("detail").open, false);

    const onHashChange = windowListeners.get("hashchange");
    assert.equal(typeof onHashChange, "function");

    location.hash = "#github";
    onHashChange();
    assert.equal(elements.get("detail").open, true);

    location.hash = "#%E0%A4%A";
    assert.doesNotThrow(() => onHashChange());
    assert.equal(elements.get("detail").open, false, "malformed hash closes detail dialog like an unknown id");
  });
}
