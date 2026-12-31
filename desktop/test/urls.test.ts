import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import assert from "node:assert/strict";
import test from "node:test";
import { isHubAdmin } from "../src/hub-links.js";
import { externalBrowserURL, allowHubPermission, hubRoute, inHub, LINK_TEXT_CARRY_MAX, parseDeepLink, parseHubAddress, TEMPLATE_CARRY_MAX } from "../src/urls.js";
import { seeded } from "./seeded.js";

test("hub session permissions scope media, local fonts and clipboard writes to the configured hub main document", () => {
  const rootHub = parseHubAddress("https://hub.example/");
  const subpathHub = parseHubAddress("https://hub.example/persona");

  assert.equal(allowHubPermission(undefined, "notifications", false, undefined), true);
  assert.equal(allowHubPermission(subpathHub, "notifications", true, "https://other.example/"), true);

  for (const permission of ["media", "local-fonts", "clipboard-sanitized-write"]) {
    assert.equal(allowHubPermission(rootHub, permission, true, "https://hub.example/settings"), true, permission);
    assert.equal(allowHubPermission(subpathHub, permission, true, "https://hub.example/persona/"), true, permission);
    assert.equal(allowHubPermission(subpathHub, permission, true, "https://hub.example/persona/settings"), true, permission);
    assert.equal(allowHubPermission(subpathHub, permission, false, "https://hub.example/persona/settings"), false, permission);
    assert.equal(allowHubPermission(subpathHub, permission, true, "https://other.example/persona/settings"), false, permission);
    assert.equal(allowHubPermission(subpathHub, permission, true, "https://hub.example/persona-other/"), false, permission);
    assert.equal(allowHubPermission(subpathHub, permission, true, "https://user:pw@hub.example/persona/settings"), false, permission);
    assert.equal(allowHubPermission(subpathHub, permission, true, "not a URL"), false, permission);
    assert.equal(allowHubPermission(subpathHub, permission, true, undefined), false, permission);
    assert.equal(allowHubPermission(undefined, permission, true, "https://hub.example/persona/settings"), false, permission);
  }

  for (const denied of ["geolocation", "clipboard-read", "usb", "openExternal", "unknown"]) {
    assert.equal(allowHubPermission(subpathHub, denied, true, "https://hub.example/persona/settings"), false, denied);
  }
});

test("hub root and reverse-proxy subpath are preserved", () => {
  assert.equal(parseHubAddress("https://hub.example/persona").url.href, "https://hub.example/persona/");
  assert.equal(parseHubAddress("hub.example/persona/").prefix, "/persona/");
  assert.equal(hubRoute(parseHubAddress("https://hub.example/persona"), "/s/computer/session"), "https://hub.example/persona/s/computer/session");
  assert.equal(inHub(parseHubAddress("https://hub.example/persona"), "https://hub.example/persona/api/v1/ws"), true);
  assert.equal(inHub(parseHubAddress("https://hub.example/persona"), "https://hub.example/other"), false);
  assert.equal(inHub(parseHubAddress("https://hub.example/persona"), "https://hub.example.evil.test/persona/"), false);
});

test("hub addresses reject credentials, fragments and arbitrary schemes", () => {
  for (const input of ["file:///tmp/a", "javascript:alert(1)", "https://u:p@hub.example/", "https://hub.example/#a", "https://hub.example/a b", ""]) {
    assert.throws(() => parseHubAddress(input), input);
  }
});

test("external links are restricted to HTTP(S) without credentials", () => {
  assert.equal(externalBrowserURL("https://example.com/a"), "https://example.com/a");
  assert.equal(externalBrowserURL("file:///tmp/a"), undefined);
  assert.equal(externalBrowserURL("javascript:alert(1)"), undefined);
  assert.equal(externalBrowserURL("https://u:p@example.com/"), undefined);
});

test("deep links never auto-pair or navigate to an arbitrary origin", () => {
  assert.deepEqual(parseDeepLink("persona://open?route=%2Fs%2Fcomputer%2Fsession"), { kind: "open", url: "persona://open?route=%2Fs%2Fcomputer%2Fsession", route: "/s/computer/session" });
  assert.equal(parseDeepLink("persona://link?url=https%3A%2F%2Fhub.example")?.kind, "pair-link");
  assert.equal(parseDeepLink("persona://pair?token=temporary")?.kind, "pair-app");
  assert.equal(parseDeepLink("persona://open?route=//evil.test"), undefined);
  assert.equal(parseDeepLink("persona://open?route=https://evil.test"), undefined);
  assert.equal(parseDeepLink("file:///tmp/a"), undefined);
});

test("the route table's app links (spec/fixtures/deep-links): the route handed to the web app, malformed ones refused", () => {
  // docs/protocol/deep-links.md: persona://open<path> is the hub's web path after persona://open; only the keys a page
  // reads go with it (no `hub`, no token), and the web app opens it or says it is no page.
  const fixture = JSON.parse(readFileSync(resolve("../spec/fixtures/deep-links/cases.json"), "utf8")) as {
    parse: { name: string; url: string; route?: string; reason?: string }[];
  };
  let checked = 0;
  for (const c of fixture.parse) {
    if (!c.url.startsWith("persona://open")) continue;
    if (c.route !== undefined) {
      assert.equal(parseDeepLink(c.url)?.route, c.route, c.name);
      checked++;
    } else if (c.reason === "unsafe") {
      assert.equal(parseDeepLink(c.url), undefined, c.name);
      checked++;
    }
  }
  assert.ok(checked >= 8, `only ${checked} cases`);
  assert.deepEqual(parseDeepLink("persona://open/inbox/i-1?manager=m2&token=x#y"), undefined); // a fragment: not a page link
  assert.equal(parseDeepLink("persona://open/settings?tab=extensions&extension=gh&add=1")?.route, "/settings?tab=extensions&extension=gh");
  assert.equal(parseDeepLink("persona://open/s/m/%2F%2Fevil")?.route, "/s/m/%2F%2Fevil"); // escaped: still a path of the hub
});

test("a link's prefilled text goes on only to a Persona conversation's page, bounded (docs/protocol/deep-links.md, \"Prefilled text\")", () => {
  assert.equal(parseDeepLink("persona://open/persona?text=Plan%20a%20weekend%0Ain%20Kyoto")?.route, "/persona?text=Plan+a+weekend%0Ain+Kyoto");
  assert.equal(parseDeepLink("persona://open/persona/new?text=hi")?.route, "/persona/new?text=hi");
  assert.equal(parseDeepLink("persona://open/persona/c-7f3a?at=msg-1&text=a%2Bb%26c%3Dd&token=x")?.route, "/persona/c-7f3a?at=msg-1&text=a%2Bb%26c%3Dd");
  assert.equal(parseDeepLink("persona://open?route=%2Fpersona%3Ftext%3Dhi")?.route, "/persona?text=hi");
  // the web app reads one text; a second one is not handed on
  assert.equal(parseDeepLink("persona://open/persona?text=one&text=two")?.route, "/persona?text=one");
  // any other page: dropped, as every key no row lists
  assert.equal(parseDeepLink("persona://open/settings?tab=models&text=hi")?.route, "/settings?tab=models");
  assert.equal(parseDeepLink("persona://open/s/mac-1/0b5c7e2a?text=hi")?.route, "/s/mac-1/0b5c7e2a");
  assert.equal(parseDeepLink("persona://open/persona/c-1/x?text=hi")?.route, "/persona/c-1/x");
  // past the ceiling: the page opens without it
  assert.equal(parseDeepLink(`persona://open/persona?text=${"x".repeat(LINK_TEXT_CARRY_MAX)}`)?.route, `/persona?text=${"x".repeat(LINK_TEXT_CARRY_MAX)}`);
  assert.equal(parseDeepLink(`persona://open/persona?text=${"x".repeat(LINK_TEXT_CARRY_MAX + 1)}`)?.route, "/persona");
  // a raw space or line break is no link: the text is percent-encoded
  assert.equal(parseDeepLink("persona://open/persona?text=two words"), undefined);
});

test("template deep links carry a bounded template parameter only to Settings (#16772)", () => {
  assert.deepEqual(parseDeepLink("persona://template?template=default"), {
    kind: "open",
    url: "persona://template?template=default",
    route: "/settings?tab=general&template=default",
  });
  assert.equal(
    parseDeepLink("persona://template?template=eyJwZXJzb25hX3RlbXBsYXRlIjoxfQ&token=secret")?.route,
    "/settings?tab=general&template=eyJwZXJzb25hX3RlbXBsYXRlIjoxfQ",
  );
  assert.equal(
    parseDeepLink("persona://open/settings?tab=general&template=default&token=secret")?.route,
    "/settings?tab=general&template=default",
  );
  assert.equal(
    parseDeepLink("persona://open?route=%2Fsettings%3Ftab%3Dgeneral%26template%3Ddefault")?.route,
    "/settings?tab=general&template=default",
  );
  // Only one template parameter is forwarded; other pages drop it.
  assert.equal(parseDeepLink("persona://open/settings?tab=general&template=one&template=two")?.route, "/settings?tab=general&template=one");
  assert.equal(parseDeepLink("persona://open/agents?template=default")?.route, "/agents");
  assert.equal(parseDeepLink("persona://open/persona?template=default")?.route, "/persona");
  // Bounded payload length on both forms.
  assert.equal(
    parseDeepLink(`persona://open/settings?tab=general&template=${"a".repeat(TEMPLATE_CARRY_MAX)}`)?.route,
    `/settings?tab=general&template=${"a".repeat(TEMPLATE_CARRY_MAX)}`,
  );
  assert.equal(
    parseDeepLink(`persona://open/settings?tab=general&template=${"a".repeat(TEMPLATE_CARRY_MAX + 1)}`)?.route,
    "/settings?tab=general",
  );
  assert.equal(parseDeepLink(`persona://template?template=${"a".repeat(TEMPLATE_CARRY_MAX + 1)}`), undefined);
  assert.equal(parseDeepLink("persona://template"), undefined);
  assert.equal(parseDeepLink("persona://template/extra?template=default"), undefined);
});

test("hubRoute preserves query strings, parseDeepLink handles slash/query open forms, and inHub rejects credentials", () => {
  const rootHub = parseHubAddress("https://hub.example/");
  const subpathHub = parseHubAddress("https://hub.example/persona");
  assert.equal(hubRoute(subpathHub, "/settings?tab=extensions&extension=github"), "https://hub.example/persona/settings?tab=extensions&extension=github");
  assert.equal(hubRoute(rootHub, "/s/mac-1/0b5c7e2a?at=uuid%232"), "https://hub.example/s/mac-1/0b5c7e2a?at=uuid%232");
  assert.throws(() => hubRoute(subpathHub, "//evil.test"));

  assert.equal(parseDeepLink("persona://open/?route=%2Fpersona%2Fc-7f3a")?.route, "/persona/c-7f3a");
  assert.equal(parseDeepLink("persona://open/?route=%2Fsettings%3Ftab%3Dmodels%26add%3D1")?.route, "/settings?tab=models");
  assert.equal(parseDeepLink("persona://open?machine=mac-1&session=0b5c7e2a")?.route, "/s/mac-1/0b5c7e2a");
  assert.equal(parseDeepLink("persona://open/?machine=studio%20mac&session=0b5c7e2a&at=msg-1&token=secret")?.route, "/s/studio%20mac/0b5c7e2a?at=msg-1");
  assert.equal(parseDeepLink("persona://open?machine=..&session=0b5c7e2a"), undefined);

  assert.equal(inHub(rootHub, "https://user:pw@hub.example/s/mac-1/0b5c7e2a"), false);
  assert.equal(inHub(subpathHub, "https://user@hub.example/persona/settings"), false);
  assert.equal(allowHubPermission(rootHub, "media", true, "https://user:pw@hub.example/settings"), false);
});

test("parseHubAddress supports schemeless host:port, inHub matches slashless subpath roots, and parseDeepLink rejects control chars and invalid segments", () => {
  assert.equal(parseHubAddress("localhost:18660").url.href, "https://localhost:18660/");
  assert.equal(parseHubAddress("hub.example.com:8443/persona").url.href, "https://hub.example.com:8443/persona/");
  assert.throws(() => parseHubAddress("mailto:ops@example.com"));

  const subpathHub = parseHubAddress("https://hub.example/persona");
  assert.equal(inHub(subpathHub, "https://hub.example/persona"), true);
  assert.equal(inHub(subpathHub, "https://hub.example/persona?tab=1"), true);
  assert.equal(allowHubPermission(subpathHub, "media", true, "https://hub.example/persona"), true);
  assert.equal(inHub(subpathHub, "https://hub.example/persona-other"), false);

  for (const bad of [
    "persona://pair?token=abc\ndef",
    "  persona://open/persona  ",
    "persona://link",
    "persona://pair",
    "persona://pair?token=abc#frag",
    "persona://link/extra?url=https%3A%2F%2Fhub.example",
    "persona://open?machine=%20%20&session=0b5c7e2a",
    "persona://open?machine=mac%2F1&session=0b5c7e2a",
  ]) {
    assert.equal(parseDeepLink(bad), undefined, bad);
  }
});

test("parseHubAddress and externalBrowserURL reject port 0, bare fragments, and empty userinfo authority", () => {
  for (const bad of [
    "https://hub.example:0/",
    "hub.example:0",
    "https://hub.example/#",
    "https://hub.example/persona#",
    "https://@hub.example/",
    "@hub.example",
  ]) {
    assert.throws(() => parseHubAddress(bad), bad);
  }
  assert.equal(externalBrowserURL("https://@example.com/a"), undefined);
  assert.equal(externalBrowserURL("https://example.com:0/a"), undefined);
});

test("parseDeepLink accepts mixed-case non-special hosts and rejects bare fragments and empty authority markers", () => {
  assert.deepEqual(parseDeepLink("persona://OPEN/inbox/i-1?manager=m2"), {
    kind: "open",
    url: "persona://OPEN/inbox/i-1?manager=m2",
    route: "/inbox/i-1?manager=m2",
  });
  assert.equal(parseDeepLink("PERSONA://PAIR?token=temporary")?.kind, "pair-app");
  assert.equal(parseDeepLink("JARVIS://LINK?url=https%3A%2F%2Fhub.example")?.kind, "pair-link");
  assert.deepEqual(parseDeepLink("persona://TEMPLATE?template=default"), {
    kind: "open",
    url: "persona://TEMPLATE?template=default",
    route: "/settings?tab=general&template=default",
  });

  for (const bad of [
    "persona://open/inbox#",
    "persona://pair?token=abc#",
    "persona://link?url=https%3A%2F%2Fhub.example#",
    "persona://@open/inbox",
    "persona://open:/inbox",
  ]) {
    assert.equal(parseDeepLink(bad), undefined, bad);
  }
});

test("inHub blocks percent-encoded traversal, backslash escapes, NUL bytes, and malformed encodings behind a subpath prefix", () => {
  const subpathHub = parseHubAddress("https://corp.example/persona/");
  const nestedHub = parseHubAddress("https://corp.example/org/persona/");
  const encodedPrefixHub = parseHubAddress("https://corp.example/my%20persona/");

  for (const escape of [
    "https://corp.example/persona/%2e%2e/other-app/",
    "https://corp.example/persona/%2E%2E/other-app/",
    "https://corp.example/persona/%2e%2e%2fother-app/",
    "https://corp.example/persona/%2E%2E%2Fother-app/",
    "https://corp.example/persona/.%2e%2fother-app/",
    "https://corp.example/persona/%2e.%2fother-app/",
    "https://corp.example/persona/%2e%2e",
    "https://corp.example/persona/%2e%2e/",
    "https://corp.example/persona/%2e%2e%2fpersona2",
    "https://corp.example/persona/%2e%2e%2fpersona2/",
    "https://corp.example/persona/foo/%2e%2e%2f..%2fother-app",
    "https://corp.example/persona/..%2fother-app",
    "https://corp.example/persona/..%2Fpersona2/settings",
    "https://corp.example/persona/%252e%252e/other-app/",
    "https://corp.example/persona/%252E%252E/other-app/",
    "https://corp.example/persona/%25252e%25252e/other-app/",
    "https://corp.example/persona/%25%32%65%25%32%65/other-app/",
    "https://corp.example/persona/..%252fother-app",
    "https://corp.example/persona/foo/%252e%252e/..%2fother-app",
    "https://corp.example/persona/100%25-done/%252e%252e/%252e%252e/other-app",
    "https://corp.example/persona/%5c..%5cother-app",
    "https://corp.example/persona/..%5cother-app",
    "https://corp.example/persona/..%5C..%5Cother-app",
    "https://corp.example/persona/%255c..%255cother-app",
    "https://corp.example/persona/foo%5c..%5c..%5cother-app",
    "https://corp.example/persona/%2525252525252525252e%2525252525252525252e/other-app",
    "https://corp.example/persona/%ZZ",
    "https://corp.example/persona/%2",
    "https://corp.example/persona/%c0%af..%c0%afother-app",
    "https://corp.example/persona/%25c0%25af..%25c0%25afother-app",
    "https://corp.example/persona/settings%00",
    "https://corp.example/persona/settings%2500",
    "https://corp.example//persona/settings",
    "https://corp.example/persona%2fsettings",
    "https://corp.example/persona2",
    "https://corp.example/persona2/settings",
  ]) {
    assert.equal(inHub(subpathHub, escape), false, escape);
    assert.equal(allowHubPermission(subpathHub, "media", true, escape), false, escape);
  }

  // Deep nested prefix boundaries must also hold.
  assert.equal(inHub(nestedHub, "https://corp.example/org/persona/%2e%2e%2fother"), false);
  assert.equal(inHub(nestedHub, "https://corp.example/org/persona/%2e%2e%2fpersona2"), false);
  assert.equal(inHub(nestedHub, "https://corp.example/org/persona/%252e%252e/%252e%252e/other"), false);
  assert.equal(inHub(nestedHub, "https://corp.example/org/persona/foo/%2e%2e/admin"), true);
  assert.equal(inHub(nestedHub, "https://corp.example/org/persona/foo%2f%2e%2e%2fadmin"), true);

  // Encoded characters inside the configured prefix remain supported without allowing traversal out of it.
  assert.equal(inHub(encodedPrefixHub, "https://corp.example/my%20persona/settings"), true);
  assert.equal(inHub(encodedPrefixHub, "https://corp.example/my%20persona"), true);
  assert.equal(inHub(encodedPrefixHub, "https://corp.example/my%20persona/%2e%2e%2fother"), false);
  assert.equal(inHub(encodedPrefixHub, "https://corp.example/my%20persona/%252e%252e/other"), false);

  // Valid in-prefix URLs and in-prefix normalizations continue to match.
  for (const valid of [
    "https://corp.example/persona",
    "https://corp.example/persona/",
    "https://corp.example/persona/settings?tab=general",
    "https://corp.example/persona/foo/%2e%2e/admin",
    "https://corp.example/persona/foo%2f%2e%2e%2fadmin",
    "https://corp.example/persona/foo/%2e%2e",
    "https://corp.example/persona/foo/%2e%2e/",
    "https://corp.example/persona/%2e",
    "https://corp.example/persona/foo/%252e%252e/settings",
    "https://corp.example/persona/files/50%25%20off",
    "https://corp.example/persona/s/mac-1/0b5c7e2a?at=msg-1",
  ]) {
    assert.equal(inHub(subpathHub, valid), true, valid);
  }

  // Sibling /admin traversal must never be classified as Hub Admin.
  for (const adminEscape of [
    "https://corp.example/persona/%2e%2e/admin",
    "https://corp.example/persona/%2e%2e%2fadmin",
    "https://corp.example/persona/%2e%2e%2fadmin/machines",
    "https://corp.example/persona/%252e%252e/admin",
    "https://corp.example/persona/..%2fadmin",
    "https://corp.example/persona/%5c..%5cadmin",
    "https://corp.example/persona/admin%00",
    "https://corp.example/persona/%ZZ/admin",
  ]) {
    assert.equal(isHubAdmin(subpathHub, adminEscape), false, adminEscape);
  }
  assert.equal(isHubAdmin(subpathHub, "https://corp.example/persona/foo/%2e%2e/admin"), true);
  assert.equal(isHubAdmin(subpathHub, "https://corp.example/persona/foo%2f%2e%2e%2fadmin"), true);
  assert.equal(isHubAdmin(subpathHub, "https://corp.example/persona/admin/machines"), true);
});

test("hubRoute and parseDeepLink block subpath traversal, encoded escapes, NUL bytes, and malformed encodings", () => {
  const subpathHub = parseHubAddress("https://corp.example/persona/");
  const rootHub = parseHubAddress("https://corp.example/");

  for (const unsafeRoute of [
    "/%2e%2e/other-app",
    "/%2E%2E/other-app",
    "/%252e%252e/other-app",
    "/..%2fother-app",
    "/%5c..%5cother-app",
    "/foo/../../other-app",
    "/foo/%2e%2e/..",
    "/foo/%252e%252e/..",
    "/foo/%2e%2e/%2e%2e/other-app",
    "/settings%00",
    "/settings%2500",
    "/%ZZ",
    "/%2",
    "/%c0%af..%c0%afother-app",
  ]) {
    assert.throws(() => hubRoute(subpathHub, unsafeRoute), `subpath hubRoute accepted ${unsafeRoute}`);
    assert.throws(() => hubRoute(rootHub, unsafeRoute), `root hubRoute accepted ${unsafeRoute}`);
    assert.equal(parseDeepLink(`persona://open${unsafeRoute}`), undefined, `direct deep link accepted ${unsafeRoute}`);
    assert.equal(
      parseDeepLink(`persona://open?route=${encodeURIComponent(unsafeRoute)}`),
      undefined,
      `route= deep link accepted ${unsafeRoute}`,
    );
  }

  // Valid in-segment escaped slashes remain allowed and stay inside subpath hubs.
  const escapedSession = parseDeepLink("persona://open/s/m/%2F%2Fevil");
  assert.equal(escapedSession?.route, "/s/m/%2F%2Fevil");
  const resolved = hubRoute(subpathHub, escapedSession!.route!);
  assert.equal(inHub(subpathHub, resolved), true);
});

test("parseDeepLink drops prefilled text on dot-segments, encoded dot-segments, encoded slashes, and blank segments under /persona/", () => {
  for (const raw of [
    "persona://open/persona/..?text=phish",
    "persona://open/persona/.?text=phish",
    "persona://open/persona/%2e%2e?text=phish",
    "persona://open/persona/%252e%252e?text=phish",
    "persona://open/persona/%2e?text=phish",
    "persona://open/persona/c-1%2fextra?text=phish",
    "persona://open/persona/c-1%252fextra?text=phish",
    "persona://open/persona/c-1%5cextra?text=phish",
    "persona://open/persona/%20%20?text=phish",
    `persona://open?route=${encodeURIComponent("/persona/%2e%2e?text=phish")}`,
    `persona://open?route=${encodeURIComponent("/persona/c-1%2fextra?text=phish")}`,
  ]) {
    const parsed = parseDeepLink(raw);
    if (parsed?.route) {
      assert.ok(!parsed.route.includes("text="), `${raw} leaked text= into ${parsed.route}`);
    }
  }
  // Legitimate percent-encoded conversation IDs still keep prefilled text.
  assert.equal(
    parseDeepLink("persona://open/persona/my%20chat?text=hello")?.route,
    "/persona/my%20chat?text=hello",
  );
});

test("parseHubAddress and externalBrowserURL reject backslash authority obfuscation, control chars, and invalid subpath prefixes", () => {
  for (const badHub of [
    "https:\\\\@hub.example/",
    "https:/\\@hub.example/",
    "https:\\/@hub.example/",
    "https://hub.example\\sub",
    "https://corp.example/persona/%ZZ",
    "https://corp.example/persona%00/",
    "https://corp.example/persona/%2e%2e/other",
    "https://corp.example/persona/%252e%252e/other",
    "https://corp.example/persona/%5cfoo",
  ]) {
    assert.throws(() => parseHubAddress(badHub), `parseHubAddress accepted ${badHub}`);
  }

  for (const badExternal of [
    "https:\\\\@example.com/a",
    "https:/\\@example.com/a",
    "https:\\/@example.com/a",
    "https://example.com/a\nb",
    "https://example.com/a\rb",
    "https://example.com/a\tb",
    "https://example.com/a\u0000b",
    "https://example.com/a\u001bb",
  ]) {
    assert.equal(externalBrowserURL(badExternal), undefined, `externalBrowserURL accepted ${badExternal}`);
  }

  // Valid encoded prefix remains self-consistent with inHub.
  const encodedHub = parseHubAddress("https://corp.example/my%20persona/");
  assert.equal(inHub(encodedHub, encodedHub.url), true);
});

test("seeded URL invariants: parseHubAddress self-consistency and hubRoute/parseDeepLink subpath containment", () => {
  const hubs = [
    parseHubAddress("https://corp.example/"),
    parseHubAddress("https://corp.example/persona/"),
    parseHubAddress("https://corp.example/org/my%20persona/"),
  ];
  for (const h of hubs) {
    assert.equal(inHub(h, h.url), true);
  }
  const segs = ["persona", "settings", "s", "c-1", "my%20id", "..", ".", "%2e%2e", "%252e%252e", "%5c", "%00", "%ZZ", "a%2Fb"];
  const queries = ["", "?at=msg-1", "?tab=models&text=hi", "?text=hello&token=secret", "?template=default"];
  let acceptedRoutes = 0;
  let rejectedRoutes = 0;
  let hubRouteAccepted = 0;
  let hubRouteRejected = 0;

  for (let seed = 1; seed <= 80; seed++) {
    const next = seeded(seed);
    const depth = 1 + next(4);
    const parts: string[] = [];
    for (let i = 0; i < depth; i++) parts.push(segs[next(segs.length)]!);
    const rawRoute = "/" + parts.join("/") + queries[next(queries.length)]!;

    const dl = parseDeepLink(`persona://open${rawRoute}`);
    if (dl?.route) {
      acceptedRoutes++;
      for (const h of hubs) {
        const built = hubRoute(h, dl.route);
        assert.equal(inHub(h, built), true, `seed=${seed} deep link escaped hub: ${built}`);
      }
    } else {
      rejectedRoutes++;
    }

    for (const h of hubs) {
      let built: string;
      try {
        built = hubRoute(h, rawRoute);
      } catch {
        hubRouteRejected++;
        continue;
      }
      hubRouteAccepted++;
      assert.equal(inHub(h, built), true, `seed=${seed} hubRoute escaped hub: ${built}`);
    }
  }
  assert.ok(acceptedRoutes > 0 && rejectedRoutes > 0, `anti-vacuity: accepted=${acceptedRoutes} rejected=${rejectedRoutes}`);
  assert.ok(hubRouteAccepted > 0 && hubRouteRejected > 0, `anti-vacuity: hubRouteAccepted=${hubRouteAccepted} hubRouteRejected=${hubRouteRejected}`);
});
