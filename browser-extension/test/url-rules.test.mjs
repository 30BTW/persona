import test from "node:test";
import assert from "node:assert/strict";
import "../lib/url-rules.js";

const rules = globalThis.PersonaUrlRules;

test("url rule matcher accepts bare domains, subdomains, paths and wildcards", () => {
  assert.ok(rules.urlMatchesRule("https://example.com/news", "example.com"));
  assert.ok(rules.urlMatchesRule("https://www.example.com/", "example.com"));
  assert.ok(rules.urlMatchesRule("http://example.com:8080/x", "example.com"));
  assert.ok(rules.urlMatchesRule("https://a.b.example.com/x", "*.example.com"));
  assert.ok(rules.urlMatchesRule("https://example.com/x", "*.example.com") === false);
  assert.ok(rules.urlMatchesRule("https://example.com/news/1", "example.com/news/*"));
  assert.equal(rules.urlMatchesRule("https://example.com/blog/1", "example.com/news/*"), false);
  assert.ok(rules.urlMatchesRule("https://shop123.example.com/", "*shop*.example.com"));
  assert.ok(rules.urlMatchesRule("https://example.com/search?q=persona", "example.com/search?q=*"));
});

test("url rule matcher is case-insensitive and ignores the hash fragment", () => {
  assert.ok(rules.urlMatchesRule("https://EXAMPLE.COM/News/1", "example.com/news/*"));
  assert.ok(rules.urlMatchesRule("https://example.com/page#selection", "example.com/page"));
  assert.ok(rules.urlMatchesRule("https://docs.example.com/guide", "https://docs.example.com/guide#install"));
  assert.ok(rules.urlMatchesRule("https://docs.example.com/guide#other", "https://docs.example.com/guide#install"));
  assert.ok(rules.urlMatchesRule("https://example.com/any", "example.com#top"));
  assert.equal(rules.compileRule("# comment line"), null);
  assert.equal(rules.urlMatchesRule("ftp://example.com/x", "example.com"), false);
  assert.equal(rules.urlMatchesRule("not a url", "example.com"), false);
  assert.equal(rules.urlMatchesRule("https://example.com/x", "chrome://settings/*"), false);
});

test("url rule matcher normalizes root ?query rules and explicit default ports", () => {
  assert.equal(rules.urlMatchesRule("https://example.com/?q=persona", "example.com?q=*"), true);
  assert.equal(rules.urlMatchesRule("https://example.com/?next=/home", "https://example.com?next=/home"), true);
  assert.equal(rules.urlMatchesRule("https://example.com/?q=other", "example.com?tab=*"), false);
  assert.equal(rules.compileRule("?q=only"), null);

  assert.equal(rules.urlMatchesRule("https://example.com/docs/a", "https://example.com:443/docs/*"), true);
  assert.equal(rules.urlMatchesRule("https://example.com:443/docs/a", "https://example.com:443/docs/*"), true);
  assert.equal(rules.urlMatchesRule("https://example.com:8443/docs/a", "https://example.com:443/docs/*"), false);
  assert.equal(rules.urlMatchesRule("http://example.com/docs/a", "http://example.com:80/docs/*"), true);
  assert.equal(rules.urlMatchesRule("http://example.com:8080/docs/a", "http://example.com:80/docs/*"), false);
  // Non-default port for a scheme stays required (http:443 does not match http:80).
  assert.equal(rules.urlMatchesRule("http://example.com/docs/a", "http://example.com:443/docs/*"), false);
  assert.equal(rules.urlMatchesRule("http://example.com:443/docs/a", "http://example.com:443/docs/*"), true);
});

test("parseRules splits newline text and accepts arrays", () => {
  assert.deepEqual(rules.parseRules(" a.com\n\n  b.com  \n"), ["a.com", "b.com"]);
  assert.deepEqual(rules.parseRules(["a.com", " ", "b.com"]), ["a.com", "b.com"]);
  assert.deepEqual(rules.parseRules(null), []);
});

test("blacklist mode allows ordinary pages and hides exact rule hits", () => {
  const opts = { mode: "blacklist", rules: "*.example.com/*\nnews.site.org" };
  assert.equal(rules.isSelectionButtonAllowed("https://blog.example.com/post", opts), false);
  assert.equal(rules.isSelectionButtonAllowed("https://news.site.org/article/1", opts), false);
  assert.equal(rules.isSelectionButtonAllowed("https://other.org/page", opts), true);
  assert.equal(rules.isSelectionButtonAllowed("https://example.com/", { mode: "blacklist", rules: "example.com" }), false);
});

test("whitelist mode shows the button only on matching rules", () => {
  const opts = { mode: "whitelist", rules: "docs.example.com/*" };
  assert.equal(rules.isSelectionButtonAllowed("https://docs.example.com/start", opts), true);
  assert.equal(rules.isSelectionButtonAllowed("https://example.com/start", opts), false);
  assert.equal(rules.isSelectionButtonAllowed("https://other.org/", opts), false);
  // Empty whitelist means nowhere.
  assert.equal(rules.isSelectionButtonAllowed("https://anything.org/", { mode: "whitelist", rules: "" }), false);
});

test("connected hub origin is always blocked in either mode, including whitelist", () => {
  const hubUrl = "https://persona.mynet.work/base";
  // Blacklist default: hub blocked even with no user rules.
  assert.equal(rules.isSelectionButtonAllowed("https://persona.mynet.work/base/persona", { hubUrl, rules: "" }), false);
  // Whitelist whose wildcard would otherwise match the hub must still hide it.
  assert.equal(
    rules.isSelectionButtonAllowed("https://persona.mynet.work/x", {
      mode: "whitelist",
      rules: "*.mynet.work/*",
      hubUrl,
    }),
    false,
  );
  // A different port is a different origin and is not the hub.
  assert.equal(
    rules.isSelectionButtonAllowed("https://persona.mynet.work:8443/x", { hubUrl, rules: "" }),
    true,
  );
  // Other pages remain allowed with the hub set.
  assert.equal(
    rules.isSelectionButtonAllowed("https://article.example/news", { hubUrl, rules: "" }),
    true,
  );
});

test("host wildcard can never cross a path separator (deploy review regression)", () => {
  // Reproduced in deployment review: "*" compiled to ".*" let the wildcard swallow
  // "/path/allowed", so a foreign host ending in a matching path fooled the rule.
  const smuggled = "https://unlisted.example.net/path/allowed.example.com";
  assert.equal(rules.urlMatchesRule(smuggled, "*.example.com"), false);
  assert.equal(rules.urlMatchesRule(smuggled, "*.example.com/*"), false);
  assert.equal(
    rules.isSelectionButtonAllowed(smuggled, { mode: "whitelist", rules: "*.example.com" }),
    false,
  );
  // A path-bearing rule must still match a genuinely matching host + path.
  assert.equal(rules.urlMatchesRule("https://a.example.com/path/x", "*.example.com/path/*"), true);
  // Wildcard still spans dots for multi-level subdomains, just not slashes.
  assert.equal(rules.urlMatchesRule("https://a.b.example.com/", "*.example.com"), true);
});

test("resolveSelectionGate stays fail-closed until settings are ready", () => {
  assert.equal(rules.resolveSelectionGate({ ready: false, url: "https://anything.org/" }), false);
  assert.equal(
    rules.resolveSelectionGate({ ready: true, url: "https://anything.org/", mode: "blacklist", rules: "" }),
    true,
  );
  assert.equal(
    rules.resolveSelectionGate({ ready: true, url: "https://hub.test/x", hubUrl: "https://hub.test" }),
    false,
  );
  // Even a whitelist that would match cannot open the gate before readiness.
  assert.equal(
    rules.resolveSelectionGate({ ready: false, url: "https://d.example.com/", mode: "whitelist", rules: "*.example.com" }),
    false,
  );
});

test("appendRule/removeRule/hostRuleForUrl power one-click disable and the settings list", () => {
  assert.equal(rules.hostRuleForUrl("https://www.example.com/a?b=1"), "www.example.com");
  assert.equal(rules.hostRuleForUrl("not a url"), "");

  let text = rules.appendRule("", "example.com");
  assert.equal(text, "example.com");
  // Dedup is case-insensitive and does not duplicate.
  assert.equal(rules.appendRule(text, "EXAMPLE.com"), "example.com");
  text = rules.appendRule(text, "*.other.org/*");
  assert.equal(text, "example.com\n*.other.org/*");

  text = rules.removeRule(text, "example.com");
  assert.equal(text, "*.other.org/*");
  assert.equal(rules.removeRule(text, "missing.net"), "*.other.org/*");

  // The appended bare host actually hides that site and its subdomains.
  const blocked = rules.appendRule("", rules.hostRuleForUrl("https://news.dwork.test/x"));
  assert.equal(rules.isSelectionButtonAllowed("https://news.dwork.test/a", { rules: blocked }), false);
  assert.equal(rules.isSelectionButtonAllowed("https://other.test/a", { rules: blocked }), true);
});

test("first-party Persona page markers hide the button even on an unconfigured origin (duplicate pill regression)", () => {
  // User pairs via one loopback/host but opens the same hub over another host or
  // address: origin mismatch must not let Ask Persona duplicate Persona Web's own toolbar.
  const aliasUrl = "https://persona.lan.example:18660/persona/abc";
  const opts = { ready: true, hubUrl: "http://127.0.0.1:18660", rules: "" };
  assert.equal(rules.isSelectionButtonAllowed(aliasUrl, opts), true, "origin-only detection misses cross-host access");
  assert.equal(rules.isSelectionButtonAllowed(aliasUrl, { ...opts, appShell: true }), false);
  assert.equal(rules.isSelectionButtonAllowed(aliasUrl, { ...opts, personaMeta: true }), false);
  // Markers win even in whitelist mode with a matching wildcard.
  assert.equal(
    rules.isSelectionButtonAllowed(aliasUrl, { mode: "whitelist", rules: "persona.lan.example/*", appShell: true }),
    false,
  );
  assert.equal(rules.isPersonaSurface({ appShell: true }), true);
  assert.equal(rules.isPersonaSurface({ personaMeta: true }), true);
  assert.equal(rules.isPersonaSurface({ hubOriginMatch: true }), true);
  assert.equal(rules.isPersonaSurface({}), false);
});

test("blockedOrigins accepts multiple hub origins and non-http pages are never allowed", () => {
  assert.equal(
    rules.isSelectionButtonAllowed("https://hub-a.test/x", { blockedOrigins: ["https://hub-a.test", "https://hub-b.test"] }),
    false,
  );
  assert.equal(
    rules.isSelectionButtonAllowed("https://hub-b.test/y", { blockedOrigins: ["https://hub-a.test", "https://hub-b.test"] }),
    false,
  );
  assert.equal(rules.isSelectionButtonAllowed("chrome://extensions/", { rules: "" }), false);
  assert.equal(rules.isSelectionButtonAllowed("about:blank", { rules: "" }), false);
});

test("url rule matcher handles Unicode paths, spaces, and queries pasted from the address bar", () => {
  assert.equal(rules.urlMatchesRule("https://zh.wikipedia.org/wiki/人工智能", "zh.wikipedia.org/wiki/人工智能"), true);
  assert.equal(rules.urlMatchesRule("https://zh.wikipedia.org/wiki/%E4%BA%BA%E5%B7%A5%E6%99%BA%E8%83%BD", "zh.wikipedia.org/wiki/人工智能"), true);
  assert.equal(rules.urlMatchesRule("https://example.com/文档/设计?q=测试&tab=1", "example.com/文档/*?q=测试*"), true);
  assert.equal(rules.urlMatchesRule("https://example.com/my docs/a", "example.com/my docs/*"), true);
  assert.equal(rules.urlMatchesRule("https://example.com/?q=a'b", "example.com?q=a'b"), true);
  assert.equal(rules.urlMatchesRule("https://example.com/other/page", "example.com/文档/*"), false);
});

test("url rule matcher normalizes internationalized domain names (IDN) to punycode", () => {
  assert.equal(rules.urlMatchesRule("https://münchen.de/info/1", "münchen.de"), true);
  assert.equal(rules.urlMatchesRule("https://www.münchen.de/info/1", "münchen.de"), true);
  assert.equal(rules.urlMatchesRule("https://a.münchen.de/info", "*.münchen.de"), true);
  assert.equal(rules.urlMatchesRule("https://münchen.de/info", "*.münchen.de"), false);
  assert.equal(rules.urlMatchesRule("https://sub.例子.测试/路径", "*.例子.测试/路径"), true);
  assert.equal(rules.urlMatchesRule("https://例子.测试/路径", "例子。测试/路径"), true);
});

test("url rule matcher handles scheme-less and *:// explicit default ports", () => {
  assert.equal(rules.urlMatchesRule("https://example.com/docs/a", "example.com:443/docs/*"), true);
  assert.equal(rules.urlMatchesRule("https://example.com:443/docs/a", "example.com:443/docs/*"), true);
  assert.equal(rules.urlMatchesRule("http://example.com:443/docs/a", "example.com:443/docs/*"), true);
  assert.equal(rules.urlMatchesRule("http://example.com/docs/a", "example.com:443/docs/*"), false);
  assert.equal(rules.urlMatchesRule("https://example.com:8443/docs/a", "example.com:443/docs/*"), false);

  assert.equal(rules.urlMatchesRule("http://example.com/docs/a", "example.com:80/docs/*"), true);
  assert.equal(rules.urlMatchesRule("http://example.com:80/docs/a", "example.com:80/docs/*"), true);
  assert.equal(rules.urlMatchesRule("https://example.com:80/docs/a", "example.com:80/docs/*"), true);
  assert.equal(rules.urlMatchesRule("https://example.com/docs/a", "example.com:80/docs/*"), false);
  assert.equal(rules.urlMatchesRule("http://example.com:8080/docs/a", "example.com:80/docs/*"), false);

  assert.equal(rules.urlMatchesRule("https://sub.example.com/x", "*://example.com:443"), true);
  assert.equal(rules.urlMatchesRule("http://sub.example.com/x", "*://example.com:443"), false);
  assert.equal(rules.urlMatchesRule("http://[::1]/docs/a", "[::1]:80/docs/*"), true);
  assert.equal(rules.urlMatchesRule("https://[::1]/docs/a", "[::1]:80/docs/*"), false);
});

test("url rule matcher ignores URL userinfo credentials when matching hosts", () => {
  assert.equal(rules.urlMatchesRule("https://user:pass@example.com/admin", "example.com"), true);
  assert.equal(rules.urlMatchesRule("https://user@example.com/admin", "example.com/admin"), true);
  assert.equal(rules.isSelectionButtonAllowed("https://user@example.com/admin", { mode: "blacklist", rules: "example.com" }), false);
  assert.equal(rules.urlMatchesRule("https://example.com@evil.net/page", "example.com"), false);
});

test("url rule matcher handles :* wildcard ports, port-bounded host wildcards, and canonical IPv6 literals", () => {
  // :* matches explicit non-default ports as well as implicit/explicit default ports.
  assert.equal(rules.urlMatchesRule("https://example.com/docs/a", "example.com:*/docs/*"), true);
  assert.equal(rules.urlMatchesRule("https://example.com:443/docs/a", "example.com:*/docs/*"), true);
  assert.equal(rules.urlMatchesRule("https://example.com:8443/docs/a", "example.com:*/docs/*"), true);
  assert.equal(rules.urlMatchesRule("http://example.com/docs/a", "http://example.com:*/docs/*"), true);
  assert.equal(rules.urlMatchesRule("http://[::1]/docs/a", "[::1]:*/docs/*"), true);
  assert.equal(rules.urlMatchesRule("https://sub.example.com/x", "example.com:*"), true);
  assert.equal(rules.urlMatchesRule("https://evilexample.com/x", "example.com:*"), false);

  // Trailing host wildcards must not swallow a non-default :port when an explicit default port is pinned.
  assert.equal(rules.urlMatchesRule("https://api.example.com/docs/a", "https://api.*:443/docs/*"), true);
  assert.equal(rules.urlMatchesRule("https://api.example.com:8443/docs/a", "https://api.*:443/docs/*"), false);
  assert.equal(rules.urlMatchesRule("http://api.example.com:8080/docs/a", "http://api.*:80/docs/*"), false);

  // Expanded IPv6 host rules canonicalize to match browser URL.origin form.
  assert.equal(rules.urlMatchesRule("http://[::1]/docs/a", "[0:0:0:0:0:0:0:1]/docs/*"), true);
  assert.equal(rules.urlMatchesRule("http://[2001:db8::1]:8080/a", "[2001:0db8::0001]:8080/a"), true);
  assert.equal(rules.urlMatchesRule("http://[2001:db8::1]/docs/a", "[2001:db8::*]/docs/*"), true);
  assert.equal(rules.urlMatchesRule("http://[2001:db8::1]:8080/docs/a", "http://[2001:db8::*]:80/docs/*"), false);
});

test("url rule matcher stays linear on adversarial wildcard rules (ReDoS regression)", () => {
  const run = "a".repeat(30);
  const start = performance.now();
  assert.equal(rules.urlMatchesRule(`https://example.com/${run}`, "example.com/************z"), false);
  assert.equal(rules.urlMatchesRule(`https://example.com/${run}`, `example.com/${"*a".repeat(16)}*b`), false);
  assert.equal(rules.urlMatchesRule(`https://example.com/${run}b`, `example.com/${"*a".repeat(16)}*b`), true);
  assert.equal(rules.urlMatchesRule(`https://${run}.example.com/`, `${"*a".repeat(15)}*b.example.com`), false);
  assert.equal(rules.urlMatchesRule(`https://${run}b.example.com/`, `${"*a".repeat(15)}*b.example.com`), true);
  const elapsed = performance.now() - start;
  assert.ok(elapsed < 1000, `adversarial wildcard matching took ${elapsed}ms`);

  // compileRule still exposes a zero-backtracking structured matcher.
  const compiled = rules.compileRule("example.com/news/*");
  assert.equal(typeof compiled.test, "function");
  assert.equal(compiled.test("https://example.com/news/1"), true);
  assert.equal(compiled.test("https://example.com/blog/1"), false);
});

test("url rule matcher fails closed on malformed hosts, IDN smuggling and bad ports", () => {
  // Backslash / at-sign in a non-ASCII host used to normalize through new URL and
  // silently drop the tail, expanding the rule to the bare host.
  assert.equal(rules.urlMatchesRule("https://sub.例子.测试/secret", "例子.测试\\admin"), false);
  assert.equal(rules.urlMatchesRule("https://evil.com/x", "例子.测试@evil.com"), false);
  assert.equal(rules.compileRule("例子.测试\\admin"), null);
  assert.equal(rules.compileRule("例子.测试@evil.com"), null);

  for (const rule of [
    "[::1",
    "[not-ipv6]",
    "exa mple.com",
    "example.com\u0007",
    "example.com:",
    "example.com:abc",
    "example.com:99999",
    "example.com:065536",
    "[::1]:99999",
    "[::1]:abc",
    "*.ab\uFFFDcd.example.com",
    "*.例 子.example.com",
  ]) {
    assert.equal(rules.compileRule(rule), null, `expected ${JSON.stringify(rule)} to fail closed`);
  }
  assert.notEqual(rules.compileRule("example.com:65535"), null);
});

test("url rule matcher canonicalizes IPv4 and zero-padded ports and skips subdomains for IPv4", () => {
  const local = rules.compileRule("127.0.0.1");
  assert.notEqual(local, null);
  assert.equal(local.test("https://evil.127.0.0.1/"), false);
  assert.equal(local.test("http://127.0.0.1/"), true);
  assert.equal(local.test("http://127.0.0.1:8080/x"), true);

  assert.equal(rules.urlMatchesRule("http://127.0.0.1/", "127.0.0.01"), true);
  assert.equal(rules.urlMatchesRule("http://127.0.0.1:8080/a", "127.0.0.01"), true);
  assert.equal(rules.urlMatchesRule("http://127.0.0.01/a", "127.0.0.1"), true);
  assert.equal(rules.urlMatchesRule("http://127.0.0.1.evil.example/", "127.0.0.1"), false);

  assert.equal(rules.urlMatchesRule("https://example.com/a", "https://example.com:0443/a"), true);
  assert.equal(rules.urlMatchesRule("http://example.com/a", "http://example.com:0080/a"), true);
  assert.equal(rules.urlMatchesRule("https://example.com:8443/a", "https://example.com:08443/a"), true);
  assert.equal(rules.urlMatchesRule("https://example.com:8443/a", "example.com:08443/a"), true);
  assert.equal(rules.urlMatchesRule("https://example.com/a", "example.com:0443/a"), true);
  assert.equal(rules.urlMatchesRule("https://example.com/a", "example.com:08443/a"), false);
});

test("url rules fail closed on null options and signals", () => {
  assert.equal(rules.isPersonaSurface(null), false);
  assert.equal(rules.isPersonaSurface(undefined), false);
  assert.equal(rules.isSelectionButtonAllowed("https://example.com/", null), false);
  assert.equal(rules.resolveSelectionGate(null), false);
  assert.equal(
    rules.resolveSelectionGate({ ready: true, url: "https://example.com/", mode: "blacklist", rules: "" }),
    true,
  );
});

function mulberry32(seed) {
  let state = seed >>> 0;
  return function next() {
    state = (state + 0x6d2b79f5) >>> 0;
    let t = state;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

// Classic O(n*m) dynamic-programming wildcard reference; "*" matches any sequence.
function referenceGlob(pattern, target) {
  const rows = pattern.length + 1;
  const cols = target.length + 1;
  const table = Array.from({ length: rows }, () => new Array(cols).fill(false));
  table[0][0] = true;
  for (let i = 1; i < rows; i++) {
    if (pattern[i - 1] === "*") table[i][0] = table[i - 1][0];
  }
  for (let i = 1; i < rows; i++) {
    for (let j = 1; j < cols; j++) {
      if (pattern[i - 1] === "*") {
        table[i][j] = table[i - 1][j] || table[i][j - 1];
      } else if (pattern[i - 1] === target[j - 1]) {
        table[i][j] = table[i - 1][j - 1];
      }
    }
  }
  return table[rows - 1][cols - 1];
}

test("seeded property: structured host and path globs agree with a reference matcher", () => {
  const rand = mulberry32(0x51340);
  const pick = (alphabet) => alphabet[Math.floor(rand() * alphabet.length)];
  const segment = (alphabet, minLen, maxLen) => {
    const len = minLen + Math.floor(rand() * (maxLen - minLen + 1));
    let out = "";
    for (let i = 0; i < len; i++) out += pick(alphabet);
    return out;
  };
  for (let i = 0; i < 200; i++) {
    const pathPattern = "/" + segment("ab/*", 0, 12);
    const pathTarget = "/" + segment("ab/", 0, 12);
    assert.equal(
      rules.compileRule("example.com" + pathPattern).test("https://example.com" + pathTarget),
      referenceGlob(pathPattern, pathTarget),
      `path pattern ${pathPattern} target ${pathTarget}`,
    );

    let hostPattern = [segment("ab*", 1, 4), segment("ab", 1, 4), segment("ab", 1, 4)].join(".");
    if (!hostPattern.includes("*")) hostPattern = `*${hostPattern}`;
    const targetHost = [segment("ab", 1, 5), segment("ab", 1, 5), segment("ab", 1, 5)].join(".");
    assert.equal(
      rules.compileRule(hostPattern).test(`https://${targetHost}/`),
      referenceGlob(hostPattern, targetHost),
      `host pattern ${hostPattern} target ${targetHost}`,
    );
  }
});

test("seeded property: zero-padded ports and IPv4 literals match their canonical forms", () => {
  const rand = mulberry32(0x51341);
  for (let i = 0; i < 80; i++) {
    const port = Math.floor(rand() * 65536);
    const paddedPort = "0".repeat(1 + Math.floor(rand() * 3)) + String(port);
    const scheme = rand() < 0.5 ? "http" : "https";
    const canonicalUrl = new URL(`${scheme}://example.com:${port}/p`).href;
    assert.equal(rules.urlMatchesRule(canonicalUrl, `${scheme}://example.com:${paddedPort}/p`), true);
    assert.equal(rules.urlMatchesRule(`${scheme}://example.com:${paddedPort}/p`, `${scheme}://example.com:${port}/p`), true);

    // Octets below 8 keep their value when padded with leading zeros (WHATWG parses
    // leading-zero IPv4 octets as octal); the rule must canonicalize to the URL form.
    const octets = [0, 1, 2, 3].map(() => Math.floor(rand() * 8));
    const padIndex = Math.floor(rand() * 4);
    const paddedOctets = octets.slice();
    paddedOctets[padIndex] = "0".repeat(1 + Math.floor(rand() * 2)) + octets[padIndex];
    const canonicalHost = octets.join(".");
    const paddedHost = paddedOctets.join(".");
    assert.equal(rules.urlMatchesRule(`http://${canonicalHost}/a`, paddedHost), true);
    assert.equal(rules.urlMatchesRule(`http://${paddedHost}/a`, canonicalHost), true);
    const compiled = rules.compileRule(paddedHost);
    assert.notEqual(compiled, null);
    assert.equal(compiled.test(`https://evil.${canonicalHost}/`), false);

    const badPort = 65536 + Math.floor(rand() * 100000);
    assert.equal(rules.compileRule(`example.com:${badPort}`), null);
  }
});
