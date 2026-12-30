import assert from "node:assert/strict";
import test from "node:test";
import { extractLinkPairURI, linkArguments, publicLinkStatus } from "../src/link-contract.cjs";
import { hubPartition } from "../src/sessions.js";
import { parseHubAddress } from "../src/urls.js";

test("Link commands have fixed argv and pairing credentials only on stdin", () => {
  assert.deepEqual(linkArguments({ action: "status" }), { args: ["status", "--json"] });
  assert.deepEqual(linkArguments({ action: "pair-active", value: "persona://link?token=example" }), { args: ["pair", "-"], stdin: "persona://link?token=example" });
  assert.deepEqual(
    linkArguments({ action: "pair-active", value: "persona-link pair 'persona://link?url=https%3A%2F%2Fhub.example&token=example'" }),
    { args: ["pair", "-"], stdin: "persona://link?url=https%3A%2F%2Fhub.example&token=example" },
  );
  assert.equal(
    extractLinkPairURI("  \"persona://link?token=example\"  "),
    "persona://link?token=example",
  );
  assert.equal(linkArguments({ action: "pair-active", value: "https://evil.test" }), undefined);
  assert.equal(linkArguments({ action: "rename", value: "x".repeat(41) }), undefined);
  assert.equal(linkArguments({ action: "pair-passive", value: "--help" }), undefined);
  assert.equal(linkArguments({ action: "pair-passive", value: ":0" }), undefined);
  assert.equal(linkArguments({ action: "pair-passive", value: ":65536" }), undefined);
  assert.equal(linkArguments({ action: "pair-passive", value: ":99999" }), undefined);
  assert.equal(linkArguments({ action: "pair-passive", value: ":08080" }), undefined);
  assert.deepEqual(linkArguments({ action: "pair-passive", value: ":8080" }), { args: ["pair", "--listen", ":8080"] });
  assert.deepEqual(linkArguments({ action: "plugin-install" }), { args: ["plugin", "install"] });
  assert.deepEqual(linkArguments({ action: "plugin-uninstall" }), { args: ["plugin", "uninstall"] });
});

test("Link status forwards the Claude Code plugin's state words, never its directories or errors", () => {
  const result = publicLinkStatus({ running: true, claude_plugin: { state: "installed", auto: true, version: "0.1.0", bundled: "0.1.0",
    error: "C:\Users\someone\.claude: failed", config_dirs: [{ path: "/home/user/.claude", state: "installed" }] } });
  assert.deepEqual(result, { running: true, claude_plugin: { state: "installed", auto: true, version: "0.1.0" } });
  assert.deepEqual(publicLinkStatus({ claude_plugin: { state: "x".repeat(40), auto: "yes" } }), { claude_plugin: {} });
});

test("Link status never forwards config paths, credentials or logs", () => {
  const result = publicLinkStatus({ running: true, machine: "computer", config: "/home/user/.persona/link.json", token: "secret", link: { state: "connected", address: "https://internal.example", pid: 123, node_error: "internal detail", pending: true } });
  assert.deepEqual(result, { running: true, machine: "computer", link: { state: "connected", pending: true } });
});

test("reverse-proxy prefixes on one origin have separate web sessions", () => {
  const first = hubPartition(parseHubAddress("https://hub.example/one"));
  const second = hubPartition(parseHubAddress("https://hub.example/two"));
  assert.notEqual(first, second);
  assert.equal(first, hubPartition(parseHubAddress("https://hub.example/one/")));
  assert.match(first, /^persist:hub-[a-f0-9]{32}$/);
});

test("extractLinkPairURI rejects control characters, fragments, and extra paths while allowing a trailing slash", () => {
  assert.equal(
    extractLinkPairURI("persona://link/?url=https%3A%2F%2Fhub.example&token=example"),
    "persona://link/?url=https%3A%2F%2Fhub.example&token=example",
  );
  assert.equal(
    extractLinkPairURI("persona-link pair 'persona://link/?url=https%3A%2F%2Fhub.example&token=example'"),
    "persona://link/?url=https%3A%2F%2Fhub.example&token=example",
  );
  for (const bad of [
    "persona://link?token=example\u0000",
    "persona://link?token=example\nextra",
    "persona-link pair 'persona://link?token=example\u0000'",
    "persona://link?token=example#frag",
    "persona-link pair 'persona://link?token=example#frag'",
    "persona://link/extra?token=example",
  ]) {
    assert.equal(extractLinkPairURI(bad), undefined, bad);
    assert.equal(linkArguments({ action: "pair-active", value: bad }), undefined, bad);
  }
});

test("Link commands reject non-text values from the setup page before trimming", () => {
  for (const value of [42, false, null, [], { name: "desk" }]) {
    const input = value as unknown as string; // The IPC boundary can receive values outside LinkCommand.
    assert.equal(linkArguments({ action: "rename", value: input }), undefined);
    assert.equal(linkArguments({ action: "pair-passive", value: input }), undefined);
  }
  assert.deepEqual(linkArguments({ action: "pair-passive" }), { args: ["pair", "--listen"] });
});

test("machine names cannot be flags or contain control characters, even at the edges", () => {
  for (const value of ["--reset", "  -desk ", "-", "desk\u0000", "\troom", "room\n", "a\rb", "a\u001fb", "a\u007fb"]) {
    assert.equal(linkArguments({ action: "rename", value }), undefined, JSON.stringify(value));
  }
  for (const name of ["Study - East", "x".repeat(40)]) {
    assert.deepEqual(linkArguments({ action: "rename", value: " " + name + " " }), { args: ["name", name] });
  }
});

test("mixed-case link hosts reach the CLI in canonical form without rewriting the query", () => {
  const query = "?label=Desk%23A&url=https://hub.example:9443/path?a=b@c";
  for (const scheme of ["persona", "jarvis"]) {
    const value = scheme + "://LiNK/" + query;
    const expected = scheme + "://link/" + query;
    assert.equal(extractLinkPairURI(value), expected);
    assert.deepEqual(linkArguments({ action: "pair-active", value: "persona-link pair '" + value + "'" }),
      { args: ["pair", "-"], stdin: expected });
  }
});

test("empty authority markers and a bare fragment are invalid in pasted links and commands", () => {
  for (const part of ["link?label=Desk#", "@link?label=Desk", "link:?label=Desk"]) {
    const value = "persona://" + part;
    assert.equal(extractLinkPairURI(value), undefined);
    assert.equal(extractLinkPairURI("persona-link pair '" + value + "'"), undefined);
  }
});
